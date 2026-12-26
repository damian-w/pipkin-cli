package pipkin

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestChromiumHash(t *testing.T) {
	for _, tc := range []struct {
		data []byte
		want uint32
	}{{[]byte(testKey), 0x596dbe8b}, {make([]byte, 92), 0x72db0f22}, {make([]byte, 32), 0xd27a4faf}} {
		if got := chromiumHash(tc.data); got != tc.want {
			t.Errorf("%d bytes: got %08x, want %08x", len(tc.data), got, tc.want)
		}
	}
}

func TestClaudeBlockCache(t *testing.T) {
	const body = `{"cedar_ember":{"eligible":true,"grants":[{"resets_left":2}]}}`
	headers := []byte("\x00date:Thu, 01 Jan 2026 00:10:00 GMT\x00")
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	stream := enc.EncodeAll([]byte(body), nil)
	put := binary.LittleEndian.PutUint32
	const buckets = 1 << 17
	const hash = 0x596dbe8b
	for _, name := range []string{"valid", "collision", "cycle", "missing", "wrong key", "dirty", "wrong rank", "bad stream", "oversized", "truncated", "corrupt"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(file string, b []byte) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			index := make([]byte, 368+4*buckets)
			put(index, 0xc103cac3)
			put(index[4:], 0x30000)
			put(index[28:], buckets)
			if name != "missing" {
				put(index[368+4*(hash&(buckets-1)):], 0xa0010001)
			}
			write("index", index)

			// Each synthetic file has one record in block 1, leaving block 0 empty.
			block := func(n, size int) []byte {
				b := make([]byte, 8192+2*size)
				put(b, 0xc104cac3)
				put(b[4:], 0x20000)
				b[8] = byte(n)
				put(b[12:], uint32(size))
				put(b[16:], 1)
				put(b[20:], 2)
				b[80] = 2
				return b
			}
			rank, entry := block(0, 36), block(1, 256)
			r, e := rank[8192+36:], entry[8192+256:]
			put(r[24:], 0xa0010001)
			put(e, hash)
			put(e[8:], 0x90000001)
			put(e[32:], uint32(len(testKey)))
			put(e[40:], uint32(len(headers)))
			put(e[44:], uint32(len(stream)))
			put(e[56:], 0xb0020001)
			put(e[60:], 0xc0030001)
			copy(e[96:], testKey)
			h, data := block(2, 1024), block(3, 4096)
			copy(h[8192+1024:], headers)
			copy(data[8192+4096:], stream)
			switch name {
			case "collision", "cycle":
				put(index[368+4*(hash&(buckets-1)):], 0xa0010000)
				write("index", index)
				first := entry[8192 : 8192+256]
				put(first, hash^buckets)
				put(first[4:], 0xa0010001)
				if name == "cycle" {
					put(first[4:], 0xa0010000)
				}
				put(first[92:], chromiumHash(first[:92]))
			case "wrong key":
				e[96+len(testKey)-1] ^= 1
			case "dirty":
				r[28] = 1
			case "wrong rank":
				r[24] ^= 1
			case "bad stream":
				put(e[60:], 0xc003ffff)
			case "oversized":
				put(e[44:], 0xffffffff)
			case "truncated":
				data = data[:8192+4096+len(stream)-1]
			case "corrupt":
				data[8192+4096] ^= 1
			}
			put(r[32:], chromiumHash(r[:32]))
			put(e[92:], chromiumHash(e[:92]))
			write("data_0", rank)
			write("data_1", entry)
			write("data_2", h)
			write("data_3", data)
			got, at := blockCacheBody(dir, testKey)
			if name == "valid" || name == "collision" {
				if string(got) != body || at.Unix() != 1767226200 {
					t.Fatalf("unexpected response %q at %v", got, at)
				}
			} else if len(got) != 0 || !at.IsZero() {
				t.Fatal("invalid cache produced a response")
			}
		})
	}
}
