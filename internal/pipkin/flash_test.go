package pipkin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testFirmwareRelease(t *testing.T, firmwareVersion string) *firmwareRelease {
	t.Helper()
	m := firmwareManifest{Product: "pipkin", Version: firmwareVersion,
		SourceRevision: strings.Repeat("a", 40), Board: firmwareBoard}
	folder := t.TempDir()
	for _, image := range []firmwareImage{
		{Role: "bootloader", File: "bootloader.bin", Offset: 0x1000, Size: 32},
		{Role: "partition-table", File: "partition-table.bin", Offset: 0x8000, Size: 0xc00},
		{Role: "application", File: "pipkin.bin", Offset: 0x10000, Size: 64},
	} {
		data := bytes.Repeat([]byte{byte(len(image.Role))}, int(image.Size))
		image.SHA256 = sha256Hex(data)
		if err := os.WriteFile(filepath.Join(folder, image.File), data, 0o600); err != nil {
			t.Fatal(err)
		}
		m.Images = append(m.Images, image)
	}
	if err := os.WriteFile(filepath.Join(folder, demoFirmwareFile), []byte("demo reel"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &firmwareRelease{Manifest: m, Folder: folder, Tag: "v" + firmwareVersion,
		boards: map[string]firmwareManifest{firmwareBoard: m}}
}

func testFlashIdentity(firmwareVersion string) map[string]string {
	return map[string]string{"v": "2", "kind": "identity", "product": "pipkin", "firmware": firmwareVersion,
		"board": firmwareBoard, "seq": "0", "clock_epoch": "0", "unix": "null"}
}

type fakeFirmwareFlasher struct {
	probe                  flashProbe
	table                  []byte
	prefix                 []byte
	probes, resets, erases int
	probePorts             []string
	writes                 [][]flashWriteImage
	writeErr, resetErr     error
	probeErr, readErr      error
	eraseErr               error
	secondMAC              string
	onProbe                func(context.Context, int)
	onRead                 func(context.Context, int64)
	onErase, onWrite       func(context.Context)
	onReset                func(context.Context)
}

func (f *fakeFirmwareFlasher) Probe(ctx context.Context, port string) (flashProbe, error) {
	f.probes++
	f.probePorts = append(f.probePorts, port)
	if f.onProbe != nil {
		f.onProbe(ctx, f.probes)
	}
	probe := f.probe
	if f.probes == 2 && f.secondMAC != "" {
		probe.MAC = f.secondMAC
	}
	return probe, f.probeErr
}
func (f *fakeFirmwareFlasher) Read(ctx context.Context, _ string, offset, size int64) ([]byte, error) {
	if f.onRead != nil {
		f.onRead(ctx, offset)
	}
	if offset == 0x10000 {
		return f.prefix, f.readErr
	}
	return f.table, f.readErr
}
func (f *fakeFirmwareFlasher) Write(ctx context.Context, _ string, images []flashWriteImage) error {
	if f.onWrite != nil {
		f.onWrite(ctx)
	}
	f.writes = append(f.writes, images)
	return f.writeErr
}
func (f *fakeFirmwareFlasher) Reset(ctx context.Context, _ string) error {
	f.resets++
	if f.onReset != nil {
		f.onReset(ctx)
	}
	return f.resetErr
}
func (f *fakeFirmwareFlasher) EraseSettings(ctx context.Context, _ string) error {
	f.erases++
	if f.onErase != nil {
		f.onErase(ctx)
	}
	return f.eraseErr
}

type flashFixture struct {
	release             *firmwareRelease
	tool                *fakeFirmwareFlasher
	initial, final      map[string]string
	running, demo       bool
	stops, starts       int
	identities          int
	loadErr, prepareErr error
	stopErr, startErr   error
	output              bytes.Buffer
	actions             flashActions
}

func newFlashFixture(t *testing.T) *flashFixture {
	t.Helper()
	t.Setenv("PIPKIN_HOME", filepath.Join(t.TempDir(), "pipkin"))
	f := &flashFixture{release: testFirmwareRelease(t, "2.0.1"), running: true, final: testFlashIdentity("2.0.1")}
	_, table := f.release.image("partition-table")
	data, err := os.ReadFile(table)
	if err != nil {
		t.Fatal(err)
	}
	f.tool = &fakeFirmwareFlasher{probe: flashProbe{Chip: "esp32", FlashBytes: 4 << 20, MAC: "aa:bb:cc:dd:ee:ff"}, table: data}
	f.actions = flashActions{
		ports: func() []string { return []string{"TESTPORT"} },
		identity: func(context.Context, string, time.Duration) (map[string]string, error) {
			f.identities++
			if f.identities == 1 {
				return f.initial, nil
			}
			return f.final, nil
		},
		running: func() (bool, error) { return f.running, nil },
		stop:    func() error { f.stops++; return f.stopErr },
		start: func() error {
			f.starts++
			// The restored helper must be able to pass its startup lock.
			lock, err := acquireFileLock(maintenanceLockPath())
			if err != nil {
				t.Fatal("helper restoration still holds the flash lock", err)
			}
			lock.Close()
			return f.startErr
		},
		load: func(_ context.Context, _ string, demo bool) (*firmwareRelease, error) {
			f.demo = demo
			return f.release, f.loadErr
		},
		prepare: func(context.Context, io.Writer) (firmwareFlasher, error) { return f.tool, f.prepareErr },
	}
	return f
}

func (f *flashFixture) run(ctx context.Context, options flashOptions, answer string) error {
	return runFlash(ctx, options, strings.NewReader(answer), &f.output, f.actions)
}

func TestFlashFirstInstallAndUpdate(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(map[bool]string{false: "first-install", true: "update"}[update], func(t *testing.T) {
			f := newFlashFixture(t)
			if update {
				f.initial = testFlashIdentity("2.0.0")
			}
			if err := f.run(context.Background(), flashOptions{}, "yes\n"); err != nil {
				t.Fatal(err)
			}
			wantImages, wantErase := 3, 1
			if update {
				wantImages, wantErase = 1, 0
			}
			if len(f.tool.writes) != 1 || len(f.tool.writes[0]) != wantImages || f.tool.erases != wantErase || f.tool.resets != 1 || f.stops != 1 || f.starts != 1 {
				t.Fatalf("writes=%v erases=%d resets=%d stops/starts=%d/%d", f.tool.writes, f.tool.erases, f.tool.resets, f.stops, f.starts)
			}
			if update && f.tool.writes[0][0].Offset != 0x10000 {
				t.Fatal("update touched bootloader, partitions or settings")
			}
			if strings.Contains(f.output.String(), "Confirm this is a CYD") == update || !strings.Contains(f.output.String(), "2.0.1 is running") {
				t.Fatal(f.output.String())
			}
			if update && (!strings.Contains(f.output.String(), "Ready to update your 2.8-inch display from Pipkin 2.0.0 to 2.0.1.") || !strings.Contains(f.output.String(), "Update now?")) {
				t.Fatal(f.output.String())
			}
			if strings.Contains(f.output.String(), "Finishing the firmware write") {
				t.Fatal("an uncancelled flash printed a cancellation notice", f.output.String())
			}
		})
	}
}

func TestFlashDemoReelReplacesTheApplicationUntilANormalFlash(t *testing.T) {
	for _, update := range []bool{false, true} {
		f := newFlashFixture(t)
		f.final = testFlashIdentity("2.0.1-demo")
		if update {
			f.initial = testFlashIdentity("2.0.1")
		}
		if err := f.run(context.Background(), flashOptions{Demo: true}, "y\n"); err != nil {
			t.Fatal(err)
		}
		if !f.demo || len(f.tool.writes) != 1 || (f.tool.erases == 1) == update {
			t.Fatal("demo reel was not staged or written like the normal firmware", f.tool.writes)
		}
		images := f.tool.writes[0]
		if image := images[len(images)-1]; image.Offset != 0x10000 || filepath.Base(image.Path) != demoFirmwareFile {
			t.Fatal("demo reel did not replace the application", images)
		}
		for _, want := range []string{"2.0.1-demo.", "Pipkin firmware 2.0.1-demo is running.", "Run 'pipkin flash' to put the normal firmware back."} {
			if !strings.Contains(f.output.String(), want) {
				t.Fatal(f.output.String())
			}
		}
	}

	f := newFlashFixture(t)
	f.initial = testFlashIdentity("2.0.1-demo")
	if err := f.run(context.Background(), flashOptions{Demo: true}, "y\n"); err != nil || len(f.tool.writes) != 0 || !strings.Contains(f.output.String(), "2.0.1-demo is up to date") {
		t.Fatal(err, f.output.String())
	}
	f = newFlashFixture(t)
	f.initial = testFlashIdentity("2.0.1-demo")
	if err := f.run(context.Background(), flashOptions{}, "y\n"); err != nil {
		t.Fatal(err)
	}
	if f.demo || len(f.tool.writes) != 1 || filepath.Base(f.tool.writes[0][0].Path) != "pipkin.bin" ||
		!strings.Contains(f.output.String(), "from Pipkin 2.0.1-demo to 2.0.1.") || strings.Contains(f.output.String(), "normal firmware back") {
		t.Fatal("a normal flash did not put the normal firmware back", f.output.String())
	}
	f = newFlashFixture(t)
	f.initial = testFlashIdentity("2.0.1")
	if err := f.run(context.Background(), flashOptions{Demo: true}, "y\n"); err == nil {
		t.Fatal("the normal firmware answering after a demo flash counted as success")
	}
}

func TestFlashDeclineAndEOFNeverWrite(t *testing.T) {
	for _, input := range []string{"", "y", "yes", "\n", "no\n", "maybe\n", "yes please\n"} {
		t.Run(input, func(t *testing.T) {
			f := newFlashFixture(t)
			if err := f.run(context.Background(), flashOptions{}, input); err != nil {
				t.Fatal(err)
			}
			if len(f.tool.writes) != 0 || f.tool.erases != 0 || f.tool.resets != 1 || f.starts != 1 || !strings.Contains(f.output.String(), "Cancelled") {
				t.Fatal("decline or EOF did not safely restore board/helper")
			}
		})
	}
}

func TestFlashRejectsIncompatibleAndChangedDevices(t *testing.T) {
	for _, scenario := range []string{"chip", "flash-size", "secure", "identity", "layout", "changed-board", "probe-failed", "read-failed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFlashFixture(t)
			switch scenario {
			case "chip":
				f.tool.probe.Chip = "esp32s3"
			case "flash-size":
				f.tool.probe.FlashBytes = 2 << 20
			case "secure":
				f.tool.probe.Secure = true
			case "identity":
				f.initial = testFlashIdentity("2.0.0")
				f.initial["board"] = "esp32-s3"
			case "layout":
				f.initial = testFlashIdentity("2.0.0")
				f.tool.table = []byte("different partition layout")
			case "changed-board":
				f.tool.secondMAC = "11:22:33:44:55:66"
			case "probe-failed":
				f.tool.probeErr = errors.New("bootloader unavailable")
			case "read-failed":
				f.tool.readErr = errors.New("read failed")
			}
			if err := f.run(context.Background(), flashOptions{}, "yes\n"); err == nil {
				t.Fatal("unsupported device accepted")
			}
			if len(f.tool.writes) != 0 || f.tool.erases != 0 || f.starts != 1 {
				t.Fatal("device rejection modified flash or failed to restore helper")
			}
		})
	}
}

func TestFlashBootModeFailureExplainsBootButton(t *testing.T) {
	for _, failing := range []int{1, 2} {
		t.Run(map[int]string{1: "first-probe", 2: "confirmation-probe"}[failing], func(t *testing.T) {
			f := newFlashFixture(t)
			f.tool.onProbe = func(_ context.Context, probe int) {
				if probe == failing {
					f.tool.probeErr = fmt.Errorf("esptool failed: %w: exit status 2", errFlashBootMode)
				}
			}
			err := f.run(context.Background(), flashOptions{}, "yes\n")
			if !errors.Is(err, errFlashBootMode) || !strings.Contains(err.Error(), "Hold the BOOT button") || strings.Contains(err.Error(), "exit status") {
				t.Fatalf("boot-mode failure lacked BOOT guidance: %v", err)
			}
			// esptool's failed reset already started the firmware.
			if f.tool.resets != 0 || f.tool.erases != 0 || len(f.tool.writes) != 0 || f.starts != 1 {
				t.Fatal("boot-mode failure wrote, restarted the board again or left the helper stopped")
			}
		})
	}
}

func TestFlashNoSerialStopsWithoutAnotherReset(t *testing.T) {
	for _, tc := range []struct {
		name, answer     string
		failFrom, probes int
		wantErr          error
	}{
		{"decline", "no\n", 1, 1, nil},
		{"EOF", "", 1, 1, nil},
		{"silent-again", "yes\nyes\n", 1, 2, errFlashNoSerial},
		{"confirmation-probe", "yes\nyes\n", 2, 2, errFlashNoSerial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlashFixture(t)
			f.final = nil
			f.tool.onProbe = func(_ context.Context, probe int) {
				if probe >= tc.failFrom {
					f.tool.probeErr = fmt.Errorf("esptool failed: %w: exit status 2", errFlashNoSerial)
				}
			}
			err := f.run(context.Background(), flashOptions{}, tc.answer)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("unexpected result: %v\n%s", err, f.output.String())
			}
			message := f.output.String()
			if err != nil {
				if !strings.Contains(err.Error(), "BOOT") {
					t.Fatal("missing BOOT instructions", err)
				}
				message += err.Error()
			}
			if tc.failFrom == 1 && !strings.Contains(message, "Unplug") {
				t.Fatal("missing reconnect instructions", message)
			}
			if strings.Contains(message, "exit status") || !strings.Contains(message, "USB") ||
				!strings.Contains(strings.ToLower(message), "no firmware was written") || strings.Count(message, "[y/N]") != 1 {
				t.Fatal(message)
			}
			if f.tool.probes != tc.probes || f.tool.resets != 0 || f.tool.erases != 0 || len(f.tool.writes) != 0 || f.stops != 1 || f.starts != 1 {
				t.Fatalf("probes=%d resets=%d erases=%d writes=%d stops/starts=%d/%d", f.tool.probes, f.tool.resets, f.tool.erases, len(f.tool.writes), f.stops, f.starts)
			}
		})
	}
}

func TestFlashNoSerialRetryMissingPort(t *testing.T) {
	f := newFlashFixture(t)
	f.tool.probeErr = errFlashNoSerial
	f.actions.identity = func(_ context.Context, port string, _ time.Duration) (map[string]string, error) {
		if port != "CHOSEN" {
			t.Fatal("switched to a different display", port)
		}
		if f.tool.probes > 0 {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	err := f.run(context.Background(), flashOptions{Port: "CHOSEN"}, "y\n")
	if err == nil || !strings.Contains(err.Error(), "CHOSEN") || !strings.Contains(err.Error(), "pipkin flash") ||
		f.tool.probes != 1 || f.tool.resets != 0 || f.tool.erases != 0 || len(f.tool.writes) != 0 || f.starts != 1 {
		t.Fatal(err, f.output.String())
	}
}

func TestFlashNoSerialRetryRechecksIdentityAndRequiresConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, version, answer, want string
		probes, resets, writes      int
	}{
		{"now-up-to-date", "2.0.1", "y\n", "up to date", 1, 0, 0},
		{"retry-only", "2.0.0", "y\n", "Update now?", 2, 1, 0},
		{"confirmed-update", "2.0.0", "yes\ny\n", "2.0.1 is running", 3, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlashFixture(t)
			// Only the reconnected display answers the identity request.
			f.final = testFlashIdentity(tc.version)
			f.tool.onProbe = func(_ context.Context, probe int) {
				if probe == 1 {
					f.tool.probeErr = fmt.Errorf("esptool failed: %w: exit status 2", errFlashNoSerial)
				} else {
					f.tool.probeErr = nil
					f.final = testFlashIdentity("2.0.1")
				}
			}
			if err := f.run(context.Background(), flashOptions{Port: "CHOSEN"}, tc.answer); err != nil || !strings.Contains(f.output.String(), tc.want) {
				t.Fatal(err, f.output.String())
			}
			for _, port := range f.tool.probePorts {
				if port != "CHOSEN" {
					t.Fatal("retry switched ports", f.tool.probePorts)
				}
			}
			if f.identities < 2 || f.tool.erases != 0 || f.stops != 1 || f.starts != 1 {
				t.Fatal("retry skipped identity, erased settings or failed to restore helper")
			}
			if f.tool.probes != tc.probes || f.tool.resets != tc.resets || len(f.tool.writes) != tc.writes {
				t.Fatalf("probes=%d resets=%d writes=%d", f.tool.probes, f.tool.resets, len(f.tool.writes))
			}
			if tc.writes == 1 && (len(f.tool.writes[0]) != 1 || f.tool.writes[0][0].Offset != applicationOffset) {
				t.Fatal("the reconnected display should receive an application-only update", f.tool.writes)
			}
		})
	}
}

func TestFlashUpToDateReinstallAndDowngrade(t *testing.T) {
	for _, scenario := range []string{"up-to-date", "reinstall", "newer", "explicit-downgrade"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFlashFixture(t)
			f.initial = testFlashIdentity("2.0.1")
			options := flashOptions{}
			if scenario == "reinstall" {
				options.Reinstall = true
			}
			if scenario == "newer" || scenario == "explicit-downgrade" {
				f.initial["firmware"] = "2.1.0"
			}
			if scenario == "explicit-downgrade" {
				options.Version = "2.0.1"
			}
			err := f.run(context.Background(), options, "y\n")
			if (scenario == "newer") != (err != nil) {
				t.Fatal(err)
			}
			wantWrites := 0
			if scenario == "reinstall" || scenario == "explicit-downgrade" {
				wantWrites = 1
			}
			if len(f.tool.writes) != wantWrites || f.tool.erases != 0 || f.starts != 1 {
				t.Fatal("version selection or restoration failed")
			}
		})
	}
}

func TestFlashStoredPipkinFirmwarePreservesSettings(t *testing.T) {
	for _, scenario := range []string{"recover-update", "older-major", "recover-reinstall", "recover-reinstall-v-prefix", "same-needs-reinstall", "same-v-prefix-needs-reinstall", "unsupported-layout", "newer-stored"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFlashFixture(t)
			storedVersion := "2.0.0"
			options := flashOptions{}
			if scenario == "older-major" {
				storedVersion = "1.4.0"
			}
			if scenario == "recover-reinstall" || scenario == "same-needs-reinstall" {
				storedVersion = "2.0.1"
				options.Reinstall = scenario == "recover-reinstall"
			}
			if scenario == "recover-reinstall-v-prefix" || scenario == "same-v-prefix-needs-reinstall" {
				storedVersion = "v2.0.1"
				options.Reinstall = scenario == "recover-reinstall-v-prefix"
			}
			if scenario == "unsupported-layout" {
				f.tool.table = []byte("different layout")
			}
			if scenario == "newer-stored" {
				storedVersion = "2.1.0"
			}
			f.tool.prefix = buildTestESPImage(storedVersion, strings.Repeat("a", 40))
			err := f.run(context.Background(), options, "yes\n")
			wantWrite := scenario == "recover-update" || scenario == "older-major" || scenario == "recover-reinstall" || scenario == "recover-reinstall-v-prefix"
			if wantWrite != (err == nil) || f.tool.erases != 0 || f.starts != 1 {
				t.Fatalf("stored firmware recovery: err=%v erases=%d starts=%d", err, f.tool.erases, f.starts)
			}
			if wantWrite {
				state := "installed but not responding"
				if scenario == "older-major" {
					state = "too old for this version of Pipkin"
				}
				if len(f.tool.writes) != 1 || len(f.tool.writes[0]) != 1 || f.tool.writes[0][0].Offset != 0x10000 || !strings.Contains(f.output.String(), state) {
					t.Fatal("stored firmware was treated as a new board", f.output.String())
				}
				if options.Reinstall && !strings.Contains(f.output.String(), "reinstall Pipkin 2.0.1") {
					t.Fatal("stored firmware reinstall was labelled as an update", f.output.String())
				}
			} else if len(f.tool.writes) != 0 {
				t.Fatal("rejected stored firmware was written")
			}
		})
	}
}

func TestFlashOrdersFirstInstallImagesBeforeErasingSettings(t *testing.T) {
	f := newFlashFixture(t)
	images := f.release.Manifest.Images
	images[0], images[2] = images[2], images[0]
	if err := f.run(context.Background(), flashOptions{}, "yes\n"); err != nil {
		t.Fatal(err)
	}
	if len(f.tool.writes) != 1 || len(f.tool.writes[0]) != 3 {
		t.Fatal("missing first-install images")
	}
	for i, offset := range []int64{0x1000, 0x8000, 0x10000} {
		if f.tool.writes[0][i].Offset != offset {
			t.Fatal("image ordering would fail after settings were erased")
		}
	}
}

func TestFlashFailureRestoresHelperAndReportsRecovery(t *testing.T) {
	for _, scenario := range []string{"download", "tool", "stop", "write", "wrong-version", "no-boot", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFlashFixture(t)
			boom := errors.New("simulated failure")
			switch scenario {
			case "download":
				f.loadErr = boom
			case "tool":
				f.prepareErr = boom
			case "stop":
				f.stopErr = boom
			case "write":
				f.tool.writeErr = boom
			case "wrong-version":
				f.final["firmware"] = "2.0.0"
			case "no-boot":
				f.final = nil
			case "restore":
				f.startErr = boom
			}
			err := f.run(context.Background(), flashOptions{}, "y\n")
			if err == nil {
				t.Fatal("failure reported success")
			}
			if scenario == "download" || scenario == "tool" {
				if f.stops != 0 || f.starts != 0 || f.tool.erases != 0 {
					t.Fatal("preparation failure disturbed helper/board")
				}
			} else if f.starts != 1 {
				t.Fatal("helper not restored on failure")
			}
			if len(f.tool.writes) != 0 && scenario != "restore" && !strings.Contains(err.Error(), "To fix it:") {
				t.Fatal("write failure did not explain recovery", err)
			}
			if scenario == "restore" && strings.Contains(err.Error(), "To fix it:") {
				t.Fatal("helper failure asked to reflash verified running firmware", err)
			}
		})
	}
}

func TestFlashLeavesAStoppedHelperStopped(t *testing.T) {
	f := newFlashFixture(t)
	f.running = false
	if err := f.run(context.Background(), flashOptions{}, "n\n"); err != nil || f.stops != 0 || f.starts != 0 {
		t.Fatal("a stopped helper was incorrectly started", err)
	}
}

func TestFlashConfirmationBoundaries(t *testing.T) {
	for _, answer := range []string{"y\n", "YES\r\n", "  yes \n"} {
		if yes, err := confirmFlashPrompt(context.Background(), strings.NewReader(answer), io.Discard, "? "); !yes || err != nil {
			t.Fatal(answer, yes, err)
		}
	}
	if yes, err := confirmFlashPrompt(context.Background(), strings.NewReader(strings.Repeat("y", 1024)+"\n"), io.Discard, "? "); yes || err == nil {
		t.Fatal("overlong answer accepted")
	}
	ctx := cancelledContext()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	if yes, err := confirmFlashPrompt(ctx, reader, io.Discard, "? "); yes || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled confirmation accepted", yes, err)
	}
}

func TestFlashCLIOptionsAndAmbiguousPorts(t *testing.T) {
	for _, args := range [][]string{{"--yes"}, {"--port", ""}, {"--version", ""}, {"--version", "main"}, {"--version", "1.0.0-beta"}, {"--port", "-oops"}, {"--port", "COM1\n"}, {"--version", strings.Repeat("9", 32) + ".0.0"}, {"extra"}} {
		if _, err := parseFlashOptions(args); err == nil {
			t.Fatal("invalid flash options accepted", args)
		}
	}
	for _, args := range [][]string{{"--port"}, {"--port", "--reinstall"}, {"--version="}} {
		if _, err := parseFlashOptions(args); err == nil || !strings.Contains(err.Error(), "needs a value") || !strings.HasPrefix(err.Error(), "--") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	options, err := parseFlashOptions([]string{"--port", "COM3", "--version", "v1.0.0", "--reinstall", "--demo"})
	if err != nil || options.Port != "COM3" || options.Version != "1.0.0" || !options.Reinstall || !options.Demo {
		t.Fatal(options, err)
	}
	session := &boardSession{}
	if _, err := session.chooseFlashPort(context.Background(), "", nil, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("missing port accepted")
	}
	if port, err := session.chooseFlashPort(context.Background(), "chosen", []string{"one", "two"}, strings.NewReader(""), io.Discard); err != nil || port != "chosen" {
		t.Fatal(port, err)
	}
	var argsSeen []string
	code, err := dispatch([]string{"flash", "--port", "COM4"}, "2.0.0", testCommands(t, io.Discard,
		map[string]func([]string) error{"flash": func(args []string) error { argsSeen = args; return nil }}), io.Discard)
	if code != 0 || err != nil || len(argsSeen) != 2 {
		t.Fatal("flash route failed", code, err, argsSeen)
	}
	for _, args := range [][]string{{"flash", "--help"}, {"help", "flash"}} {
		calls := 0
		var output bytes.Buffer
		if code, err := dispatch(args, "2.0.0", recordingCommands(&output, &calls), &output); code != 0 || err != nil || calls != 0 || !strings.Contains(output.String(), "--reinstall") || strings.Contains(output.String(), "--demo") {
			t.Fatal("flash help has side effects or shows the hidden demo option", code, err)
		}
	}
}

func TestFirmwareManifestRejectsUnsafeContracts(t *testing.T) {
	base := testFirmwareRelease(t, "2.0.0").Manifest
	for _, change := range []func(*firmwareManifest){
		func(m *firmwareManifest) { m.Product = "other" },
		func(m *firmwareManifest) { m.Version = "2.0.1" },
		func(m *firmwareManifest) { m.SourceRevision = "unknown" },
		func(m *firmwareManifest) { m.Board = "esp32-s3" },
		func(m *firmwareManifest) { m.Images[0].Offset = 0x9000 },
		func(m *firmwareManifest) { m.Images[0].File = "../bootloader.bin" },
		func(m *firmwareManifest) { m.Images[0].Size = 1 << 20 },
		func(m *firmwareManifest) { m.Images[1].Size = 4096 },
		func(m *firmwareManifest) { m.Images[2].SHA256 = "bad" },
		func(m *firmwareManifest) { m.Images[1].Role = "bootloader" },
	} {
		data, _ := json.Marshal(base)
		var manifest firmwareManifest
		json.Unmarshal(data, &manifest)
		change(&manifest)
		if err := validateFirmwareManifest(manifest, "v2.0.0"); err == nil {
			t.Fatalf("unsafe contract accepted: %+v", manifest)
		}
	}
	if err := validateFirmwareManifest(base, "v2.0.0"); err != nil {
		t.Fatal(err)
	}
	// Firmware must share the CLI's major version, which is the protocol version.
	for version, want := range map[string]string{"1.4.0": "too old", "3.0.0": "pipkin update"} {
		other := base
		other.Version = version
		if err := validateFirmwareManifest(other, "v"+version); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("firmware %s: %v", version, err)
		}
	}
}
