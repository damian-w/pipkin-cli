package pipkin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Use only control messages, never a user prompt. Discard notifications,
// account details and any private error text.
func control(send *json.Encoder, lines *bufio.Scanner, op string, dst any) error {
	req := map[string]any{"subtype": op}
	if op == "get_usage" {
		req["skip_behaviors"] = true
	}
	if send.Encode(map[string]any{"type": "control_request", "request_id": op, "request": req}) == nil {
		for lines.Scan() {
			var m struct {
				Type     string
				Response struct {
					ID       string `json:"request_id"`
					Subtype  string
					Response json.RawMessage
				}
			}
			if json.Unmarshal(lines.Bytes(), &m) != nil {
				break
			}
			if m.Type != "control_response" || m.Response.ID != op {
				continue
			}
			if m.Response.Subtype == "success" && json.Unmarshal(m.Response.Response, dst) == nil {
				return nil
			}
			break
		}
	}
	return errors.New("Claude Code " + op + " failed or timed out")
}

func fetchClaudeUsage(ctx context.Context, salt string) (*Reading, error) {
	active, err := claudeLogin(ctx)
	if err != nil {
		return nil, err
	}
	send, lines, closeClient, err := startClient(ctx, "claude", "-p",
		"--safe-mode", "--no-session-persistence", "--session-id", usageSessionID(),
		"--strict-mcp-config", "--tools", "", "--permission-mode", "dontAsk",
		"--input-format", "stream-json", "--output-format", "stream-json", "--verbose")
	if err != nil {
		return nil, err
	}
	r, err := claudeReport(send, lines, active, salt)
	checked := time.Now()
	closeClient()
	if err != nil {
		return nil, err
	}
	after, err := claudeLogin(ctx)
	if err != nil {
		return nil, err
	}
	if err := active.verify(after); err != nil {
		return nil, err
	}
	r.matchClaudeTime(active, checked)
	desktopGrants(r, active.workspace, time.Now())
	return r, nil
}

func claudeReport(send *json.Encoder, lines *bufio.Scanner, active identity, salt string) (*Reading, error) {
	var init struct {
		Account struct{ Email string }
		Version string `json:"claude_code_version"`
		Org     string `json:"stored_login_organization_uuid"`
	}
	if err := control(send, lines, "initialize", &init); err != nil {
		return nil, err
	}
	// Older builds can silently ignore skip_behaviors and inspect local history.
	suffix, supported := strings.CutPrefix(init.Version, "2.1.")
	patch, err := strconv.ParseUint(suffix, 10, 32)
	if !supported || err != nil || patch < 358 {
		return nil, errors.New("usage requires Claude Code 2.1.358 or a newer 2.1 build")
	}
	if err := active.verify(identity{strings.ToLower(init.Account.Email), init.Org}); err != nil {
		return nil, err
	}
	var u struct {
		Plan      string          `json:"subscription_type"`
		Available bool            `json:"rate_limits_available"`
		Limits    json.RawMessage `json:"rate_limits"`
	}
	if err := control(send, lines, "get_usage", &u); err != nil {
		return nil, err
	}
	if !u.Available {
		return nil, errors.New("no subscription usage returned by Claude Code")
	}
	r, err := parseClaudeUsage(u.Limits)
	if err != nil {
		return nil, err
	}
	r.Account = active.digest("a", salt)
	r.Source, r.Plan, r.ReportsBanked = "claude-code", u.Plan, true
	return r, nil
}

type claudeWindow struct {
	Name  string          `json:"display_name"`
	Used  *float64        `json:"utilization"`
	Reset json.RawMessage `json:"resets_at"`
}

func (w claudeWindow) value(seconds int64) *Window {
	if w.Used == nil || *w.Used < 0 || *w.Used > 100 || len(w.Reset) > 0 && w.Reset[0] != '"' && string(w.Reset) != "null" {
		return nil
	}
	return &Window{Used: usedTenths(*w.Used), Reset: claudeDate(w.Reset), Seconds: seconds,
		NotStarted: seconds == 5*3600 && *w.Used == 0 && string(w.Reset) == "null"}
}

func claudeDate(raw json.RawMessage) int64 {
	var t time.Time
	if json.Unmarshal(raw, &t) != nil {
		return 0
	}
	return validEpoch(float64(t.Unix()))
}

// Normalize both CLI and local cache windows so timestamps are only borrowed
// for a matching snapshot. A CLI fallback can be up to an hour old.
func parseClaudeUsage(raw []byte) (*Reading, error) {
	var payload map[string]json.RawMessage
	if json.Unmarshal(raw, &payload) != nil {
		return nil, errors.New("Claude usage response is invalid")
	}
	var breakdown struct {
		AsOf json.RawMessage `json:"as_of"`
	}
	_ = json.Unmarshal(payload["seven_day_breakdown"], &breakdown)
	r := &Reading{Observed: claudeDate(breakdown.AsOf), ExtraUsage: claudeExtra(payload["extra_usage"])}
	addModel := func(w claudeWindow) {
		name := strings.ToLower(strings.TrimSpace(w.Name))
		if v := w.value(7 * 86400); v != nil && name != "session" && name != "weekly" && validModelName(name) {
			if r.Models == nil {
				r.Models = make(map[string]*Window)
			}
			r.Models[name] = v
		}
	}
	window := func(value json.RawMessage) claudeWindow {
		var w claudeWindow
		if json.Unmarshal(value, &w) != nil {
			return claudeWindow{}
		}
		return w
	}
	r.Session = window(payload["five_hour"]).value(5 * 3600)
	r.Weekly = window(payload["seven_day"]).value(7 * 86400)
	for key, value := range payload {
		if name, ok := strings.CutPrefix(key, "seven_day_"); ok && name != "breakdown" {
			w := window(value)
			w.Name = name
			addModel(w)
		}
	}
	// The disk representation uses limits/weekly_scoped instead of model_scoped.
	var limits []struct {
		Kind    string
		Percent *float64
		Reset   json.RawMessage `json:"resets_at"`
		Scope   struct{ Model claudeWindow }
	}
	if json.Unmarshal(payload["limits"], &limits) == nil {
		for _, l := range limits {
			if l.Kind == "weekly_scoped" {
				addModel(claudeWindow{l.Scope.Model.Name, l.Percent, l.Reset})
			}
		}
	}
	var models []claudeWindow
	if json.Unmarshal(payload["model_scoped"], &models) == nil {
		for _, w := range models {
			addModel(w)
		}
	}
	if r.Session == nil && r.Weekly == nil && len(r.Models) == 0 && r.ExtraUsage == nil {
		return nil, errors.New("Claude usage response has no recognized limits")
	}
	return r, nil
}

// Convert provider cents to currency units once. A zero cap means uncapped.
func claudeExtra(raw json.RawMessage) *ExtraUsage {
	var c *struct {
		Enabled  bool            `json:"is_enabled"`
		Used     *float64        `json:"used_credits"`
		Limit    *float64        `json:"monthly_limit"`
		Currency string          `json:"currency"`
		Reset    json.RawMessage `json:"resets_at"`
	}
	if json.Unmarshal(raw, &c) != nil || c == nil {
		return nil
	}
	x := &ExtraUsage{Enabled: c.Enabled, Currency: strings.ToUpper(strings.TrimSpace(c.Currency)), Reset: claudeDate(c.Reset)}
	if x.Currency == "" {
		x.Currency = "USD"
	}
	if c.Used != nil && *c.Used >= 0 {
		x.Used = new(*c.Used / 100)
	}
	if c.Limit != nil && *c.Limit > 0 {
		x.Limit = new(*c.Limit / 100)
		if x.Used != nil {
			x.Remaining = new(max(0, *c.Limit-*c.Used) / 100)
		}
	}
	return x
}

// Claude can omit the breakdown timestamp even when it returns a model list.
// An offline reply can carry exactly that list. Never date it by the RPC time.
// Only the usage cache and matching non-secret identity fields are decoded.
// All quotas still come from get_usage.
func (r *Reading) matchClaudeTime(active identity, now time.Time) {
	if r.Observed != 0 || (r.Plan != "pro" && r.Plan != "max") || (r.Session == nil && r.Weekly == nil && len(r.Models) == 0) {
		return
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	if !filepath.IsAbs(dir) {
		return
	}
	path := filepath.Join(dir, ".claude.json")
	var cfg struct {
		OAuthAccount           struct{ AccountUUID, OrganizationUUID, EmailAddress string }
		CachedUsageUtilization struct {
			FetchedAtMs int64
			AccountUUID string
			Utilization json.RawMessage
		}
	}
	if !readJSONCache(path, maxRecord, &cfg) {
		return
	}
	who, c := cfg.OAuthAccount, cfg.CachedUsageUtilization
	if !uuidPattern.MatchString(who.AccountUUID) || c.AccountUUID != who.AccountUUID ||
		active.verify(identity{strings.ToLower(who.EmailAddress), who.OrganizationUUID}) != nil {
		return
	}
	at := validEpoch(float64(c.FetchedAtMs / 1000))
	if at == 0 || c.FetchedAtMs > now.UnixMilli() {
		return
	}
	sample, err := parseClaudeUsage(c.Utilization)
	if err == nil && reflect.DeepEqual(sample.Session, r.Session) && reflect.DeepEqual(sample.Weekly, r.Weekly) &&
		reflect.DeepEqual(sample.Models, r.Models) && reflect.DeepEqual(sample.ExtraUsage, r.ExtraUsage) {
		r.Observed = at
	}
}
