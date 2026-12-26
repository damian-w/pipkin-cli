package pipkin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/windows"
)

// Use the system library only. Losing this optional API must not break usage.
type sqlAPI struct {
	open     func(string, *uintptr, int32, uintptr) int32
	close    func(uintptr) int32
	limit    func(uintptr, int32, int32) int32
	prepare  func(uintptr, string, int32, *uintptr, uintptr) int32
	finalize func(uintptr) int32
	bindInt  func(uintptr, int32, int32) int32
	bindText func(uintptr, int32, string, int32, uintptr) int32
	step     func(uintptr) int32
	number   func(uintptr, int32) int64
	blob     func(uintptr, int32) *byte
	size     func(uintptr, int32) int32
}

var winSQL = sync.OnceValue(func() *sqlAPI {
	dll := windows.NewLazySystemDLL("winsqlite3.dll")
	s := new(sqlAPI)
	for name, dest := range map[string]any{
		"open_v2": &s.open, "close": &s.close, "limit": &s.limit, "prepare_v2": &s.prepare,
		"finalize": &s.finalize, "bind_int": &s.bindInt, "bind_text": &s.bindText,
		"step": &s.step, "column_int64": &s.number, "column_blob": &s.blob, "column_bytes": &s.size,
	} {
		p := dll.NewProc("sqlite3_" + name)
		if p.Find() != nil {
			return nil
		}
		purego.RegisterFunc(dest, p.Addr())
	}
	return s
})

// Chromium net/disk_cache/sql. The app takes an exclusive lock on Windows.
// Recognize only the three-shard layout tested here, and distinguish a live
// lock from missing, damaged, uncheckpointed or incompatible cache data.
func sqlCacheBody(dir, key string) ([]byte, time.Time, bool) {
	var zero time.Time
	index := filepath.Join(dir, "index")
	if f, err := os.Lstat(index); err != nil || !f.Mode().IsRegular() || f.Size() != 12 {
		return nil, zero, false
	}
	if data, err := readFileBounded(index, 12); err != nil || string(data) != "SQLCacheWal3" {
		return nil, zero, false
	}
	hash := chromiumHash([]byte(key))
	shard := uint64(int64(int32(hash))) % 3
	file := filepath.Join(dir, fmt.Sprintf("sqldb%d", shard))
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return nil, zero, false
	}
	path, err := windows.UTF16PtrFromString(file)
	s := winSQL()
	if err != nil || s == nil || len(filepath.VolumeName(file)) != 2 {
		return nil, zero, false
	}
	// Keep the file immutable for the duration of the query. Deny writers and
	// replacements before checking journals. Never open a live database.
	guard, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, zero, err == windows.ERROR_SHARING_VIOLATION
	}
	defer windows.CloseHandle(guard)
	for _, suffix := range []string{"-wal", "-journal"} {
		if f, e := os.Lstat(file + suffix); !os.IsNotExist(e) && (e != nil || !f.Mode().IsRegular() || f.Size() != 0) {
			return nil, zero, false
		}
	}
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(file), RawQuery: "mode=ro&immutable=1"}
	var db uintptr
	rc := s.open(uri.String(), &db, 1|64, 0) // SQLITE_OPEN_READONLY | SQLITE_OPEN_URI
	if db != 0 {
		defer s.close(db)
	}
	if rc != 0 || db == 0 {
		return nil, zero, false
	}
	s.limit(db, 0, 1<<20) // SQLITE_LIMIT_LENGTH
	headers, body := s.response(db, key, hash)
	data, at := decodeCachedResponse(headers, body)
	return data, at, false
}

func (s *sqlAPI) response(db uintptr, key string, hash uint32) ([]byte, []byte) {
	const query = `SELECT r.res_id,r.body_end,r.head,r.check_sum,b.start,b.end,b.blob,b.check_sum
  FROM resources AS r INDEXED BY index_resources_cache_key_hash_doomed
  JOIN blobs AS b INDEXED BY index_blobs_res_id_start ON b.res_id=r.res_id
  WHERE r.cache_key_hash=? AND r.cache_key=? AND r.doomed=0 ORDER BY b.start LIMIT 17`
	var stmt uintptr
	if s.prepare(db, query, -1, &stmt, 0) != 0 {
		return nil, nil
	}
	defer s.finalize(stmt)
	if s.bindInt(stmt, 1, int32(hash)) != 0 || s.bindText(stmt, 2, key, -1, ^uintptr(0)) != 0 {
		return nil, nil
	}
	// Each stream has an independent CRC over the bytes followed by the key
	// hash in network byte order. SQLite owns the buffer until the next step.
	checksumKey := binary.BigEndian.AppendUint32(nil, hash)
	stream := func(col int32) []byte {
		ptr := s.blob(stmt, col)
		n := s.size(stmt, col)
		if ptr == nil || n <= 0 || n > 256<<10 {
			return nil
		}
		b := unsafe.Slice(ptr, n)
		if crc32.Update(crc32.ChecksumIEEE(b), crc32.IEEETable, checksumKey) != uint32(s.number(stmt, col+1)) {
			return nil
		}
		return b
	}
	var id, end int64
	var header, body []byte
	for i := 0; i <= 16; i++ {
		switch s.step(stmt) {
		case 101: // SQLITE_DONE
			if int64(len(body)) == end {
				return header, body
			}
			return nil, nil
		case 100: // SQLITE_ROW
			if i == 0 {
				id, end = s.number(stmt, 0), s.number(stmt, 1)
				header = bytes.Clone(stream(2))
				if len(header) == 0 || end <= 0 || end > 256<<10 {
					return nil, nil
				}
			}
			if s.number(stmt, 0) != id || s.number(stmt, 4) != int64(len(body)) {
				return nil, nil
			}
			chunk := stream(6)
			next := int64(len(body) + len(chunk))
			if len(chunk) == 0 || next > end || s.number(stmt, 5) != next {
				return nil, nil
			}
			body = append(body, chunk...)
		default:
			return nil, nil
		}
	}
	return nil, nil
}
