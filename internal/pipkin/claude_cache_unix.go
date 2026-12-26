//go:build darwin || linux

package pipkin

import "time"

func desktopCacheBody(root, key string) ([]byte, time.Time, bool) {
	body, at := simpleCacheBody(root, key)
	return body, at, false
}

func syncResetCache(*Reading, bool, time.Time) {}
