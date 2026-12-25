package pipkin

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A separate opt-in command keeps prompt receipt out of the five lifecycle hooks.
var questionMatchers = map[string]string{
	"PreToolUse":       "^request_user_input$",
	"PostToolUse":      "^request_user_input(_async)?$",
	"UserPromptSubmit": "",
}

const (
	asyncQuestion = "request_user_input_async"
	maxQuestions  = 64
)

// Only the reply envelope carries a card identity. Ordinary steering messages
// and subsequent model calls do not answer a question.
func answers(prompt string, closeCard func(string, int)) {
	const prefix = "<send_user_message_question_reply>"
	const suffix = "</send_user_message_question_reply>"
	prompt = strings.TrimSpace(prompt)
	if strings.HasPrefix(prompt, "# Context from my IDE setup:") {
		prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
		const sep = "\n## My request for Codex:\n"
		if i := strings.LastIndex(prompt, sep); i >= 0 {
			prompt = strings.TrimSpace(prompt[i+len(sep):])
		}
	}
	body, ok := strings.CutPrefix(prompt, prefix)
	if !ok {
		return
	}
	body, ok = strings.CutSuffix(body, suffix)
	if !ok {
		return
	}
	type answer struct {
		ID string `json:"questionItemId"`
	}
	var rows []answer
	if json.Unmarshal([]byte(body), &rows) != nil {
		var single answer
		if json.Unmarshal([]byte(body), &single) != nil {
			return
		}
		rows = []answer{single}
	}
	if len(rows) > maxQuestions {
		return
	}
	for _, row := range rows {
		var parts []json.RawMessage
		var tool, call string
		var index *int
		if json.Unmarshal([]byte(row.ID), &parts) == nil && len(parts) == 3 &&
			json.Unmarshal(parts[0], &tool) == nil && tool == asyncQuestion &&
			json.Unmarshal(parts[1], &call) == nil && call != "" &&
			json.Unmarshal(parts[2], &index) == nil && index != nil && *index >= 0 && *index < maxQuestions {
			closeCard(call, *index)
		}
	}
}

// One empty marker per question. Duplicate signals are idempotent and different
// cards can arrive concurrently without rewriting one another's state.
func recordQuestion(dir string, r io.Reader) {
	var e struct {
		hookEvent
		Tool     string                         `json:"tool_name"`
		Call     string                         `json:"tool_use_id"`
		Input    struct{ Questions []struct{} } `json:"tool_input"`
		Response json.RawMessage                `json:"tool_response"`
		Prompt   string                         `json:"prompt"`
	}
	if decode(r, &e) != nil || !e.mainSession() || e.Turn == "" {
		return
	}
	session := "codex-" + hookID(e.Session)
	prefix := filepath.Join(dir, "q-"+session+"-"+hookID(e.Turn)+"-")
	path := func(call string, index int) string { return prefix + hookID(call+"#"+strconv.Itoa(index)) }
	closeCard := func(call string, index int) {
		_ = os.Remove(path(call, index))
	}
	if e.Event == "UserPromptSubmit" {
		answers(e.Prompt, closeCard)
		return
	}
	if e.Call == "" {
		return
	}
	count := 1
	switch {
	case e.Tool == "request_user_input" && e.Event == "PostToolUse":
		closeCard(e.Call, 0)
		return
	case e.Tool == "request_user_input" && e.Event == "PreToolUse":
		// The blocking tool returns only once the user responds.
	case e.Tool == asyncQuestion && e.Event == "PostToolUse":
		var text string
		if json.Unmarshal(e.Response, &text) == nil {
			e.Response = []byte(text)
		}
		var result struct{ Accepted bool }
		count = len(e.Input.Questions)
		if count == 0 || count > maxQuestions || json.Unmarshal(e.Response, &result) != nil || !result.Accepted {
			return
		}
	default:
		return
	}
	for i := range count {
		if f, err := os.OpenFile(path(e.Call, i), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
			f.Close()
		}
	}
}

func questionTurn(name string) string {
	key, ok := strings.CutPrefix(name, "q-codex-")
	if !ok {
		return ""
	}
	session, rest, _ := strings.Cut(key, "-")
	turn, call, _ := strings.Cut(rest, "-")
	if validDigest(session) && validDigest(turn) && validDigest(call) {
		return session + "-" + turn
	}
	return ""
}

// A Stop, interruption, session exit or next turn immediately makes old markers
// irrelevant. Reclaim abandoned markers after a day.
func pendingQuestions(ctx context.Context, dir string, files []os.DirEntry, now, wake time.Time) map[string]time.Time {
	pending := map[string]time.Time{}
	for _, file := range files {
		if ctx.Err() != nil {
			return nil
		}
		turn := questionTurn(file.Name())
		if turn == "" {
			continue
		}
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			continue
		}
		if now.Sub(info.ModTime()) >= hookRetention {
			_ = os.Remove(filepath.Join(dir, file.Name()))
			continue
		}
		if at := info.ModTime(); !at.Before(wake) && !at.After(now) && at.After(pending[turn]) {
			pending[turn] = at
		}
	}
	return pending
}
