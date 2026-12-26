package pipkin

import (
	"testing"
	"time"
)

func TestSyncResetCache(t *testing.T) {
	const at int64 = 1800000000
	run := func(r *Reading, locked bool, seconds int64) {
		syncResetCache(r, locked, time.Unix(at+seconds, 0))
	}
	empty := func() *Reading {
		return &Reading{Account: "a0123456789abcdef", Source: "claude-code", Plan: "max", ReportsBanked: true, Observed: at - 10}
	}
	known := func() *Reading {
		r := empty()
		r.Banked, r.BankedObserved = new(int64(3)), at
		r.ResetGrants = []ResetGrant{
			{Type: "full", Remaining: 1, ExpiresAt: at + 60},
			{Type: "fable", Remaining: 2, ExpiresAt: at + 120},
		}
		return r
	}
	unknown := func(t *testing.T, r *Reading) {
		t.Helper()
		if r.Banked != nil || r.BankedObserved != 0 || len(r.ResetGrants) != 0 {
			t.Fatalf("unexpected reset data: %+v", r)
		}
	}
	t.Run("expiry", func(t *testing.T) {
		t.Setenv("PIPKIN_HOME", t.TempDir())
		run(known(), false, 0)
		for _, tc := range []struct{ when, count, grants int64 }{{1, 3, 2}, {60, 2, 1}, {120, 0, 0}} {
			r := empty()
			run(r, true, tc.when)
			if r.Banked == nil || *r.Banked != tc.count || int64(len(r.ResetGrants)) != tc.grants ||
				r.BankedObserved != at || r.Observed != at-10 || tc.grants == 1 && r.ResetGrants[0].Type != "fable" {
				t.Fatalf("after %ds: %+v", tc.when, r)
			}
		}
	})
	t.Run("newer zero wins", func(t *testing.T) {
		t.Setenv("PIPKIN_HOME", t.TempDir())
		run(known(), false, 0)
		zero := empty()
		zero.Banked, zero.BankedObserved = new(int64), at+1
		run(zero, false, 1)
		run(known(), false, 2)
		r := empty()
		run(r, true, 3)
		if r.Banked == nil || *r.Banked != 0 || len(r.ResetGrants) != 0 || r.BankedObserved != at+1 {
			t.Fatalf("lost known zero: %+v", r)
		}
	})
	for _, why := range []string{"signed out", "account", "plan", "no expiry", "future", "undated", "unlocked", "inconsistent", "bad grant"} {
		t.Run(why, func(t *testing.T) {
			t.Setenv("PIPKIN_HOME", t.TempDir())
			saved, r := known(), empty()
			switch why {
			case "inconsistent":
				saved.Banked = new(int64(4))
			case "bad grant":
				saved.ResetGrants[0].Type = "other"
			case "no expiry":
				saved.ResetGrants[0].ExpiresAt = 0
			case "future":
				saved.BankedObserved = at + 10
			case "undated":
				saved.BankedObserved = 0
			case "account":
				r.Account = "affffffffffffffff"
			case "plan":
				r.Plan = "pro"
			}
			run(saved, false, 0)
			if why == "signed out" {
				run(nil, false, 1)
			}
			run(r, why != "unlocked", 2)
			unknown(t, r)
			if why == "plan" || why == "account" {
				r = empty()
				run(r, true, 3)
				unknown(t, r)
			}
		})
	}
}
