package pipkin

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/klauspost/compress/zstd"
)

func desktopGrants(r *Reading, org string, now time.Time) {
	// A shared organization may have multiple seats with different limits.
	if r.Plan != "pro" && r.Plan != "max" {
		syncResetCache(nil, false, now)
		return
	}
	root, err := os.UserConfigDir()
	if err != nil || !uuidPattern.MatchString(org) {
		return
	}
	// Standard desktop layouts only. Cache can be a link to Cache.noindex.
	key := "1/0/https://claude.ai/api/organizations/" + org + "/usage?cedar_ember=1&skip_spend=1"
	body, at, locked := desktopCacheBody(root, key)
	if validEpoch(float64(at.Unix())) != 0 && !at.After(now) {
		r.readGrants(body, at, now)
	}
	syncResetCache(r, locked, now)
}

func simpleCacheBody(root, key string) ([]byte, time.Time) {
	// Chromium's filename algorithm. Always verify the full key before decoding.
	sum := sha1.Sum([]byte(key))
	path := filepath.Join(root, "Claude", "Cache", "Cache_Data", fmt.Sprintf("%016x_0", binary.LittleEndian.Uint64(sum[:8])))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<10 {
		return nil, time.Time{}
	}
	data, err := readFileBounded(path, info.Size())
	if err != nil || int64(len(data)) != info.Size() {
		return nil, time.Time{}
	}
	return cacheBody(data, key)
}

// Chromium Simple Cache revision 5, stream 1 body followed by stream 0 headers.
// Treat partial writes, unexpected formats and missing response dates as unknown.
func cacheBody(data []byte, key string) ([]byte, time.Time) {
	const header = 24
	const footer = 24
	const endMagic = 0xf4fa6f45970d41d8
	le := binary.LittleEndian
	var zero time.Time
	start := header + len(key)
	if len(data) < start+2*footer || le.Uint64(data) != 0xfcfb6d1ba7725c30 || le.Uint32(data[8:]) != 5 ||
		int(le.Uint32(data[12:])) != len(key) || string(data[header:start]) != key {
		return nil, zero
	}
	end := len(data) - footer
	trailer := data[end:]
	if le.Uint64(trailer) != endMagic {
		return nil, zero
	}
	if le.Uint32(trailer[8:])&2 != 0 {
		sum := sha256.Sum256([]byte(key))
		end -= len(sum)
		if end < start+footer || !bytes.Equal(data[end:end+len(sum)], sum[:]) {
			return nil, zero
		}
	}
	n := le.Uint32(trailer[16:])
	if n > uint32(end-start-footer) {
		return nil, zero
	}
	sep := end - int(n)
	headers := data[sep:end]
	compressed := data[start : sep-footer]
	bodyEnd := data[sep-footer : sep]
	good := func(payload, tail []byte) bool {
		return le.Uint64(tail) == endMagic && (le.Uint32(tail[8:])&1 == 0 || le.Uint32(tail[12:]) == crc32.ChecksumIEEE(payload))
	}
	if !good(headers, trailer) || !good(compressed, bodyEnd) {
		return nil, zero
	}
	return decodeCachedResponse(headers, compressed)
}

func decodeCachedResponse(headers, compressed []byte) ([]byte, time.Time) {
	var zero time.Time
	_, v, found := bytes.Cut(headers, []byte("\x00date:"))
	if !found {
		return nil, zero
	}
	date, _, ok := bytes.Cut(v, []byte{0})
	if !ok || len(date) > 64 {
		return nil, zero
	}
	at, err := time.Parse(time.RFC1123, string(bytes.TrimSpace(date)))
	if err != nil {
		return nil, zero
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(8<<20), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, zero
	}
	defer dec.Close()
	body, err := dec.DecodeAll(compressed, make([]byte, 0, 256<<10))
	if err != nil {
		return nil, zero
	}
	return body, at
}

func (r *Reading) readGrants(body []byte, at, now time.Time) {
	var response struct {
		Inventory struct {
			Eligible *bool
			Grants   []struct {
				Left   *int64    `json:"resets_left"`
				Starts time.Time `json:"starts_at"`
				Ends   string    `json:"ends_at"`
				Paused bool
				// Unknown type metadata must not invalidate the balance.
				GivesBackWeekly json.RawMessage `json:"gives_back_weekly"`
				Clears          json.RawMessage
			}
		} `json:"cedar_ember"`
	}
	if json.Unmarshal(body, &response) != nil || response.Inventory.Eligible == nil {
		return
	}
	r.ReportsBanked = true
	if !*response.Inventory.Eligible {
		response.Inventory.Grants = nil
	} else if response.Inventory.Grants == nil {
		return
	}
	var grants []ResetGrant
	var count int64
	for _, g := range response.Inventory.Grants {
		if g.Left == nil || *g.Left < 0 {
			return
		}
		var expiry int64
		if g.Ends != "" {
			end, err := time.Parse(time.RFC3339Nano, g.Ends)
			expiry = validEpoch(float64(end.Unix()))
			if err != nil || expiry == 0 || !end.After(g.Starts) {
				return
			}
		}
		if *g.Left == 0 || g.Paused || g.Starts.After(now) || expiry != 0 && expiry <= now.Unix() {
			continue
		}
		left := min(*g.Left, maxBanked)
		count = min(maxBanked, count+left)
		grants = append(grants, ResetGrant{Type: claudeResetType(g.GivesBackWeekly, g.Clears), Remaining: left, ExpiresAt: expiry})
	}
	r.Banked, r.BankedObserved, r.ResetGrants = &count, at.Unix(), grants
}

func claudeResetType(givesBackWeekly, clears json.RawMessage) string {
	var givesBack *bool
	if json.Unmarshal(givesBackWeekly, &givesBack) != nil || givesBack == nil {
		return "unknown"
	}
	if *givesBack {
		return "fable"
	}
	var limits []string
	if json.Unmarshal(clears, &limits) == nil && slices.Contains(limits, "five_hour") && slices.Contains(limits, "seven_day") {
		return "full"
	}
	return "unknown"
}
