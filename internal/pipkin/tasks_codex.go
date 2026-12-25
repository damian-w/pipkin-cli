package pipkin

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Use synchronous dispatch to preserve per-session ordering. PreModelRequest
// includes retries and resumes, without needing prompt or tool result hooks.
var hookStates = map[string]string{
	"PreModelRequest":   "working",
	"PermissionRequest": "needs_attention",
	"Stop":              "idle",
	"Interrupt":         "idle",
	"SessionEnd":        "closed",
}

type hookSnapshot struct {
	Turn     string    `json:"turn"`
	State    string    `json:"state"`
	At       time.Time `json:"at"`
	Previous string    `json:"previous,omitempty"`
	Request  string    `json:"request,omitempty"`
}

func hookID(s string) string { return sha256Hex([]byte(s))[:32] }

type hookEvent struct {
	Event     string `json:"hook_event_name"`
	Session   string `json:"session_id"`
	Turn      string `json:"turn_id"`
	Agent     string `json:"agent_id"`
	AgentType string `json:"agent_type"`
	Kind      string `json:"kind"`
	Request   string `json:"request_id"`
}

func (e hookEvent) mainSession() bool {
	return e.Session != "" && e.Agent == "" && e.AgentType == "" && e.Kind != "background_compaction"
}

// Hooks must remain silent and never decide permissions or block a request
// when the event is malformed, the cache is missing, or a write fails.
func runEventHook(dir string, input io.Reader, questions bool) {
	if privateDir(dir) != nil {
		return
	}
	if questions {
		recordQuestion(dir, input)
	} else {
		recordHook(dir, input, time.Now())
	}
}

func recordHook(dir string, r io.Reader, now time.Time) {
	// Ignore all content including tool arguments, assistant messages and paths.
	var e hookEvent
	if decode(r, &e) != nil || !e.mainSession() {
		return
	}
	state := hookStates[e.Event]
	if state == "" {
		return
	}
	name := "codex-" + hookID(e.Session) + ".json"
	path := filepath.Join(dir, name)
	if state == "closed" {
		_ = os.Remove(path)
		return
	}
	if e.Turn == "" {
		return
	}
	s := hookSnapshot{Turn: hookID(e.Turn), State: state, At: now}
	if state == "working" && e.Request != "" {
		s.Request = hookID(e.Request)
	}
	var old hookSnapshot
	if readCache(path, &old) && validDigest(old.Turn) && !now.Before(old.At) && now.Sub(old.At) < hookTTL {
		// Retain one predecessor so delayed model retries cannot reopen the
		// replaced turn. A stop/approval alone cannot supersede another turn.
		// A separate Stop hook can request another model step in the same turn.
		// Only a distinct request ID proves a continuation after a Stop.
		if old.Turn == s.Turn && s.Request == "" && validDigest(old.Request) {
			s.Request = old.Request
		}
		resume := state == "working" && validDigest(old.Request) && s.Request != old.Request
		if s.Turn == old.Previous || old.Turn == s.Turn && old.State == "idle" && !resume {
			return
		}
		if validDigest(old.Previous) {
			s.Previous = old.Previous
		}
		if old.Turn != s.Turn {
			if state != "working" {
				return
			}
			s.Previous = old.Turn
		}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	writeEventFile(dir, name, data)
	if e.Event == "Stop" {
		// A usage refresh hint survives a concurrent SessionEnd.
		writeEventFile(dir, "codex.json", []byte("{}"))
	}
}

func writeEventFile(dir, name string, data []byte) {
	if tmp, err := writeTempFile(dir, ".hook-*", data, false); err == nil && os.Rename(tmp, filepath.Join(dir, name)) != nil {
		_ = os.Remove(tmp)
	}
}

// The feed is incomplete by design. An expired observation says nothing about
// whether a long tool finished or a user is still considering an approval.
const (
	hookTTL       = 5 * time.Minute
	hookRetention = 24 * time.Hour
)

func validDigest(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func eventSession(name string) string {
	session, ok := strings.CutSuffix(name, ".json")
	id, codex := strings.CutPrefix(session, "codex-")
	if ok && codex && validDigest(id) {
		return id
	}
	return ""
}

func isEventFile(name string) bool {
	return name == "codex.json" || eventSession(name) != "" || questionTurn(name) != ""
}

func collectCodexTasks(ctx context.Context) TaskProvider {
	return hookTasks(ctx, eventDir(), time.Now(), lastWake())
}

func hookTasks(ctx context.Context, dir string, now, wake time.Time) TaskProvider {
	if privateDir(dir) != nil {
		return TaskProvider{Coverage: "unavailable"}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return TaskProvider{Coverage: "unavailable"}
	}
	pending := pendingQuestions(ctx, dir, files, now, wake)
	p := TaskProvider{Coverage: "partial"}
	for _, file := range files {
		if ctx.Err() != nil {
			return TaskProvider{Coverage: "unavailable"}
		}
		id := eventSession(file.Name())
		if id == "" {
			continue
		}
		path := filepath.Join(dir, file.Name())
		var s hookSnapshot
		if !readCache(path, &s) || !validDigest(s.Turn) || s.At.IsZero() {
			continue
		}
		if s.State != "working" && s.State != "idle" && s.State != "needs_attention" {
			continue
		}
		asked := pending[id+"-"+s.Turn]
		if now.Sub(s.At) >= hookRetention && asked.IsZero() {
			// SessionEnd may never arrive after a crash. Recheck the current
			// file's age in case a hook replaced it while we read the snapshot.
			if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) >= hookRetention {
				_ = os.Remove(path)
			}
			continue
		}
		if s.At.Before(wake) || s.At.After(now) {
			continue
		}
		if now.Sub(asked) < hookTTL && !asked.IsZero() && s.State == "working" {
			// A matching question is a real signal even after a long tool.
			// Reading its marker again must never renew its lifetime.
			s.State = "needs_attention"
			if asked.After(s.At) {
				s.At = asked
			}
		}
		if now.Sub(s.At) >= hookTTL {
			continue
		}
		p.Tasks = append(p.Tasks, Task{ID: "codex:" + id, Status: s.State})
	}
	return p
}
