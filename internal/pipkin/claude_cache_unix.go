//go:build darwin || linux

package pipkin

import "time"

func desktopCacheBody(root, key string) ([]byte, time.Time) {
	return simpleCacheBody(root, key)
}
