package pipkin

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func hookFixture(t *testing.T) (string, func(string, string, string, string)) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir, func(session, turn, event, fields string) {
		raw := fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"turn_id":%q%s}`, event, session, turn, fields)
		if !json.Valid([]byte(raw)) {
			t.Fatal("invalid fixture", raw)
		}
		runEventHook(dir, strings.NewReader(raw), hookStates[event] == "")
	}
}

func checkHooks(t *testing.T, dir string, now, wake time.Time, states map[string]string) {
	t.Helper()
	want := map[string]string{}
	for session, status := range states {
		want["codex:"+hookID(session)] = status
	}
	got := map[string]string{}
	p := normalizeTaskProvider(hookTasks(t.Context(), dir, now, wake))
	for _, row := range p.Tasks {
		if row.UpdatedAt != nil {
			t.Fatal("hook receipt time is not a source timestamp")
		}
		got[row.ID] = row.Status
	}
	if !maps.Equal(got, want) || (len(want) == 0 && p.Coverage != "unavailable") {
		t.Fatalf("got %+v, want %v", p, want)
	}
}

func TestCodexTaskLifecycle(t *testing.T) {
	dir, send := hookFixture(t)
	const id = "../private-session"
	step := func(turn, event, fields, want string) {
		t.Helper()
		send(id, turn, event, fields)
		states := map[string]string{}
		if want != "" {
			states[id] = want
		}
		checkHooks(t, dir, time.Now(), time.Time{}, states)
	}
	step("private", "PreModelRequest", `,"kind":"background_compaction"`, "")
	step("private", "PreModelRequest", `,"request_id":"private-request"`, "working")
	step("private", "Stop", `,"agent_id":"child"`, "working")
	step("private", "PermissionRequest", `,"agent_type":"child"`, "working")
	step("private", "PermissionRequest", `,"tool_input":{"command":"private"}`, "needs_attention")
	step("private", "Stop", `,"last_assistant_message":"private-answer"`, "idle")
	step("private", "PreModelRequest", `,"request_id":"private-request"`, "idle")
	step("private", "PreModelRequest", `,"request_id":"new"`, "working")
	step("new", "PreModelRequest", "", "working")
	for _, late := range []string{"PreModelRequest", "Stop", "Interrupt", "PermissionRequest"} {
		step("private", late, "", "working")
	}
	step("new", "Interrupt", "", "idle")
	step("new", "PermissionRequest", "", "idle")
	step("", "SessionEnd", "", "")
	if data, err := os.ReadFile(filepath.Join(dir, "codex.json")); err != nil || string(data) != "{}" {
		t.Fatal("Stop refresh hint missing", err)
	}
}

func TestCodexQuestionCards(t *testing.T) {
	dir, send := hookFixture(t)
	check := func(a, b string) {
		t.Helper()
		checkHooks(t, dir, time.Now().Add(time.Second), time.Time{}, map[string]string{"a": a, "b": b})
	}
	const question = `,"tool_name":"request_user_input_async","tool_use_id":"private-call","tool_input":{"questions":[{"title":"private"},{}]},"tool_response":`
	const accepted = question + `"{\"accepted\":true}"`
	for _, session := range []string{"a", "b"} {
		send(session, "t", "PreModelRequest", "")
		send(session, "t", "PostToolUse", question+`{"accepted":false}`)
		send(session, "t", "PostToolUse", accepted+`,"agent_id":"child"`)
	}
	check("working", "working")
	for _, session := range []string{"a", "b", "b"} {
		send(session, "t", "PostToolUse", accepted)
	}
	send("a", "t", "PreModelRequest", "")
	check("needs_attention", "needs_attention")
	reply := func(turn, prefix string, index int) {
		body := fmt.Sprintf(`<send_user_message_question_reply>[{"questionItemId":"[\"request_user_input_async\",\"private-call\",%d]","answer":"private reply"}]</send_user_message_question_reply>`, index)
		send("a", turn, "UserPromptSubmit", fmt.Sprintf(`,"prompt":%q`, prefix+body))
	}
	reply("t", "ordinary message with example ", 0)
	reply("other", "", 0)
	reply("t", "", 1)
	check("needs_attention", "needs_attention")
	reply("t", "# Context from my IDE setup:\r\nfile\r\n## My request for Codex:\r\n", 0)
	check("working", "needs_attention")
	const blocking = `,"tool_name":"request_user_input","tool_use_id":"private-blocking"`
	send("a", "t", "PreToolUse", blocking)
	check("needs_attention", "needs_attention")
	send("a", "t", "PostToolUse", blocking)
	check("working", "needs_attention")
	// A skipped card may have no reply. Stop and the next turn supersede it.
	checkHooks(t, dir, time.Now().Add(hookTTL+time.Second), time.Time{}, nil)
	send("b", "t", "Stop", "")
	check("working", "idle")
	send("b", "other", "PreModelRequest", "")
	check("working", "working")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 5 { // two snapshots, two markers, one refresh hint
		t.Fatalf("unexpected event files %v: %v", files, err)
	}
	for _, file := range files {
		info, err := file.Info()
		if err != nil || !isEventFile(file.Name()) || runtime.GOOS != "windows" && info.Mode().Perm()&077 != 0 {
			t.Fatal("unexpected event file or permissions", file, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil || strings.Contains(string(b), "private") || strings.HasPrefix(file.Name(), "q-") && len(b) != 0 {
			t.Fatal("event cache must not store raw data", err)
		}
	}
}

func TestCodexQuestionAfterLongTool(t *testing.T) {
	dir, send := hookFixture(t)
	now := time.Now().Truncate(time.Second)
	recordHook(dir, strings.NewReader(`{"session_id":"a","turn_id":"t","hook_event_name":"PreModelRequest"}`), now.Add(-2*hookTTL))
	checkHooks(t, dir, now, time.Time{}, nil)
	send("a", "t", "PreToolUse", `,"tool_name":"request_user_input","tool_use_id":"call"`)
	marker := filepath.Join(dir, "q-codex-"+hookID("a")+"-"+hookID("t")+"-"+hookID("call#0"))
	if err := os.Chtimes(marker, now, now); err != nil {
		t.Fatal(err)
	}
	checkHooks(t, dir, now.Add(-time.Second), time.Time{}, nil)
	checkHooks(t, dir, now, time.Time{}, map[string]string{"a": "needs_attention"})
	checkHooks(t, dir, now.Add(hookTTL), time.Time{}, nil)
	checkHooks(t, dir, now.Add(time.Second), now.Add(time.Second), nil)
	// A later model request cannot revive an expired Question in the same turn.
	later := now.Add(hookTTL + time.Minute)
	recordHook(dir, strings.NewReader(`{"session_id":"a","turn_id":"t","hook_event_name":"PreModelRequest"}`), later)
	checkHooks(t, dir, later, time.Time{}, map[string]string{"a": "working"})
	checkHooks(t, dir, now.Add(24*time.Hour), time.Time{}, nil)
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatal("abandoned marker retained")
	}
}

func TestCodexAbandonedSnapshots(t *testing.T) {
	dir, _ := hookFixture(t)
	now := time.Now()
	old := now.Add(-hookRetention - time.Minute)
	for _, id := range []string{"stale", "rewritten", "unrelated"} {
		path := filepath.Join(dir, "codex-"+hookID(id)+".json")
		s := hookSnapshot{Turn: hookID("turn"), State: "working", At: old}
		if id == "unrelated" {
			s.Turn = "not-a-digest"
		}
		if err := writeJSON(path, s); err != nil {
			t.Fatal(err)
		}
		if id != "rewritten" {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkHooks(t, dir, now, now, nil)
	for _, id := range []string{"stale", "rewritten", "unrelated"} {
		_, err := os.Lstat(filepath.Join(dir, "codex-"+hookID(id)+".json"))
		if id == "stale" && !os.IsNotExist(err) || id != "stale" && err != nil {
			t.Fatal("incorrect snapshot cleanup", id, err)
		}
	}
}

func TestCodexInvalidHookInput(t *testing.T) {
	dir, _ := hookFixture(t)
	for _, raw := range []string{
		`{"session_id":"a","hook_event_name":"Stop"}`,
		`{"turn_id":"t","hook_event_name":"Stop"}`,
		`{"turn_id":"t","session_id":"a","hook_event_name":"Stop"} {}`,
		`{"turn_id":"t","session_id":"a","hook_event_name":"PostToolUse","tool_name":"unknown","tool_use_id":"x"}`,
	} {
		runEventHook(dir, strings.NewReader(raw), false)
		runEventHook(dir, strings.NewReader(raw), true)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("bad input left events", err)
	}
	for _, name := range []string{"codex-unrelated.json", "q-codex-foo", "codex-" + hookID("a") + ".json.bak", "q-codex-" + strings.Repeat("-", 98)} {
		if isEventFile(name) {
			t.Errorf("unrelated file %q marked as owned", name)
		}
	}
}
