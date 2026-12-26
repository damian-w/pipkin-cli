package pipkin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/windows"
)

func TestClaudeSQLCache(t *testing.T) {
	sql := winSQL()
	if sql == nil {
		t.Skip("WinSQLite unavailable")
	}
	var execSQL func(uintptr, string, uintptr, uintptr, uintptr) int32
	purego.RegisterFunc(&execSQL, windows.NewLazySystemDLL("winsqlite3.dll").NewProc("sqlite3_exec").Addr())

	// This key has a negative signed hash and selects shard 1 of 3.
	key := strings.Replace(testKey, "000001/", "000004/", 1)
	const hash = -1049104659
	const body = `{"cedar_ember":{"eligible":true,"grants":[{"resets_left":2}]}}`
	headers := []byte("\x00date:Thu, 01 Jan 2026 00:10:00 GMT\x00")
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	data := enc.EncodeAll([]byte(body), nil)
	crc := func(b []byte) int32 {
		return int32(crc32.ChecksumIEEE(binary.BigEndian.AppendUint32(bytes.Clone(b), 0xc177eeed)))
	}
	schema := fmt.Sprintf(`
CREATE TABLE resources(res_id INTEGER PRIMARY KEY, cache_key_hash INTEGER, cache_key TEXT, doomed INTEGER, check_sum INTEGER, body_end INTEGER, head BLOB);
CREATE INDEX index_resources_cache_key_hash_doomed ON resources(cache_key_hash, doomed);
CREATE TABLE blobs(res_id INTEGER, start INTEGER, end INTEGER, check_sum INTEGER, blob BLOB);
CREATE UNIQUE INDEX index_blobs_res_id_start ON blobs(res_id, start);
INSERT INTO resources VALUES(1,%d,'%s',0,%d,%d,X'%x');
INSERT INTO blobs VALUES(1,0,8,%d,X'%x'),(1,8,%d,%d,X'%x');
`, hash, key, crc(headers), len(data), headers, crc(data[:8]), data[:8], len(data), crc(data[8:]), data[8:])

	for name, mutation := range map[string]string{
		"valid": "", "locked": "", "pending WAL": "", "pending journal": "",
		"wrong key":  "UPDATE resources SET cache_key='other'",
		"doomed":     "UPDATE resources SET doomed=1",
		"bad header": "UPDATE resources SET check_sum=0",
		"bad chunk":  "UPDATE blobs SET check_sum=0 WHERE start=8",
		"incomplete": "DELETE FROM blobs WHERE start=8",
		"gap":        "UPDATE blobs SET start=9 WHERE start=8",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "sqldb1")
			if err := os.WriteFile(filepath.Join(dir, "index"), []byte("SQLCacheWal3"), 0600); err != nil {
				t.Fatal(err)
			}
			var db uintptr
			if rc := sql.open(file, &db, 6, 0); rc != 0 {
				if db != 0 {
					sql.close(db)
				}
				t.Fatalf("open fixture: %d", rc)
			}
			rc := execSQL(db, schema+mutation, 0, 0, 0)
			if closeRC := sql.close(db); rc != 0 || closeRC != 0 {
				t.Fatalf("create fixture: exec=%d close=%d", rc, closeRC)
			}
			if name == "pending WAL" || name == "pending journal" {
				suffix := map[string]string{"pending WAL": "-wal", "pending journal": "-journal"}[name]
				if err := os.WriteFile(file+suffix, []byte("pending"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() map[string][]byte {
				files, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				m := make(map[string][]byte)
				for _, f := range files {
					b, err := os.ReadFile(filepath.Join(dir, f.Name()))
					if err != nil {
						t.Fatal(err)
					}
					m[f.Name()] = b
				}
				return m
			}
			before := snapshot()
			var guard windows.Handle
			if name == "locked" {
				p, err := windows.UTF16PtrFromString(file)
				if err != nil {
					t.Fatal(err)
				}
				guard, err = windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			got, at, locked := sqlCacheBody(dir, key)
			if guard != 0 {
				windows.CloseHandle(guard)
			}
			if name == "valid" {
				if string(got) != body || at.Unix() != 1767226200 || locked {
					t.Fatal("missing valid multi-chunk response")
				}
			} else if len(got) != 0 || !at.IsZero() || name == "locked" && !locked {
				t.Fatalf("unexpected cache result: %d bytes, %v, locked=%v", len(got), at, locked)
			}
			if !reflect.DeepEqual(before, snapshot()) {
				t.Fatal("cache files changed")
			}
		})
	}
}
