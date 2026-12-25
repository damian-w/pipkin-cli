package pipkin

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReadBounded(t *testing.T) {
	for _, size := range []int{0, 4, 5} {
		data, err := readBounded(strings.NewReader(strings.Repeat("x", size)), 4)
		if size <= 4 {
			if err != nil || len(data) != size {
				t.Fatalf("read %d bytes: got %d, %v", size, len(data), err)
			}
		} else if !errors.Is(err, errReadTooLarge) || data != nil {
			t.Fatalf("oversized input returned data: %v", err)
		}
	}
	want := errors.New("reader failed")
	if data, err := readBounded(iotest.ErrReader(want), 4); data != nil || !errors.Is(err, want) {
		t.Fatalf("reader error lost: %v", err)
	}
	if _, err := readBounded(strings.NewReader(""), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := readBounded(strings.NewReader("x"), 0); !errors.Is(err, errReadTooLarge) {
		t.Fatal("zero limit accepted a byte")
	}
}

func TestProviderFileLimits(t *testing.T) {
	for _, test := range []struct {
		name  string
		limit int
	}{
		{"reply", maxRecord},
		{"event", 4096},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "provider")
			for _, size := range []int{test.limit, test.limit + 1} {
				if err := os.WriteFile(path, []byte(strings.Repeat("private-content", size/15+1)[:size]), 0600); err != nil {
					t.Fatal(err)
				}
				data, err := readFileBounded(path, int64(test.limit))
				if size == test.limit {
					if err != nil || len(data) != size {
						t.Fatalf("boundary rejected: %v", err)
					}
				} else if err == nil || data != nil || strings.Contains(err.Error(), "private-content") {
					t.Fatal("oversized file must fail without returning content")
				}
			}
		})
	}
}
