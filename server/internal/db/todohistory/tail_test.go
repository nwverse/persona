package todohistory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestHistoryByteBudgetAndLiveRecords(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		budget int
	}{{Reviews, reviewBytes}, {Brief, briefBytes}} {
		t.Run(tc.kind, func(t *testing.T) {
			large := strings.Repeat("a", tc.budget/2)
			entries := []map[string]any{
				{"kind": "scope", "approval": map[string]string{"conversation": "owner"}, "agent_wait": map[string]string{"outcome": "timeout"}},
				{"kind": "memory", "note": large},
				{"kind": "memory", "note": large},
				{"kind": "completion", "verdict": "accepted"},
			}
			raw, err := json.Marshal(entries)
			if err != nil {
				t.Fatal(err)
			}
			keep, err := Select(tc.kind, raw)
			if err != nil || !slices.Equal(keep, []bool{true, false, true, true}) {
				t.Fatalf("mask %v: %v", keep, err)
			}
			entries[3]["note"] = large + large
			raw, _ = json.Marshal(entries)
			if _, err = Select(tc.kind, raw); err == nil {
				t.Fatal("oversized active entry silently lost")
			}
		})
	}
}

func TestHistoryRejectsInvalidInput(t *testing.T) {
	for _, raw := range []string{`{}`, `[null]`, `[{"agent_wait":{"wake_sent_at":"invalid"}}]`} {
		if _, err := Select(Reviews, []byte(raw)); err == nil {
			t.Fatal("invalid history accepted")
		}
	}
	for _, raw := range []string{`{}`, `{"version":1,"count":1,"next":5,"positions":[3,2]}`, `{"version":2,"count":1,"next":5}`} {
		if _, err := parseCursor([]byte(raw)); err == nil {
			t.Fatal("invalid cursor accepted")
		}
	}
}
