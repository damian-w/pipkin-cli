package pipkin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The server may interleave notifications. Never echo error bodies or raw IDs.
func receive(lines *bufio.Scanner, id int, dst any) error {
	for lines.Scan() {
		var msg struct {
			ID     json.RawMessage
			Result json.RawMessage
		}
		if json.Unmarshal(lines.Bytes(), &msg) != nil {
			break
		}
		if string(msg.ID) != strconv.Itoa(id) {
			continue
		}
		if len(msg.Result) > 0 && string(msg.Result) != "null" && (dst == nil || json.Unmarshal(msg.Result, dst) == nil) {
			return nil
		}
		break
	}
	return errors.New("Codex RPC failed or timed out")
}

func fetchCodexUsage(ctx context.Context, salt string) (*Reading, error) {
	send, lines, closeClient, err := startClient(ctx, "codex", "app-server", "--listen", "stdio://")
	if err != nil {
		return nil, err
	}
	defer closeClient()
	call := func(id int, method string, params, dst any) error {
		if send.Encode(map[string]any{"id": id, "method": method, "params": params}) != nil || receive(lines, id, dst) != nil {
			return fmt.Errorf("%s failed or timed out (check codex login status and CLI version)", method)
		}
		return nil
	}
	init := map[string]any{"clientInfo": map[string]string{"name": "pipkin", "title": "Pipkin", "version": version}}
	if err = call(1, "initialize", init, nil); err != nil {
		return nil, err
	}
	if err = send.Encode(map[string]string{"method": "initialized"}); err != nil {
		return nil, err
	}
	return codexReport(call, salt)
}

func codexReport(call codexCall, salt string) (*Reading, error) {
	before, err := codexLogin(call, 2)
	if err != nil {
		return nil, err
	}
	var result codexLimits
	if err = call(3, "account/rateLimits/read", nil, &result); err != nil {
		return nil, err
	}
	after, err := codexLogin(call, 4)
	if err != nil {
		return nil, err
	}
	if err := before.verify(after); err != nil {
		return nil, err
	}
	r := result.reading(time.Now().Unix())
	if r.Session == nil && r.Weekly == nil && r.Credits == nil && len(r.Models) == 0 && r.Banked == nil {
		return nil, errors.New("Codex did not report usage limits or credits")
	}
	r.Account = before.digest("c", salt)
	return r, nil
}

type codexWindow struct {
	Used    *float64 `json:"usedPercent"`
	Minutes int64    `json:"windowDurationMins"`
	Reset   int64    `json:"resetsAt"`
}

type codexBucket struct {
	Primary, Secondary *codexWindow
	PlanType           string
	Credits            *struct {
		Balance    json.RawMessage
		Unlimited  bool
		HasCredits *bool
	}
}

type codexLimits struct {
	RateLimits            codexBucket
	RateLimitsByLimitID   map[string]codexBucket
	RateLimitResetCredits *struct{ AvailableCount *int64 }
}

func (l codexLimits) reading(observed int64) *Reading {
	// Prefer the keyed bucket. The legacy rateLimits often duplicates it.
	main, ok := l.RateLimitsByLimitID["codex"]
	if !ok {
		main = l.RateLimits
	}
	r := &Reading{Source: "codex-app-server", Observed: observed, Plan: main.PlanType, ReportsBanked: true}
	r.Session, r.Weekly, r.SessionNoCap = main.windows()
	if c := main.Credits; c != nil {
		balance := codexCreditBalance(c.Balance)
		if balance != nil || c.HasCredits != nil || c.Unlimited {
			r.Credits = &Credits{HasCredits: c.HasCredits, Unlimited: c.Unlimited, Balance: balance}
			if balance == nil && !c.Unlimited && c.HasCredits != nil && !*c.HasCredits {
				r.Credits.Balance = new(float64)
			}
		}
	}
	if g := l.RateLimitResetCredits; g != nil && g.AvailableCount != nil && *g.AvailableCount >= 0 {
		// The list of individual credits may be incomplete.
		r.Banked = g.AvailableCount
	}
	for name, b := range l.RateLimitsByLimitID {
		if name == "codex" || !validModelName(name) {
			continue
		}
		session, weekly, _ := b.windows()
		if r.Models == nil && (session != nil || weekly != nil) {
			r.Models = make(map[string]*Window)
		}
		if session != nil {
			r.Models[name+"_session"] = session
		}
		if weekly != nil {
			r.Models[name+"_weekly"] = weekly
		}
	}
	return r
}

func (b codexBucket) windows() (session, weekly *Window, noCap bool) {
	onlyWeekly := true
	for i, w := range []*codexWindow{b.Primary, b.Secondary} {
		if w == nil {
			continue
		}
		if w.Used == nil || *w.Used < 0 || *w.Used > 100 || w.Minutes < 0 || w.Minutes > 366*24*60 {
			onlyWeekly = false
			continue
		}
		// Missing durations fall back to position but cannot confirm a weekly-only plan.
		isWeekly := w.Minutes >= 6*24*60
		onlyWeekly = onlyWeekly && isWeekly
		window := &Window{Used: usedTenths(*w.Used), Reset: validEpoch(float64(w.Reset)), Seconds: w.Minutes * 60}
		if isWeekly || w.Minutes == 0 && i == 1 {
			if weekly == nil {
				weekly = window
			}
		} else if session == nil {
			session = window
		}
	}
	return session, weekly, onlyWeekly && weekly != nil
}

func validModelName(name string) bool {
	return len(name) > 0 && len(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func codexCreditBalance(raw json.RawMessage) *float64 {
	text := strings.TrimSpace(string(raw))
	if len(text) > 0 && text[0] == '"' {
		if json.Unmarshal(raw, &text) != nil {
			return nil
		}
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}
