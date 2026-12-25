package pipkin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderClassificationAndErrorProjection(t *testing.T) {
	for _, item := range []struct {
		err   error
		state string
	}{{nil, "available"}, {fmt.Errorf("expired: %w", errSignedOut), "signed_out"}, {errors.New("store unavailable"), "unavailable"}} {
		if got := providerState(item.err); got != item.state {
			t.Fatalf("state = %q, want %q", got, item.state)
		}
		status := Status{CodexError: providerMessage(item.err), ClaudeError: providerMessage(item.err)}
		for _, provider := range providers {
			if got := status.providerError(provider); got != providerMessage(item.err) {
				t.Fatalf("%s error = %q", provider, got)
			}
		}
		if status.providerError("unknown") != "" {
			t.Fatal("unknown provider reported an error")
		}
	}
}

func TestProviderFailureKeepsObservationButSignOutClearsQuota(t *testing.T) {
	h, lines := testHelper()
	h.results = make(chan providerResult, 2)
	h.pending = map[string]bool{}
	now := h.now()
	h.due["claude"], h.due["codex"] = now.Add(time.Hour), now.Add(time.Hour)
	h.readings["codex"] = &Reading{Account: "c123", Observed: testNow - 60, Weekly: &Window{Used: 200}}
	h.results <- providerResult{provider: "codex", err: errors.New("network unavailable")}
	h.pollProviders(context.Background(), now)
	if h.readings["codex"].Observed != testNow-60 || h.readings["codex"].Weekly.Used != 200 || h.apps["codex"] != "unavailable" {
		t.Fatal("transient failure must retain the last observed quota")
	}
	h.results <- providerResult{provider: "codex", err: errSignedOut}
	h.pollProviders(context.Background(), now)
	h.flush()
	reading := h.readings["codex"]
	if reading == nil || reading.Account != "codex" || reading.Observed != 0 || reading.Weekly != nil || h.apps["codex"] != "signed_out" {
		t.Fatal("sign-out must clear quota and retain the provider placeholder")
	}
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "state=signed_out") {
		t.Fatal("a signed-out provider must not resend its old quota to the display")
	}
	if !h.due["codex"].Equal(now.Add(15 * time.Minute)) {
		t.Fatal("provider errors must back off")
	}
}

func TestSignedOutErrorPreservesClassificationWithoutSentinelText(t *testing.T) {
	err := signedOutError("Sign-in expired. Open Claude to sign in again.")
	if err.Error() != "Sign-in expired. Open Claude to sign in again." || !errors.Is(fmt.Errorf("context: %w", err), errSignedOut) ||
		errors.Is(err, errIdentity) || providerState(err) != "signed_out" {
		t.Fatal("typed sign-out lost its message or classification")
	}
}

func TestUsageRunPreservesJSONAndSeparatesProgress(t *testing.T) {
	now := time.Unix(testNow, 0)
	reading := &Reading{Account: "invented-account", Source: "invented-source", Observed: testNow,
		Plan: "sample_plan", SessionNoCap: true, Weekly: &Window{Used: 250, Reset: testNow + 86400},
		Models: map[string]*Window{"sample": nil}, ReportsBanked: true, Banked: new(int64(0))}
	for _, c := range []struct{ json, terminal bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		var out, progress bytes.Buffer
		var mu sync.Mutex
		calls := map[string]int{}
		deps := usageDependencies{now: func() time.Time { return now }, progressTerminal: c.terminal,
			config: func() (Config, error) { return Config{Salt: "synthetic-salt"}, nil },
			collect: func(ctx context.Context, provider, salt string) providerResult {
				mu.Lock()
				calls[provider]++
				mu.Unlock()
				if salt != "synthetic-salt" || ctx.Err() != nil {
					return providerResult{provider: provider, err: errors.New("wrong injected collection inputs")}
				}
				if provider == "codex" {
					return providerResult{provider: provider, reading: reading}
				}
				return providerResult{provider: provider, reading: &Reading{Account: provider}, err: signedOutError("not signed in")}
			}}
		if err := runUsage(context.Background(), c.json, &out, &progress, deps); err != nil {
			t.Fatal(err)
		}
		if calls["codex"] != 1 || calls["claude"] != 1 || len(calls) != 2 {
			t.Fatalf("collection changed: %v", calls)
		}
		if c.json {
			expected := Status{SchemaVersion: 1, States: map[string]string{"codex": "available", "claude": "signed_out"}, Version: version,
				Readings: map[string]*Reading{"codex": reading, "claude": {Account: "claude"}}, Updated: testNow, ClaudeError: "not signed in"}
			want, err := json.MarshalIndent(expected, "", "  ")
			if err != nil || out.String() != string(want)+"\n" {
				t.Fatalf("JSON contract changed: %v\n%s", err, out.String())
			}
			if progress.Len() != 0 {
				t.Fatal("JSON mode printed progress")
			}
		} else {
			for _, value := range []string{"Codex (sample_plan)", "No session cap", "Banked resets", "Not signed in"} {
				if !strings.Contains(out.String(), value) {
					t.Fatalf("missing %q in %s", value, out.String())
				}
			}
			if strings.Contains(out.String(), "Checking") || (progress.Len() != 0) != c.terminal {
				t.Fatal("progress reached stdout or a redirected stream")
			}
		}
	}
}

func TestUsageRunFailuresDoNotChangeCollectionOrHideWriterErrors(t *testing.T) {
	want := errors.New("fixture configuration failure")
	var collections atomic.Int32
	deps := usageDependencies{now: time.Now, config: func() (Config, error) { return Config{}, want },
		collect: func(_ context.Context, provider, _ string) providerResult {
			collections.Add(1)
			return providerResult{provider: provider, reading: &Reading{Account: provider}}
		}}
	if err := runUsage(context.Background(), false, io.Discard, io.Discard, deps); !errors.Is(err, want) || collections.Load() != 0 {
		t.Fatal("configuration failure started collection or lost its error")
	}
	deps.config = func() (Config, error) { return Config{}, nil }
	deps.progressTerminal = true
	if err := runUsage(context.Background(), false, io.Discard, &outputTestWriter{err: io.ErrClosedPipe}, deps); !errors.Is(err, io.ErrClosedPipe) || collections.Load() != 0 {
		t.Fatal("progress failure was hidden or started collection")
	}
	for _, jsonOutput := range []bool{true, false} {
		if err := runUsage(context.Background(), jsonOutput, &outputTestWriter{err: io.ErrClosedPipe}, io.Discard, deps); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("output failure was hidden: %v", err)
		}
	}
	ctx := cancelledContext()
	before := collections.Load()
	if err := runUsage(ctx, true, io.Discard, io.Discard, deps); !errors.Is(err, context.Canceled) || collections.Load() != before {
		t.Fatal("cancelled command started collection")
	}
}
