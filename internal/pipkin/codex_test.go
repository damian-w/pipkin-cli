package pipkin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCodexUsage(t *testing.T) {
	const observed = 1790685542
	in := `{"method":"account/updated"}
{"id":1,"result":{}}
{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":50,"windowDurationMins":300}},"rateLimitsByLimitId":{"codex":{"planType":"prolite","primary":{"usedPercent":37.55,"windowDurationMins":10080,"resetsAt":1791136117},"credits":{"hasCredits":true,"balance":"2403.0475820000"}},"extra":{"secondary":{"windowDurationMins":300,"usedPercent":0}}},"rateLimitResetCredits":{"availableCount":0}}}`
	var limits codexLimits
	if err := receive(bufio.NewScanner(strings.NewReader(in)), 2, &limits); err != nil {
		t.Fatal(err)
	}
	r := limits.reading(observed)
	if r.Observed != observed || r.Plan != "prolite" || r.Session != nil || !r.SessionNoCap || r.Weekly == nil || r.Weekly.Used != 376 || r.Weekly.Reset != 1791136117 || r.Weekly.Seconds != 604800 {
		t.Fatalf("weekly-only plan classified incorrectly: %+v", r)
	}
	if r.Credits == nil || r.Credits.Balance == nil || *r.Credits.Balance != 2403.047582 || r.Banked == nil || *r.Banked != 0 {
		t.Fatalf("credits and measured zero must be preserved: %+v", r)
	}
	if len(r.Models) != 1 || r.Models["extra_session"].Used != 0 {
		t.Fatal("wrong model or duplicated primary bucket")
	}
	in = `{"id":2,"error":{"message":"private"}}`
	if err := receive(bufio.NewScanner(strings.NewReader(in)), 2, &limits); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("expected sanitized RPC failure")
	}
}

func TestCodexDurationAndModelLimits(t *testing.T) {
	var l codexLimits
	err := json.Unmarshal([]byte(`{"rateLimitsByLimitId":{
        "codex":{"primary":{"windowDurationMins":10080,"usedPercent":80},"secondary":{"windowDurationMins":60,"usedPercent":0}},
        "codex_spark":{"primary":{"windowDurationMins":8640,"usedPercent":20,"resetsAt":1791136117}},
        "other":{"primary":{"usedPercent":10},"secondary":{"usedPercent":25}}
    }, "rateLimitResetCredits":{"availableCount":2,"credits":[]}}`), &l)
	if err != nil {
		t.Fatal(err)
	}
	r := l.reading(1790000000)
	if r.SessionNoCap || len(r.Models) != 3 || r.Session.Seconds != 3600 || r.Weekly.Seconds != 604800 ||
		r.Models["codex_spark_weekly"].Reset != 1791136117 || r.Models["codex_spark_weekly"].Seconds != 6*86400 ||
		r.Models["other_session"].Used != 100 || r.Models["other_weekly"].Used != 250 || r.Banked == nil || *r.Banked != 2 {
		t.Fatal(r)
	}
	for _, primary := range []string{
		`{"usedPercent":50,"windowDurationMins":999999999}`,
		`{"usedPercent":null,"windowDurationMins":300}`,
		`{"usedPercent":null,"windowDurationMins":10080}`,
		`{"usedPercent":50,"windowDurationMins":-1}`,
		`{"usedPercent":101,"windowDurationMins":10080}`,
	} {
		var b codexBucket
		if err := json.Unmarshal([]byte(`{"primary":`+primary+`,"secondary":{"usedPercent":30,"windowDurationMins":10080}}`), &b); err != nil {
			t.Fatal(err)
		}
		if s, w, noCap := b.windows(); s != nil || w == nil || noCap {
			t.Fatalf("malformed session became no cap: %+v", b)
		}
	}
}

func TestCodexCredits(t *testing.T) {
	for _, tc := range []struct {
		data           string
		has, unlimited bool
		balance        float64 // negative means unknown
	}{
		{`{"hasCredits":true,"balance":12.125}`, true, false, 12.125},
		{`{"hasCredits":true,"balance":null}`, true, false, -1},
		{`{"hasCredits":true,"balance":"NaN"}`, true, false, -1},
		{`{"hasCredits":false,"balance":null}`, false, false, 0},
		{`{"hasCredits":false,"unlimited":true}`, false, true, -1},
	} {
		var l codexLimits
		if err := json.Unmarshal([]byte(`{"rateLimits":{"credits":`+tc.data+`}}`), &l); err != nil {
			t.Fatal(err)
		}
		r := l.reading(1790000000).Credits
		if r == nil || r.HasCredits == nil || *r.HasCredits != tc.has || r.Unlimited != tc.unlimited || (r.Balance == nil) != (tc.balance < 0) || (r.Balance != nil && *r.Balance != tc.balance) {
			t.Fatal(tc.data, r)
		}
	}
	for _, raw := range []string{`null`, `"NaN"`, `"+Inf"`, `-1`, `"invalid"`} {
		if codexCreditBalance(json.RawMessage(raw)) != nil {
			t.Fatalf("invalid credit balance accepted: %s", raw)
		}
	}
	for _, raw := range []string{`0`, `"0"`} {
		if balance := codexCreditBalance(json.RawMessage(raw)); balance == nil || *balance != 0 {
			t.Fatal("measured zero credits must survive")
		}
	}
}

func TestCodexSessionContinuity(t *testing.T) {
	const start = `{"account":{"type":"chatgpt","email":"private@example.invalid"},"userId":"someone","workspaceRouting":{"chatgptAccountId":"workspace"}}`
	report := func(end, limits string) (*Reading, error) {
		return codexReport(func(n int, method string, params, dst any) error {
			if n == 3 {
				if method != "account/rateLimits/read" {
					t.Fatal(method)
				}
				return json.Unmarshal([]byte(limits), dst)
			}
			if method != "account/read" || params.(map[string]bool)["refreshToken"] {
				t.Fatal("unexpected account operation")
			}
			data := start
			if n == 4 {
				data = end
			}
			return json.Unmarshal([]byte(data), dst)
		}, "test-salt")
	}
	for _, tc := range []struct {
		end  string
		want error
	}{
		{start, nil}, {strings.Replace(start, "someone", "other", 1), errSwitched},
		{strings.Replace(start, `"workspace"`, `"different"`, 1), errSwitched},
		{`{"account":null}`, errSignedOut}, {`{"account":{"type":"apiKey"}}`, errSignedOut},
		{`{"account":{"type":"chatgpt"}}`, errIdentity}, {`{}`, errIdentity},
	} {
		v, err := report(tc.end, `{"rateLimits":{"primary":{"usedPercent":4,"windowDurationMins":300}}}`)
		if !errors.Is(err, tc.want) || err != nil && v != nil {
			t.Fatal("wrong account response", err)
		}
		if err == nil && (len(v.Account) != 17 || v.Account[0] != 'c' || v.Session.Used != 40) {
			t.Fatal("incorrect local account or usage", v)
		}
		b, _ := json.Marshal(v)
		if bytes.Contains(b, []byte("workspace")) || bytes.Contains(b, []byte("someone")) || bytes.Contains(b, []byte("private")) {
			t.Fatal("leaked identity")
		}
	}
	for _, raw := range []string{`{}`, `null`, `{"rateLimits":{"primary":{"usedPercent":null},"credits":{}}}`} {
		if v, err := report(start, raw); err == nil || v != nil {
			t.Fatal("missing usage must remain unavailable")
		}
	}
}
