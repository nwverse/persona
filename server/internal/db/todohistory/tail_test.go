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
			if keep, preview, _, err := Project(tc.kind, raw, Summary{}); err != nil || !keep[3] || !json.Valid(preview) || len(preview) > tc.budget {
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

func TestHistoryActiveRecordsSurviveOrdinaryChurn(t *testing.T) {
	reviews := []map[string]any{
		{"verdict": "parked", "decided": "decision"},
		{"verdict": "accepted", "user_check": true, "delivery_recheck": map[string]string{"reason": "changed"}},
		{"verdict": "parked", "agent_wait": map[string]string{"outcome": "timeout"}},
	}
	brief := []map[string]any{{"kind": "dispatch", "todo_id": "active", "round_id": "open"}}
	for i := range 150 {
		reviews = append(reviews, map[string]any{"verdict": "timed_out"})
		brief = append(brief, map[string]any{"kind": "dispatch", "todo_id": "other", "round_id": strings.Repeat("a", i+1)})
	}
	for kind, items := range map[string][]map[string]any{Reviews: reviews, Brief: brief} {
		raw, _ := json.Marshal(items)
		keep, err := Select(kind, raw)
		if err != nil || !keep[0] || !keep[len(keep)-1] || kind == Reviews && (!keep[1] || !keep[2]) {
			t.Fatalf("%s lost active records: %v", kind, err)
		}
	}
}

func TestHistoryAlignEquivalentInstants(t *testing.T) {
	for _, ts := range []string{"2026-01-01T00:00:00.5+00:00", "2026-01-01T00:00:00.500Z", "2026-01-01T08:00:00.5+08:00"} {
		old := json.RawMessage(`{"at":"` + ts + `","verdict":"parked"}`)
		s, err := selectEvents(Reviews, []byte(`[{"at":"2026-01-01T00:00:00.5Z","verdict":"parked"}]`))
		if err != nil {
			t.Fatal(err)
		}
		if err := align(Reviews, &cursor{Positions: []int64{1}}, []json.RawMessage{old}, s, 0); err != nil {
			t.Fatalf("%s: %v", ts, err)
		}
	}
	if !sameTime([]byte("12"), []byte("12")) || sameTime([]byte("12"), []byte("13")) || sameTime([]byte(`"2026-01-01T00:00:00Z"`), []byte(`"2026-01-01T00:00:01Z"`)) {
		t.Fatal("different instants compared equal or numeric identity lost")
	}
}
