//go:build !darwin

package pipkin

import "time"

// Elsewhere the helper's power monitor and event expiry limit stale results.
func lastWake() time.Time { return time.Time{} }
