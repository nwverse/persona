package taskworkspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// Conversation x led a direction, which y leads now, and leads another one since. What was recorded under x stays with
// the direction y leads, answers under y, and is out of reach of anything asked or written as x.
func TestOKRStaysWithADirectionThatChangedHands(t *testing.T) {
	_, store, reader, _ := newTestStore(t)
	ctx := t.Context()
	store.lead = leadOf{reader}
	reader.dirs = map[string]modapi.WorkspaceDirection{"x": {ID: "x", Key: "x", Name: "Release", TenureID: "first"}}
	at := func(id string) okrDirection {
		t.Helper()
		d, err := store.authorizeLead(ctx, modapi.ToolCall{}, id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	write := func(id, objective string, value float64) {
		t.Helper()
		d, at := at(id), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		note := "note of " + objective
		if out, err := store.saveOKR(ctx, d, okrSaveInput{Enabled: boolPtr(true), Objective: &objective,
			KeyResults: &[]keyResultPatch{{ID: "kr1", Title: strPtr("KR of " + objective)}}}); err != nil || out.DirectionID != id {
			t.Fatalf("save as %s: %+v %v", id, out, err)
		}
		if out, err := store.appendNote(ctx, d, okrNoteInput{KRID: "kr1", ID: "n1", Text: note, At: &at}); err != nil || out.DirectionID != id {
			t.Fatalf("note as %s: %+v %v", id, out, err)
		}
		if out, err := store.saveMetrics(ctx, d, metricsSaveInput{Metrics: &[]metricPatch{{ID: "m1", Title: strPtr("Latency")}}}); err != nil || out.DirectionID != id {
			t.Fatalf("metrics as %s: %+v %v", id, out, err)
		}
		if out, err := store.recordPoint(ctx, d, metricRecordInput{MetricID: "m1", ID: "p1", Value: &value, At: &at}); err != nil || out.DirectionID != id {
			t.Fatalf("point as %s: %+v %v", id, out, err)
		}
	}
	// answers is everything a caller is told of the direction it knows as id.
	answers := func(id string) string {
		t.Helper()
		d, err := store.requireDirection(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		board, err := store.getOKR(ctx, d, okrGetInput{})
		if err != nil {
			t.Fatal(err)
		}
		notes, err := store.getOKR(ctx, d, okrGetInput{KRID: "kr1"})
		if err != nil {
			t.Fatal(err)
		}
		points, err := store.getOKR(ctx, d, okrGetInput{MetricID: "m1"})
		if err != nil {
			t.Fatal(err)
		}
		legacy, err := store.legacyProjection(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]any{board, notes, points, legacy})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	wantOnly := func(id, objective string) string {
		t.Helper()
		got := answers(id)
		for part, n := range map[string]int{`"note of ` + objective: 2, `"KR of ` + objective: 2, `"direction_id":"` + id + `"`: strings.Count(got, `"direction_id"`)} {
			if strings.Count(got, part) != n || n == 0 {
				t.Errorf("%s as %s: %d of %s, want %d:\n%s", objective, id, strings.Count(got, part), part, n, got)
			}
		}
		return got
	}

	write("x", "Ship it", 1)
	before := wantOnly("x", "Ship it")

	reader.dirs = map[string]modapi.WorkspaceDirection{"y": {ID: "y", Key: "x", Name: "Release", TenureID: "second"}}
	if got := wantOnly("y", "Ship it"); got != strings.ReplaceAll(before, `"direction_id":"x"`, `"direction_id":"y"`) {
		t.Errorf("the takeover changed what is told:\n%s\n%s", before, got)
	}
	reader.dirs["x"] = modapi.WorkspaceDirection{ID: "x", Key: "dir_seat_9", Name: "Another", TenureID: "third"}
	if got := answers("x"); strings.Contains(got, "Ship it") {
		t.Errorf("x is told of the direction it handed over:\n%s", got)
	}
	kept := answers("y")
	write("x", "Start over", 2)
	wantOnly("x", "Start over")
	if got := answers("y"); got != kept {
		t.Errorf("a write as x reached the direction y leads:\n%s\n%s", kept, got)
	}
	kept = answers("x")
	if _, err := store.saveOKR(ctx, at("y"), okrSaveInput{Objective: strPtr("Ship it twice")}); err != nil {
		t.Fatal(err)
	}
	if got := answers("x"); got != kept {
		t.Errorf("a write as y reached the direction x leads:\n%s\n%s", kept, got)
	}

	reader.listed = []modapi.WorkspaceDirection{reader.dirs["y"], reader.dirs["x"]}
	rows, err := store.overview(ctx)
	if err != nil || len(rows.Items) != 2 || rows.Items[0].DirectionID != "y" || rows.Items[0].Objective != "Ship it twice" ||
		rows.Items[1].DirectionID != "x" || rows.Items[1].Objective != "Start over" {
		t.Errorf("overview: %+v %v", rows, err)
	}
}

// A direction whose key the manager did not tell is refused: its id would be another direction's key.
func TestOKRRefusesADirectionWithoutIdentity(t *testing.T) {
	if d, err := okrDirectionOf(modapi.WorkspaceDirection{ID: "y"}); err == nil || d != (okrDirection{}) {
		t.Errorf("accepted %+v", d)
	}
}

// leadOf lets every caller through with the direction as the manager tells it.
type leadOf struct{ directions *fakeDirectionReader }

func (l leadOf) AuthorizeDirectionLead(ctx context.Context, _ modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return l.directions.Direction(ctx, id)
}
