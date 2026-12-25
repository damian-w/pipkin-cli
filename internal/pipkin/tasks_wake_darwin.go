package pipkin

import (
	"time"

	"golang.org/x/sys/unix"
)

// Discard pre-sleep events even when the helper wasn't running during sleep.
func lastWake() time.Time {
	for _, key := range []string{"kern.waketime", "kern.boottime"} {
		if tv, err := unix.SysctlTimeval(key); err == nil && tv.Sec > 0 {
			return time.Unix(tv.Unix())
		}
	}
	return time.Time{}
}
