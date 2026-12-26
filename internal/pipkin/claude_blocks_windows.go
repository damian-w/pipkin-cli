package pipkin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

func desktopCacheBody(root, key string) ([]byte, time.Time, bool) {
	body, at := simpleCacheBody(root, key)
	if local := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(local) {
		dir := filepath.Join(local, "Claude-Data", "claude_pzs8sxrjxfjjc", "Cache", "Cache_Data")
		if data, date := blockCacheBody(dir, key); date.After(at) {
			return data, date, false
		}
		data, date, locked := sqlCacheBody(dir, key)
		if date.After(at) {
			return data, date, false
		}
		return body, at, locked
	}
	return body, at, false
}

// Chromium blockfile v3 (net/disk_cache/blockfile/disk_format.h). Look up
// just the signed-in organization's usage key. Never enumerate the cache.
func blockCacheBody(dir, key string) ([]byte, time.Time) {
	var zero time.Time
	cache := blockCache{dir: dir, files: make(map[string]*os.File)}
	defer func() {
		for _, f := range cache.files {
			f.Close()
		}
	}()
	le := binary.LittleEndian
	header := cache.read("index", 0, 60)
	if header == nil || le.Uint32(header) != 0xc103cac3 || le.Uint32(header[4:]) != 0x30000 || le.Uint32(header[56:]) != 0 {
		return nil, zero
	}
	count := le.Uint32(header[28:])
	if count == 0 {
		count = 65536
	}
	if count > 1<<24 || count&(count-1) != 0 || len(key) != 109 {
		return nil, zero
	}
	hash := chromiumHash([]byte(key))
	offset := 368 + 4*int64(hash&(count-1))
	slot := cache.read("index", offset, 4)
	if slot == nil {
		return nil, zero
	}
	addr := le.Uint32(slot)
	for range 8 { // Bound malformed or cyclic collision chains.
		if addr>>28 != 0xa {
			break
		}
		entry := cache.block(addr, 256)
		if entry == nil || le.Uint32(entry[92:]) != chromiumHash(entry[:92]) {
			break
		}
		u := func(off int) uint32 { return le.Uint32(entry[off:]) }
		if u(0) != hash || u(32) != uint32(len(key)) || u(36) != 0 ||
			string(entry[96:96+len(key)]) != key || entry[96+len(key)] != 0 {
			addr = u(4)
			continue
		}
		if u(20) != 0 || u(8)>>28 != 9 || u(56)>>28 < 0xa || u(60)>>28 < 0xa {
			break
		}
		rank := cache.block(u(8), 36)
		if rank == nil || le.Uint32(rank[24:]) != addr || le.Uint32(rank[28:]) != 0 ||
			le.Uint32(rank[32:]) != chromiumHash(rank[:32]) {
			break
		}
		headers, body := cache.block(u(56), u(40)), cache.block(u(60), u(44))
		// Reject a concurrent replacement or eviction during the read.
		if headers == nil || body == nil || !bytes.Equal(entry, cache.block(addr, 256)) ||
			!bytes.Equal(rank, cache.block(u(8), 36)) || !bytes.Equal(slot, cache.read("index", offset, 4)) {
			break
		}
		return decodeCachedResponse(headers, body)
	}
	return nil, zero
}

type blockCache struct {
	dir   string
	files map[string]*os.File
}

// Only internal blocks are needed. Never follow separate file addresses.
func (c blockCache) block(addr, n uint32) []byte {
	kind := addr >> 28
	if kind < 9 || kind > 12 || addr&0x0c000000 != 0 || n == 0 {
		return nil
	}
	size := [...]uint32{36, 256, 1024, 4096}[kind-9]
	blocks := (addr>>24)&3 + 1
	if n > size*blocks {
		return nil
	}
	id := uint16(addr>>16) & 255
	name := fmt.Sprintf("data_%d", id)
	h := c.read(name, 0, 16)
	le := binary.LittleEndian
	if h == nil || le.Uint32(h) != 0xc104cac3 || le.Uint32(h[4:]) != 0x20000 ||
		le.Uint16(h[8:]) != id || le.Uint32(h[12:]) != size {
		return nil
	}
	return c.read(name, 8192+int64(size*(addr&0xffff)), n)
}

// Chromium keeps the files open with delete sharing. Request only read access.
func (c blockCache) read(name string, off int64, n uint32) []byte {
	f := c.files[name]
	if f == nil {
		path, err := windows.UTF16PtrFromString(filepath.Join(c.dir, name))
		if err != nil {
			return nil
		}
		h, err := windows.CreateFile(path, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return nil
		}
		f = os.NewFile(uintptr(h), name)
		c.files[name] = f
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, off); err != nil {
		return nil
	}
	return buf
}

// Chromium PersistentHash (SuperFastHash) for the 109-byte ASCII key and
// the two aligned entry headers. Only the key has a trailing byte.
func chromiumHash(data []byte) uint32 {
	le := binary.LittleEndian
	h := uint32(len(data))
	for len(data) >= 4 {
		h += uint32(le.Uint16(data))
		h ^= h<<16 ^ uint32(le.Uint16(data[2:]))<<11
		h += h >> 11
		data = data[4:]
	}
	if len(data) == 1 {
		h += uint32(data[0])
		h ^= h << 10
		h += h >> 1
	}
	h ^= h << 3
	h += h >> 5
	h ^= h << 4
	h += h >> 17
	h ^= h << 25
	return h + h>>6
}
