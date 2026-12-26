package pipkin

import (
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// Save only dated reset grants, never the HTTP response or the organization ID.
// When Desktop holds the SQL file lock, retain the original observation date.
func syncResetCache(r *Reading, locked bool, now time.Time) {
	dir := filepath.Join(appDir(), "cache")
	if r != nil && r.Banked != nil && r.Account != "" {
		_ = os.MkdirAll(dir, 0700)
	}
	if privateDir(dir) != nil {
		return
	}
	path := filepath.Join(dir, "claude-resets.json")
	lock, err := acquireFileLock(path + ".lock")
	if err != nil {
		return
	}
	defer lock.Close()
	var old Reading
	ok := readJSONCache(path, 64<<10, &old)
	if r == nil || r.Account == "" || r.Plan != "pro" && r.Plan != "max" {
		if ok {
			_ = os.Remove(path)
		}
		return
	}
	match := ok && old.Account == r.Account && old.Plan == r.Plan && old.Banked != nil &&
		validEpoch(float64(old.BankedObserved)) != 0 && old.BankedObserved <= now.Unix()
	if match && old.BankedObserved > r.BankedObserved && (locked || r.Banked != nil) {
		restoreGrants(r, &old, now.Unix())
		return
	}
	if r.Banked == nil || r.BankedObserved > now.Unix() || validEpoch(float64(r.BankedObserved)) == 0 {
		if ok {
			_ = os.Remove(path)
		}
		return
	}
	current := Reading{Account: r.Account, Plan: r.Plan, Banked: r.Banked, BankedObserved: r.BankedObserved, ResetGrants: r.ResetGrants}
	if !reflect.DeepEqual(old, current) {
		_ = writeJSON(path, current)
	}
}

// A reset can expire while the app holds the lock. Only restore an inventory
// whose total can be reconstructed from grants with explicit expiry dates.
func restoreGrants(r, old *Reading, now int64) {
	var original, remaining int64
	var active []ResetGrant
	for _, g := range old.ResetGrants {
		if g.Remaining <= 0 || g.Remaining > maxBanked || validEpoch(float64(g.ExpiresAt)) == 0 || g.ExpiresAt <= old.BankedObserved ||
			(g.Type != "fable" && g.Type != "full" && g.Type != "unknown") {
			return
		}
		original = min(maxBanked, original+g.Remaining)
		if g.ExpiresAt > now {
			remaining = min(maxBanked, remaining+g.Remaining)
			active = append(active, g)
		}
	}
	if original == *old.Banked {
		r.Banked, r.BankedObserved, r.ResetGrants = &remaining, old.BankedObserved, active
	}
}
