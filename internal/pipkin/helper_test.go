package pipkin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testNow = 1800000000

// Even tests with fake serial ports can log simulated failures. Keep the
// default log and state paths away from an installed helper.
func TestMain(m *testing.M) {
	// Subprocess fixtures inherit the parent test's temporary home.
	if os.Getenv("PIPKIN_CONFIG_TEST_PROCESS") == "1" || os.Getenv("PIPKIN_FLASH_CONSOLE_FIXTURE") != "" {
		m.Run()
		return
	}
	root, err := os.MkdirTemp("", "pipkin-test-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(root)
	if err := os.Setenv("PIPKIN_HOME", filepath.Join(root, "app")); err != nil {
		panic(err)
	}
	m.Run()
}

func isolate(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PIPKIN_HOME", filepath.Join(root, "app"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	return root
}

func TestBounds(t *testing.T) {
	if usedTenths(-5) != 0 || usedTenths(250) != 1000 || usedTenths(41.25) != 413 {
		t.Fatal("percentages must be clamped and rounded to tenths")
	}
	if validEpoch(12) != 0 || validEpoch(testNow) != testNow {
		t.Fatal("epochs outside the protocol bounds must be rejected")
	}
}

type fakePort struct {
	incoming []byte
	written  []string
	writeErr error
	closed   bool
}

func (p *fakePort) Write(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.written = append(p.written, string(data))
	return p.writeErr
}
func (p *fakePort) ReadAvailable() ([]byte, error) {
	data := p.incoming
	p.incoming = nil
	return data, nil
}
func (p *fakePort) Close() error { p.closed = true; return nil }

func TestConnectionSplitsLines(t *testing.T) {
	port := &fakePort{incoming: []byte("boot noise\r\nv=2 kind=identity product=pipkin seq=7 clock_epoch=0 unix=null\nhalf")}
	conn := &connection{port: port}
	lines, _ := conn.lines()
	if len(lines) != 2 || !isIdentity(parseFields(lines[1])) || parseFields(lines[1])["unix"] != "null" {
		t.Fatalf("lines = %q", lines)
	}
	if identity := identify(context.Background(), &connection{port: &fakePort{incoming: []byte(lines[1] + "\n")}},
		time.Second); identity["seq"] != "7" {
		t.Fatalf("identity = %v", identity)
	}
}

func testHelper() (*Helper, *[]string) {
	lines := &[]string{}
	h := helperState(Config{})
	h.now = func() time.Time { return time.Unix(testNow, 0).In(time.FixedZone("", 600*60)) }
	h.write = func(_ context.Context, line string) error { *lines = append(*lines, line); return nil }
	return h, lines
}

func TestUnrequestedIdentityIsIgnored(t *testing.T) {
	h, lines := testHelper()
	h.sequence = 5
	port := &fakePort{incoming: []byte("v=2 kind=identity product=pipkin seq=0 clock_epoch=0 unix=null\n")}
	h.conn = &connection{port: port, name: "COM9"}
	h.handleInput()
	if len(*lines) != 0 {
		t.Fatalf("a duplicate identity reply must not trigger a resync: %q", *lines)
	}
	h.identifyPending, h.identifySequence = true, 3
	port.incoming = []byte("v=2 kind=identity product=pipkin seq=3 clock_epoch=0 unix=1800000000\n")
	h.handleInput()
	if len(*lines) != 0 {
		t.Fatalf("packets sent after the request must not look like a restart: %q", *lines)
	}
	h.identifyPending = true
	port.incoming = []byte("v=2 kind=identity product=pipkin seq=0 clock_epoch=0 unix=null\n")
	h.handleInput()
	if len(*lines) == 0 || !strings.Contains((*lines)[0], "kind=clock") {
		t.Fatalf("a requested reply showing a restart must resync: %q", *lines)
	}
}

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		candidate, current string
		want               bool
	}{{"v0.2.0", "0.1.0", true}, {"v0.1.0", "0.1.0", false}, {"v0.1.0", "0.1.1", false},
		{"v0.1.0", "0.0.0-dev", true}, {"v1.0.0", "0.9.9", true}} {
		if got := newerVersion(c.candidate, c.current); got != c.want {
			t.Errorf("newerVersion(%s, %s) = %v", c.candidate, c.current, got)
		}
	}
}

// Set UPDATE_FIXTURES=1 to regenerate the firmware's protocol fixture.
func TestProtocolFixture(t *testing.T) {
	h, lines := testHelper()
	h.readings["codex"] = &Reading{Account: "codex", Observed: testNow, ReportsBanked: true,
		Banked: new(int64(0)), SessionNoCap: true, Weekly: &Window{Used: 1000, Reset: testNow + 526000, Seconds: 604800}}
	h.readings["claude"] = &Reading{Account: "claude", Observed: testNow,
		Session: &Window{Used: 235, Reset: testNow + 3600, Seconds: 18000},
		Weekly:  &Window{Used: 412, Reset: testNow + 90000, Seconds: 604800}}
	h.apps["codex"], h.apps["claude"] = "available", "available"
	h.tasks = &TaskSnapshot{SchemaVersion: 1, ObservedAt: testNow, Providers: map[string]TaskProvider{
		"codex": {Coverage: "partial", Tasks: []Task{{ID: "a", Status: "working"}, {ID: "b", Status: "working"},
			{ID: "c", Status: "needs_attention"}, {ID: "d", Status: "idle"}, {ID: "e", Status: "unknown"}}},
		"claude": {Coverage: "unavailable"}}}
	h.tasksCurrent = true
	h.resync(map[string]string{"seq": "0", "clock_epoch": "0", "unix": "null"})
	h.syncClock("1799990000")
	h.flush()
	// Only fresh observations may enter the new clock epoch.
	for _, provider := range providers {
		reading := *h.readings[provider]
		reading.Observed = testNow + 1
		h.results <- providerResult{provider: provider, reading: &reading, generation: h.generation}
	}
	h.pollProviders(context.Background(), h.now())
	h.tasks = &TaskSnapshot{SchemaVersion: 1, ObservedAt: testNow + 1, Providers: map[string]TaskProvider{
		"codex":  {Coverage: "partial", Tasks: []Task{{ID: "a", Status: "working"}, {ID: "f", Status: "blocked"}}},
		"claude": {Coverage: "partial", Tasks: []Task{{ID: "g", Status: "needs_attention"}, {ID: "h", Status: "needs_attention"}}}}}
	h.tasksCurrent = true
	h.flush()
	h.readings["claude"].Observed = testNow + 2
	h.readings["claude"].Session = &Window{NotStarted: true, Seconds: 18000}
	h.flush()
	h.readings["claude"].Observed = testNow + 3
	h.readings["claude"].Session = &Window{Used: 10, Reset: testNow + 18000, Seconds: 18000}
	h.flush()
	// Exercise native-event reports through the same wire fixture the firmware
	// consumes, including a maintenance resume while the displays remain asleep.
	h.conn = &connection{port: &fakePort{}, name: "COM1"}
	h.handlePowerEvent(powerEvent{kind: powerDisplaySleep, active: true})
	h.sendHostPower()
	h.handlePowerEvent(powerEvent{kind: powerSystemSleep, active: true})
	h.handlePowerEvent(powerEvent{kind: powerSystemSleep, active: false})
	h.handlePowerEvent(powerEvent{kind: powerDisplaySleep, active: false})
	h.send("kind=host state=disconnected")

	got := strings.Join(*lines, "")
	path := filepath.Join("testdata", "helper_packets.txt")
	if os.Getenv("UPDATE_FIXTURES") == "1" {
		os.WriteFile(path, []byte(got), 0o644)
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != got {
		t.Fatalf("helper packets differ from %s (UPDATE_FIXTURES=1 regenerates):\n%s", path, got)
	}
}

func TestTaskRecordsAreSentOnChange(t *testing.T) {
	h, lines := testHelper()
	h.tasks = &TaskSnapshot{SchemaVersion: 1, ObservedAt: testNow, Providers: map[string]TaskProvider{
		"codex": {Coverage: "partial", Tasks: []Task{{ID: "a", Status: "working"}, {ID: "b", Status: "needs_attention"},
			{ID: "c", Status: "idle"}, {ID: "d", Status: "unknown"}}},
		"claude": {Coverage: "unsupported"}}}
	h.tasksCurrent = true
	h.resync(map[string]string{"seq": "0", "clock_epoch": "0", "unix": "1800000000"})
	got := strings.Join(*lines, "")
	for _, want := range []string{
		" kind=tasks provider=codex coverage=partial observed=1800000000 working=1 attention=1 blocked=0\n",
		" kind=tasks provider=claude coverage=unsupported observed=1800000000\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, line := range *lines {
		if !strings.HasPrefix(line, "v=2 ") {
			t.Fatalf("every record must carry protocol 2: %q", line)
		}
	}
	*lines = nil
	h.flush()
	if len(*lines) != 0 {
		t.Fatalf("an unchanged collection must not be resent: %q", *lines)
	}
	next := *h.tasks
	next.ObservedAt++
	h.tasks = &next
	h.flush()
	if len(*lines) != 2 {
		t.Fatalf("each fresh collection must be sent, even with unchanged counts: %q", *lines)
	}
	*lines = nil
	h.invalidateTasks(h.now())
	h.flush()
	if len(*lines) != 0 {
		t.Fatalf("invalidated tasks must wait for a fresh collection: %q", *lines)
	}
}

func TestTaskFieldsSendCountsOnly(t *testing.T) {
	many := make([]Task, 1200)
	for i := range many {
		many[i] = Task{ID: strconv.Itoa(i), Status: "working"}
	}
	snapshot := &TaskSnapshot{ObservedAt: testNow, Providers: map[string]TaskProvider{
		"codex": {Coverage: "partial", Tasks: many}, "claude": {Coverage: "future"}}}
	if got := taskFields("codex", snapshot); got != "kind=tasks provider=codex coverage=partial observed=1800000000 working=999 attention=0 blocked=0" {
		t.Fatalf("codex = %q", got)
	}
	if got := taskFields("claude", snapshot); got != "kind=tasks provider=claude coverage=unavailable observed=1800000000" {
		t.Fatalf("unfamiliar coverage must be unavailable: %q", got)
	}
	snapshot.ObservedAt = 0
	if got := taskFields("codex", snapshot); got != "" {
		t.Fatalf("an invalid observation must not be sent: %q", got)
	}
}

func TestTimeoutRetriesSoon(t *testing.T) {
	h, _ := testHelper()
	h.pending = map[string]bool{"claude": true}
	h.results = make(chan providerResult, 2)
	now := h.now()
	h.results <- providerResult{provider: "codex", err: timeoutError{"Codex usage request failed; check your connection"}}
	h.pollProviders(context.Background(), now)
	if got := h.due["codex"].Sub(now); got != timeoutRetry {
		t.Fatalf("timeout retries after %v, want %v", got, timeoutRetry)
	}
	h.pending["codex"] = true
	h.results <- providerResult{provider: "codex", err: errors.New("Codex App Server failed")}
	h.pollProviders(context.Background(), now)
	if got := h.due["codex"].Sub(now); got != 15*time.Minute {
		t.Fatalf("provider failure retries after %v, want 15m", got)
	}
}

func cancelledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestRebaseRequiresFreshCollectionIncludingLateResults(t *testing.T) {
	h, lines := testHelper()
	cached := &Reading{Account: "c123", Observed: testNow - 60, Weekly: &Window{Used: 200}}
	h.readings["codex"], h.apps["codex"] = cached, "available"
	h.syncClock("1799990000")
	h.flush()
	if h.generation != 1 || h.readings["codex"] != cached || strings.Contains(strings.Join(*lines, ""), "kind=usage") {
		t.Fatal("rebasing must retain JSON observations without retagging cached quota")
	}
	late := &Reading{Account: "c123", Observed: testNow - 30, Weekly: &Window{Used: 250}}
	h.results <- providerResult{provider: "codex", reading: late, generation: 0}
	h.pollProviders(cancelledContext(), h.now())
	h.flush()
	if h.readings["codex"] != late || !h.due["codex"].Equal(h.now()) || strings.Contains(strings.Join(*lines, ""), "kind=usage") {
		t.Fatal("a result collected before rebase must remain historical and require another read")
	}
	fresh := &Reading{Account: "c123", Observed: testNow, Weekly: &Window{Used: 300}}
	h.results <- providerResult{provider: "codex", reading: fresh, generation: h.generation}
	h.pollProviders(cancelledContext(), h.now())
	h.flush()
	if got := strings.Join(*lines, ""); !strings.Contains(got, "observed=1800000000") || !strings.Contains(got, "clock_epoch=1") {
		t.Fatalf("fresh quota was not sent in the current epoch: %s", got)
	}
	if !h.due["codex"].Equal(h.now().Add(4 * time.Minute)) {
		t.Fatal("a fresh current-generation read must resume ordinary polling")
	}
}

func TestReconnectPreservesObservationButRestartRequiresFreshRead(t *testing.T) {
	for _, epoch := range []uint64{0, 4} {
		h, lines := testHelper()
		h.sequence, h.clockEpoch = 10, epoch
		h.readings["codex"] = &Reading{Account: "c123", Observed: testNow - 60, Weekly: &Window{Used: 200}}
		h.resync(map[string]string{"seq": "10", "clock_epoch": strconv.FormatUint(epoch, 10), "unix": "1800000000"})
		if !strings.Contains(strings.Join(*lines, ""), "observed=1799999940") || h.generation != 0 {
			t.Fatal("same-boot reconnect must preserve the cached observation watermark")
		}
		*lines = nil
		h.resync(map[string]string{"seq": "0", "clock_epoch": "0", "unix": "null"})
		if h.generation != 1 || strings.Contains(strings.Join(*lines, ""), "kind=usage") {
			t.Fatal("device restart must require a fresh read, including an initial zero epoch")
		}
	}
}

func TestOffsetChangeAndShortClockRollback(t *testing.T) {
	h, lines := testHelper()
	h.syncClock("1800000000")
	h.now = func() time.Time { return time.Unix(testNow, 0).In(time.FixedZone("", 480*60)) }
	h.conn = &connection{port: &fakePort{incoming: []byte("v=2 kind=identity product=pipkin seq=1 clock_epoch=0 unix=1800000000\n")}, name: "COM9"}
	h.identifyPending, h.identifySequence = true, 1
	h.handleInput()
	if got := (*lines)[len(*lines)-1]; !strings.Contains(got, "tz=480") || strings.Contains(got, "rebase=1") || h.generation != 0 {
		t.Fatalf("an offset change needs an ordinary clock update: %q", got)
	}
	mono := time.Now()
	h.observeClock(mono.Add(time.Second), mono.Round(0).Add(30*time.Second), mono)
	if !h.due["heartbeat"].IsZero() || !h.due["identify"].IsZero() {
		t.Fatal("clock-jump/wake fallback must immediately report current power and verify USB")
	}
	h.syncClock("1800000030")
	if got := (*lines)[len(*lines)-1]; !strings.Contains(got, "rebase=1") || h.generation != 1 {
		t.Fatalf("a detected 30-second rollback requires a new observation epoch: %q", got)
	}
}

func TestWakeRetriesFailedProbeAndWorkersCaptureInputs(t *testing.T) {
	h, _ := testHelper()
	now := h.now()
	h.pending["claude"] = true
	h.results <- providerResult{provider: "codex", err: errors.New("probe failed")}
	h.pollProviders(cancelledContext(), now)
	h.refreshProviders(now)
	calls := make(chan string, 1)
	h.config.Salt = "before"
	h.collect = func(_ context.Context, _, salt string) providerResult {
		calls <- salt
		return providerResult{provider: "codex", reading: &Reading{Account: "c123", Observed: testNow}}
	}
	h.pollProviders(context.Background(), now)
	h.config.Salt = "after"
	select {
	case salt := <-calls:
		if salt != "before" {
			t.Fatalf("worker used mutable configuration: %q", salt)
		}
	case <-time.After(time.Second):
		t.Fatal("collection did not resume after wake")
	}
}

func TestFailedDeliveryStopsFlushAndDoesNotAdvanceClockEpoch(t *testing.T) {
	h, _ := testHelper()
	h.apps["codex"], h.apps["claude"] = "available", "available"
	p := &fakePort{}
	h.conn = &connection{port: p, name: "COM9"}
	h.readings["codex"] = &Reading{Account: "c123", Observed: testNow, Weekly: &Window{Used: 200}}
	attempts := 0
	h.write = func(context.Context, string) error { attempts++; return errors.New("write failed") }
	h.flush()
	if attempts != 1 || len(h.sent) != 0 || h.conn != nil || !p.closed {
		t.Fatal("a failed flush must stop and must not cache undelivered packets")
	}
	h.syncClock("1799990000")
	if h.clockEpoch != 0 || h.generation != 0 {
		t.Fatal("a failed rebase write must not start a new local epoch")
	}
}

func TestCancelledDiscoveryRotatesAndShutdownUsesBoundedContext(t *testing.T) {
	isolate(t)
	h, lines := testHelper()
	opened := []string{}
	open := func(name string) (serialPort, error) {
		opened = append(opened, name)
		return &fakePort{}, nil
	}
	h.connectPorts(cancelledContext(), []string{"COM1", "COM2"}, open)
	if len(opened) != 0 {
		t.Fatal("canceled discovery must not open a device")
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		h.connectPorts(ctx, []string{"COM1", "COM2"}, open)
		cancel()
	}
	if len(opened) != 2 || opened[0] != "COM1" || opened[1] != "COM2" {
		t.Fatalf("unresponsive candidates must rotate: %v", opened)
	}
	h.conn = &connection{port: &fakePort{}, name: "COM3"}
	h.write = func(ctx context.Context, line string) error {
		if ctx.Err() != nil {
			t.Fatal("shutdown host report must use a live context")
		}
		if _, bounded := ctx.Deadline(); !bounded {
			t.Fatal("shutdown host report must have a deadline")
		}
		*lines = append(*lines, line)
		return nil
	}
	h.run(cancelledContext())
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "state=disconnected") || h.conn != nil {
		t.Fatal("shutdown must send one final report and close the connection")
	}
}

func TestRunCommandClearsStalePIDBeforeConfigurationWait(t *testing.T) {
	isolate(t)
	if err := os.MkdirAll(appDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidPath(), []byte("123"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	configLock, err := acquireFileLock(filepath.Join(appDir(), "config.lock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runCommand() }()
	finished := false
	defer func() {
		configLock.Close()
		if !finished {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("configuration-blocked startup did not stop")
			}
		}
	}()
	deadline := time.Now().Add(time.Second)
	for {
		_, err := os.Stat(pidPath())
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("startup retained the stale PID while waiting for configuration")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		finished = true
		t.Fatalf("startup did not wait for configuration: %v", err)
	default:
	}
	if _, err := runningPID(); !errors.Is(err, errHelperStarting) {
		t.Fatalf("readiness should report startup while configuration is locked: %v", err)
	}
	if err := configLock.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		finished = true
		if err == nil || !strings.Contains(err.Error(), "settings file") {
			t.Fatalf("invalid configuration must stop startup: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("startup did not finish after configuration was released")
	}
	if _, err := os.Stat(pidPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed startup must not publish or retain a PID")
	}
	if running, err := helperRunning(); err != nil || running {
		t.Fatalf("failed startup retained the instance lock: running=%t, err=%v", running, err)
	}
}

func TestRunCommandReportsStalePIDRemovalFailure(t *testing.T) {
	isolate(t)
	if err := os.MkdirAll(pidPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidPath(), "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCommand(); err == nil || !strings.Contains(err.Error(), "stale helper PID") {
		t.Fatalf("stale PID removal failure must stop startup: %v", err)
	}
	if running, err := helperRunning(); err != nil || running {
		t.Fatalf("failed PID cleanup retained the instance lock: running=%t, err=%v", running, err)
	}
}

func TestRunCommandRemovesPublishedPIDWhenMaintenanceCloseFails(t *testing.T) {
	isolate(t)
	closeFailure := errors.New("injected maintenance close failure")
	releases := 0
	err := runCommandWithMaintenanceRelease(func(file *os.File) error {
		releases++
		if _, err := readPIDRecord(); err != nil {
			t.Fatalf("startup did not publish PID before releasing maintenance: %v", err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		return closeFailure
	})
	if !errors.Is(err, closeFailure) || releases != 1 {
		t.Fatalf("maintenance release = %d, %v", releases, err)
	}
	if _, err := os.Stat(pidPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed startup retained its published PID: %v", err)
	}
	if running, err := helperRunning(); err != nil || running {
		t.Fatalf("failed startup retained the instance lock: %t, %v", running, err)
	}
	maintenance, err := acquireFileLock(maintenanceLockPath())
	if err != nil {
		t.Fatalf("failed startup retained the maintenance lock: %v", err)
	}
	maintenance.Close()
}

func TestStatusDiscoveryClearsBusyWhenNoCandidatesRemain(t *testing.T) {
	isolate(t)
	h, _ := testHelper()
	h.device = map[string]string{"error": "old-port: resource busy"}
	h.connectPorts(context.Background(), nil, func(string) (serialPort, error) {
		t.Fatal("empty discovery attempted to open a port")
		return nil, io.ErrClosedPipe
	})
	if h.device["error"] != "" || h.conn != nil || h.device["port"] != "" {
		t.Fatalf("unplugged display retained a busy/connected claim: %#v", h.device)
	}
}

func TestStatusDiscoveryOpenUnidentifiedPortClearsOldBusy(t *testing.T) {
	isolate(t)
	h, lines := testHelper()
	h.device = map[string]string{"error": "previous-port: resource busy"}
	port := &fakePort{writeErr: io.ErrClosedPipe}
	h.connectPorts(context.Background(), []string{"unidentified-port"}, func(name string) (serialPort, error) {
		if name != "unidentified-port" {
			t.Fatal("unexpected discovery candidate")
		}
		return port, nil
	})
	if h.device["error"] != "" || h.device["port"] != "" || h.conn != nil || !port.closed || len(port.written) != 1 || len(*lines) != 0 {
		t.Fatalf("unidentified port inherited busy state or became connected: device=%#v closed=%t writes=%d", h.device, port.closed, len(port.written))
	}
}

func TestStatusDiscoveryCancellationKeepsLastObservation(t *testing.T) {
	for _, connected := range []bool{false, true} {
		isolate(t)
		h, _ := testHelper()
		original := map[string]string{"error": "last observation: resource busy"}
		var port *fakePort
		if connected {
			original = map[string]string{"port": "last-port", "firmware": "9.8.7"}
			port = &fakePort{}
			h.conn = &connection{port: port, name: "last-port"}
		}
		h.device = original
		h.connectPorts(cancelledContext(), nil, func(string) (serialPort, error) {
			t.Fatal("cancelled discovery opened a port")
			return nil, io.ErrClosedPipe
		})
		if connected {
			if h.conn == nil || h.device["port"] != "last-port" || port.closed {
				t.Fatal("cancelled discovery claimed a disconnect")
			}
		} else if h.device["error"] == "" {
			t.Fatal("cancelled discovery erased an observation without checking candidates")
		}
	}
}

func TestUsageHintsCoalesceAndRespectFailures(t *testing.T) {
	isolate(t)
	if err := ensureEventDir(); err != nil {
		t.Fatal(err)
	}
	h, _ := testHelper()
	now := h.now()
	for _, p := range providers {
		h.apps[p] = "available"
		h.due[p] = now.Add(4 * time.Minute)
		h.lastProbe[p] = now
		path := filepath.Join(eventDir(), p+".json")
		if err := os.WriteFile(path, []byte("ignored"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			at, check int
			want      bool
		}{
			{-1, 61, false}, {0, 61, false}, {1, 59, false}, {1, 60, true}, {70, 60, false}, {65, 70, true},
		} {
			at := now.Add(time.Duration(tc.at) * time.Second)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			if got := h.usageDue(p, now.Add(time.Duration(tc.check)*time.Second)); got != tc.want {
				t.Fatalf("%s hint %+v: got %t", p, tc, got)
			}
		}
		next := now.Add(70 * time.Second)
		h.pending[p] = true
		if h.usageDue(p, next) {
			t.Fatal("overlapped collection")
		}
		h.pending[p] = false
		h.apps[p] = "unavailable"
		if h.usageDue(p, next) {
			t.Fatal("bypassed error backoff")
		}
		h.apps[p] = "available"
		h.lastProbe[p] = next
		if h.usageDue(p, next.Add(time.Minute)) || !h.usageDue(p, h.due[p]) {
			t.Fatal("replayed hint or lost fallback")
		}
	}
}

func TestIndependentResetFreshnessAndAccountChanges(t *testing.T) {
	h, lines := testHelper()
	h.apps["claude"] = "available"
	r := &Reading{Account: "a111", Observed: testNow, ReportsBanked: true, BankedObserved: testNow - 3600, Banked: new(int64(2)), Session: &Window{Used: 37}}
	h.readings["claude"] = r
	h.flush()
	h.flush()
	if len(*lines) != 4 || !strings.Contains((*lines)[0], "mode=full account=a111 observed=null") ||
		!strings.Contains((*lines)[1], "mode=patch account=a111 observed=1800000000 session=metered") || strings.Contains((*lines)[1], "banked") ||
		!strings.Contains((*lines)[2], "mode=patch account=a111 observed=null banked=2") || !strings.Contains((*lines)[3], "kind=app") {
		t.Fatalf("bad initial packets: %q", *lines)
	}
	*lines = nil
	if r.BankedObserved != testNow-3600 {
		t.Fatal("USB serialization changed the saved reset timestamp")
	}
	r.BankedObserved = testNow
	h.flush()
	if len(*lines) != 0 {
		t.Fatal("a cache date change alone must not renew the USB count")
	}
	r.Banked = new(int64(1))
	h.flush()
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "mode=patch account=a111 observed=null banked=1") {
		t.Fatalf("bad reset-only update: %q", *lines)
	}
	*lines = nil
	r.Observed++
	r.Session = nil
	h.flush()
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "session=null weekly=null") {
		t.Fatalf("missing window clear or re-dated reset: %q", *lines)
	}
	*lines = nil
	r.Account = "a222"
	r.Observed, r.BankedObserved, r.Banked = 0, 0, nil
	r.Weekly = &Window{Used: 30}
	h.flush()
	if len(*lines) != 4 || !strings.Contains((*lines)[0], "mode=full account=a222 observed=null weekly=metered") || !strings.Contains((*lines)[0], "banked=null") || !strings.Contains((*lines)[3], "state=available") {
		t.Fatalf("undated account switch: %q", *lines)
	}
}
