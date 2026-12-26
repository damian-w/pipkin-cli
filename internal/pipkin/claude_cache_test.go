package pipkin

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

const testOrg = "00000000-0000-4000-8000-000000000001"
const testKey = "1/0/https://claude.ai/api/organizations/" + testOrg + "/usage?cedar_ember=1&skip_spend=1"

// Synthetic Chromium v5 entry, including a date, both CRCs and the key digest.
func cacheFixture(t *testing.T, body string) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	le := binary.LittleEndian
	data := make([]byte, 24)
	le.PutUint64(data, 0xfcfb6d1ba7725c30)
	le.PutUint32(data[8:], 5)
	le.PutUint32(data[12:], uint32(len(testKey)))
	data = append(data, testKey...)
	stream := func(payload []byte, headers bool) {
		data = append(data, payload...)
		tail := make([]byte, 24)
		le.PutUint64(tail, 0xf4fa6f45970d41d8)
		tail[8] = 1
		if headers {
			sum := sha256.Sum256([]byte(testKey))
			data = append(data, sum[:]...)
			tail[8] = 3
			le.PutUint32(tail[16:], uint32(len(payload)))
		}
		le.PutUint32(tail[12:], crc32.ChecksumIEEE(payload))
		data = append(data, tail...)
	}
	stream(enc.EncodeAll([]byte(body), nil), false)
	stream([]byte("\x00date:Thu, 01 Jan 2026 00:10:00 GMT\x00"), true)
	return data
}

func TestDesktopCache(t *testing.T) {
	data := cacheFixture(t, `{"cedar_ember":{"eligible":true,"grants":[
        {"resets_left":1,"gives_back_weekly":false,"clears":["five_hour","seven_day"],"ends_at":"2026-01-01T00:20:00Z"},
        {"resets_left":1,"gives_back_weekly":true,"ends_at":"2026-01-01T01:00:00Z"},
        {"resets_left":1,"gives_back_weekly":true,"ends_at":"2026-01-01T01:00:00Z"}]}}`)
	tmp := t.TempDir()
	for _, k := range []string{"HOME", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "PIPKIN_HOME"} {
		t.Setenv(k, tmp)
	}
	root, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(root, tmp) {
		t.Fatal("missing isolated config directory")
	}
	dir := filepath.Join(root, "Claude", "Cache", "Cache_Data")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "579cd5f6397d6a1e_0"), data, 0600); err != nil {
		t.Fatal(err)
	}
	read := func(plan, org string, now int64) Reading {
		r := Reading{Plan: plan}
		desktopGrants(&r, org, time.Unix(1767225600+now, 0))
		return r
	}
	for _, r := range []Reading{read("team", testOrg, 700), read("pro", testOrg, 599), read("max", testOrg[:35]+"2", 700), read("max", "", 700)} {
		if r.Banked != nil {
			t.Fatal("unexpected cache match", r)
		}
	}
	r := read("max", testOrg, 1000)
	if r.Banked == nil || *r.Banked != 3 || r.BankedObserved != 1767226200 || r.Observed != 0 || len(r.ResetGrants) != 3 || r.ResetGrants[0].Type != "full" || r.ResetGrants[1].Type != "fable" || r.ResetGrants[1] != r.ResetGrants[2] {
		t.Fatal(r)
	}
	r = read("pro", testOrg, 1200)
	if r.Banked == nil || *r.Banked != 2 {
		t.Fatal("expired grant counted", r)
	}
	for i := 0; i < len(data); i++ {
		if _, at := cacheBody(data[:i], testKey); !at.IsZero() {
			t.Fatal("accepted truncation", i)
		}
	}
	for _, i := range []int{0, 24, 24 + len(testKey), len(data) - 60, len(data) - 30, len(data) - 24, len(data) - 5} {
		bad := bytes.Clone(data)
		bad[i] ^= 0xff
		if _, at := cacheBody(bad, testKey); !at.IsZero() {
			t.Fatal("accepted corruption", i)
		}
	}
	if _, at := cacheBody(cacheFixture(t, strings.Repeat("a", (256<<10)+1)), testKey); !at.IsZero() {
		t.Fatal("decoded oversized body")
	}
}
