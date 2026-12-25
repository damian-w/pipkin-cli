package pipkin

import (
	"testing"
	"time"
)

func TestTaskWakeBoundary(t *testing.T) {
	if at := lastWake(); at.IsZero() || at.After(time.Now()) {
		t.Fatal("could not establish local boot or wake time")
	}
}
