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

func TestHistoryLegacyZeroTime(t *testing.T) {
	zero := []json.RawMessage{nil, []byte("null"), []byte(`""`), []byte(`"0001-01-01T00:00:00Z"`), []byte(`"0001-01-01T08:00:00.000+08:00"`)}
	for _, a := range zero {
		for _, b := range zero {
			if !sameTime(a, b) {
				t.Fatalf("zero times differ: %s and %s", a, b)
			}
		}
		for _, b := range []string{"0", `"invalid"`, `"0001-01-01T00:00:00.000000001Z"`} {
			if sameTime(a, []byte(b)) || sameTime([]byte(b), a) {
				t.Fatalf("matched nonzero or malformed timestamp %s", b)
			}
		}
	}
}

func TestHistoryAlignSingleRetraction(t *testing.T) {
	previous, err := decode([]byte(`[{"kind":"scope","at":1},{"kind":"estimate","at":2},{"kind":"memory","at":3}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, raw string
		preview   []int64
		want      []int64
	}{
		{"one rollback", `[{"kind":"scope","at":1},{"kind":"memory","at":3}]`, nil, []int64{1, 3}},
		{"rollback and replacement", `[{"kind":"memory","at":3},{"kind":"dispatch","at":4}]`, nil, nil},
		{"two missing", `[{"kind":"memory","at":3}]`, nil, nil},
		{"mirrored estimate", `[{"kind":"scope","at":1},{"kind":"memory","at":3}]`, []int64{2}, nil},
		{"unrelated preview", `[{"kind":"scope","at":1},{"kind":"memory","at":3}]`, []int64{1}, []int64{1, 3}},
		{"append", `[{"kind":"scope","at":1},{"kind":"estimate","at":2},{"kind":"memory","at":3},{"kind":"dispatch","at":4}]`, nil, []int64{1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cursor{Positions: []int64{1, 2, 3}, Previews: tc.preview}
			s, err := selectEvents(Brief, []byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			err = align(Brief, &c, previous, s, 0)
			if tc.want == nil {
				if err == nil || !slices.Equal(c.Positions, []int64{1, 2, 3}) {
					t.Fatal("unsafe retraction changed the cursor")
				}
			} else if err != nil || !slices.Equal(c.Positions, tc.want) {
				t.Fatalf("positions %v: %v", c.Positions, err)
			}
		})
	}
}

func TestHistoryOversizedPreviewControls(t *testing.T) {
	const controls = `{"verdict":"accepted","user_check":true,"decided":"decision","decided_told":"2026-01-01T00:00:00Z","outward_previous_state":"parked","delivery_recheck":{"key":"check","reason":"changed"}}`
	raw := []byte("[" + strings.TrimSuffix(controls, "}") + `,"note":"` + strings.Repeat("x", reviewBytes) + `"}]`)
	_, compact, _, err := Project(Reviews, raw, Summary{})
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]json.RawMessage
	if json.Unmarshal(compact, &got) != nil || json.Unmarshal([]byte(controls), &want) != nil || len(got) != len(want) {
		t.Fatal("wrong preview shape")
	}
	for k, v := range want {
		if string(got[k]) != string(v) {
			t.Fatalf("control field %s changed", k)
		}
	}
}
