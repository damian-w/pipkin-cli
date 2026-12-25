package pipkin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeUsageNormalization(t *testing.T) {
	r, err := parseClaudeUsage([]byte(`{"five_hour":{"utilization":13.25,"resets_at":"2026-09-29T15:00:00.123Z"},"seven_day":{"utilization":50,"resets_at":null},"seven_day_sonnet":{"utilization":25,"resets_at":"2026-10-02T00:00:00Z"},"seven_day_opus":null,"limits":[{"kind":"weekly_scoped","percent":42,"scope":{"model":{"display_name":"Fable"}},"resets_at":"2026-10-01T00:00:00Z"}],"extra_usage":{"is_enabled":true,"used_credits":1250,"monthly_limit":5000},"seven_day_breakdown":{"as_of":"2026-09-29T12:00:00Z","utilization":10}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Observed != 1790683200 || r.Session == nil || r.Session.Used != 133 || r.Session.Reset != 1790694000 || r.Weekly.Used != 500 || r.Weekly.Reset != 0 {
		t.Fatal("window conversion failed")
	}
	if len(r.Models) != 2 || r.Models["sonnet"].Used != 250 || r.Models["fable"].Used != 420 {
		t.Fatal("model limits missing")
	}
	if *r.ExtraUsage.Used != 12.5 || *r.ExtraUsage.Limit != 50 || *r.ExtraUsage.Remaining != 37.5 {
		t.Fatal("extra usage cents were not converted")
	}
	if _, err := parseClaudeUsage([]byte(`{"five_hour":null,"seven_day":null}`)); err == nil {
		t.Fatal("missing windows accepted")
	}
}

func TestClaudeSessionNotStarted(t *testing.T) {
	for _, c := range []struct {
		name, raw  string
		notStarted bool
		missing    bool
		reset      int64
	}{
		{name: "idle", raw: `{"utilization":0,"resets_at":null}`, notStarted: true},
		{name: "missing reset", raw: `{"utilization":0}`},
		{name: "empty reset", raw: `{"utilization":0,"resets_at":""}`},
		{name: "invalid reset", raw: `{"utilization":0,"resets_at":"invalid"}`},
		{name: "out of range reset", raw: `{"utilization":0,"resets_at":"1970-01-01T00:00:00Z"}`},
		{name: "malformed reset", raw: `{"utilization":0,"resets_at":123}`, missing: true},
		{name: "missing utilization", raw: `{"resets_at":null}`, missing: true},
		{name: "missing session", raw: `null`, missing: true},
		{name: "nonzero usage", raw: `{"utilization":10,"resets_at":null}`},
		{name: "rounded usage", raw: `{"utilization":0.01,"resets_at":null}`},
		{name: "negative usage", raw: `{"utilization":-1,"resets_at":null}`, missing: true},
		{name: "active zero usage", raw: `{"utilization":0,"resets_at":"2026-09-29T15:00:00Z"}`, reset: 1790694000},
		{name: "active", raw: `{"utilization":10,"resets_at":"2026-09-29T15:00:00Z"}`, reset: 1790694000},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := parseClaudeUsage([]byte(`{"five_hour":` + c.raw + `,"seven_day":{"utilization":0,"resets_at":null}}`))
			if err != nil || (r.Session == nil) != c.missing {
				t.Fatalf("session parsing: reading=%+v err=%v", r, err)
			}
			if r.Weekly.NotStarted {
				t.Fatal("idle session state inferred for weekly allowance")
			}
			if c.missing {
				return
			}
			if r.Session.NotStarted != c.notStarted || r.Session.Reset != c.reset {
				t.Fatalf("session=%+v", r.Session)
			}
			fields := usageFields(r)
			raw, err := json.Marshal(r.Session)
			if err != nil || strings.Contains(string(raw), `"not_started":true`) != c.notStarted {
				t.Fatalf("JSON session=%s err=%v", raw, err)
			}
			if c.notStarted {
				if !strings.Contains(fields, "session=not_started session_id=current session_seconds=18000") || strings.Contains(fields, "session_used=") || strings.Contains(fields, "session_reset=") {
					t.Fatalf("idle packet=%s", fields)
				}
			} else if !strings.Contains(fields, "session=metered") || strings.Contains(fields, "not_started") {
				t.Fatalf("metered packet=%s", fields)
			}
		})
	}
}

func TestClaudeControl(t *testing.T) {
	const replies = `{"type":"system","debug":"private"}
{"type":"control_response","response":{"request_id":"initialize","subtype":"success","response":{"claude_code_version":"2.1.358","stored_login_organization_uuid":"private","account":{"email":"private@example.invalid"}}}}
{"type":"control_response","response":{"request_id":"get_usage","subtype":"success","response":{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":11},"seven_day":{"utilization":2},"model_scoped":[{"display_name":"Fable","utilization":0},{"display_name":"weekly","utilization":86}],"extra_usage":{"is_enabled":true,"used_credits":10}},"behaviors":"private"}}}`
	var sent bytes.Buffer
	run := func(data string) (*Reading, error) {
		sent.Reset()
		return claudeReport(json.NewEncoder(&sent), bufio.NewScanner(strings.NewReader(data)), identity{"private@example.invalid", "private"}, "test-salt")
	}
	r, err := run(replies)
	if err != nil {
		t.Fatal(err)
	}
	if r.Observed != 0 || r.Banked != nil || len(r.Models) != 1 || r.Session.Used != 110 || r.Weekly.Used != 20 || r.Models["fable"].Used != 0 || r.ExtraUsage == nil || r.ExtraUsage.Used == nil || *r.ExtraUsage.Used != 0.1 {
		t.Fatalf("bad fallback snapshot %+v", r)
	}
	out, _ := json.Marshal(r)
	if bytes.Contains(out, []byte("private")) || strings.Count(sent.String(), "\n") != 2 || strings.Count(sent.String(), `"type":"control_request"`) != 2 || !strings.Contains(sent.String(), `"skip_behaviors":true`) {
		t.Fatalf("unexpected control traffic %s %s", sent.String(), out)
	}
	if _, err := run(strings.Replace(replies, `"rate_limits_available":true`, `"rate_limits_available":false`, 1)); err == nil {
		t.Fatal("accepted unavailable limits")
	}
	for _, version := range []string{"2.1.357", "2.1.+358", "2.2.0", "3.0.0", ""} {
		if _, err := run(strings.Replace(replies, "2.1.358", version, 1)); err == nil || strings.Contains(sent.String(), "get_usage") {
			t.Fatal("unverified version requested usage", version)
		}
	}
	if _, err := run(strings.ReplaceAll(replies, "success", "error")); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsanitized control failure")
	}
}

func TestClaudeWorkspaceMismatch(t *testing.T) {
	const init = `{"type":"control_response","response":{"request_id":"initialize","subtype":"success","response":{"claude_code_version":"2.1.358","stored_login_organization_uuid":"other","account":{"email":"a@example.invalid"}}}}`
	var sent bytes.Buffer
	r, err := claudeReport(json.NewEncoder(&sent), bufio.NewScanner(strings.NewReader(init)), identity{"a@example.invalid", "expected"}, "test-salt")
	if !errors.Is(err, errSwitched) || r != nil || strings.Contains(sent.String(), "get_usage") {
		t.Fatal("queried mismatched workspace", err)
	}
}

func TestClaudeExtraUsage(t *testing.T) {
	x := claudeExtra([]byte(`{"is_enabled":true,"used_credits":1250,"monthly_limit":5000,"resets_at":"2026-09-29T15:00:00Z"}`))
	if x == nil || !x.Enabled || x.Currency != "USD" || *x.Used != 12.5 || *x.Limit != 50 || *x.Remaining != 37.5 || x.Reset != 1790694000 {
		t.Fatal(x)
	}
	x = claudeExtra([]byte(`{"is_enabled":true,"currency":"aud","used_credits":125,"monthly_limit":0}`))
	if x == nil || x.Currency != "AUD" || *x.Used != 1.25 || x.Limit != nil || x.Remaining != nil {
		t.Fatal(x)
	}
	x = claudeExtra([]byte(`{"used_credits":200,"monthly_limit":100}`))
	if x == nil || *x.Remaining != 0 {
		t.Fatal(x)
	}
	if claudeExtra([]byte("null")) != nil || claudeExtra([]byte(`{"used_credits":"bad"}`)) != nil {
		t.Fatal("invalid extra usage")
	}
}

func TestClaudeMatchedCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	id := identity{"me@example.invalid", testOrg}
	base := `{"oauthAccount":{"accountUuid":"00000000-0000-4000-8000-000000000020","emailAddress":"me@example.invalid","organizationUuid":"` + testOrg + `"},
 "unrelated":"private","cachedUsageUtilization":{"accountUuid":"00000000-0000-4000-8000-000000000020","fetchedAtMs":1798204656000,
 "utilization":{"five_hour":{"utilization":1},"seven_day":{"utilization":2},
 "limits":[{"kind":"weekly_scoped","percent":3,"scope":{"model":{"display_name":"Fable"}}}]}}}`
	for _, tc := range []struct {
		old, new string
		matched  bool
	}{
		{"", "", true}, {"000000000020", "000000000021", false}, {"me@example.invalid", "you@example.invalid", false},
		{testOrg, "00000000-0000-4000-8000-000000000010", false},
		{"1798204656000", "1798205656000", false}, {"1798204656000", "0", false},
		{`"utilization":1`, `"utilization":2`, false}, {`"percent":3`, `"percent":4`, false},
		{`"utilization":2`, `"utilization":5`, false}, {"Fable", "Unknown", false},
		{"cachedUsageUtilization", "cachedMissing", false},
		{`"limits":`, `"extra_usage":{"is_enabled":true},"limits":`, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(strings.Replace(base, tc.old, tc.new, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		now := time.Unix(1798204656+400, 0)
		r, err := parseClaudeUsage([]byte(`{"five_hour":{"utilization":1},"seven_day":{"utilization":2},"model_scoped":[{"display_name":"Fable","utilization":3}]}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Plan = "max"
		r.matchClaudeTime(id, now)
		if (r.Observed == 1798204656) != tc.matched || !tc.matched && r.Observed != 0 {
			t.Fatalf("bad age for %+v", tc)
		}
		data, _ := json.Marshal(r)
		for _, secret := range []string{"private", id.user, id.workspace, "000000000020"} {
			if strings.Contains(string(data), secret) {
				t.Fatal("leaked profile")
			}
		}
	}
}
