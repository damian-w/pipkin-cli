package pipkin

import (
	"maps"
	"slices"
	"testing"
)

func TestClaudeTaskRoster(t *testing.T) {
	rows := []claudeAgent{
		{"a", "interactive", "busy", 1},
		{"a", "interactive", "busy", 1},
		{"b", "interactive", "shell", 2},
		{"c", "interactive", "waiting", 3},
		{"d", "interactive", "idle", 4},
		{"conflict", "interactive", "idle", 5},
		{"conflict", "interactive", "busy", 6},
		{"one", "interactive", "busy", 7},
		{"two", "interactive", "busy", 7},
		{"other", "interactive", "new-status", 0},
		{"", "interactive", "busy", 8},
		{"hidden", "background", "busy", 9},
		{usageSessionPrefix + "test", "interactive", "busy", 1},
	}
	want := map[string]string{}
	for id, state := range map[string]string{
		"a": "working", "b": "working", "c": "needs_attention", "d": "idle",
		"conflict": "unknown", "other": "unknown",
	} {
		want[taskOpaqueID("claude", id)] = state
	}
	for range 2 {
		got := map[string]string{}
		p := normalizeTaskProvider(claudeTasks(rows))
		for _, task := range p.Tasks {
			if task.UpdatedAt != nil {
				t.Fatalf("unexpected update time: %+v", task)
			}
			got[task.ID] = task.Status
		}
		if p.Coverage != "partial" || !maps.Equal(got, want) || len(p.Tasks) != len(want) {
			t.Fatalf("got %+v, want %v", p, want)
		}
		slices.Reverse(rows)
	}
}
