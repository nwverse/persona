//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestHealthStrengthPageCoreFitsAndModuleAbsent(t *testing.T) {
	s, f, d, _, key := strengthCardHarness(t)
	draft := strings.TrimPrefix(key, "health-strength-")
	for _, version := range []int{1, 5, 6, 11} {
		for _, page := range []string{"strength.edit", "strength.overview", "strength.home"} {
			raw, _ := json.Marshal(map[string]any{"page": page, "draft": draft})
			res := intakePageResult(t, intakePageHTTP(s, "", "", nil, string(raw), version, "full"))
			b, _ := json.Marshal(res.View)
			if version < 6 && strings.Contains(string(b), `"control"`) {
				t.Fatal("old app got controls")
			}
		}
	}
	off := New(Options{Hub: f, Store: func() Store { return d }, ModulesOff: []string{"health"}})
	if w := intakePageHTTP(off, "", "", nil, `{"page":"strength.overview"}`, 11, "full"); w.Code != 404 {
		t.Fatal("absent module served page", w.Code)
	}
}

func TestHealthStrengthHomeChartFitsVersions(t *testing.T) {
	s, _, _, _, _ := strengthCardHarness(t)
	for _, version := range []int{1, 2, 5, 6, 11} {
		res := intakePageResult(t, intakePageHTTP(s, "", "", nil, `{"page":"strength.home"}`, version, "full"))
		charts := 0
		for _, section := range res.View.Sections {
			for _, item := range section.Items {
				if item.Type == "chart" {
					charts++
					if item.Kind != "bar" || len(item.Series) != 1 || len(item.Series[0].Points) != 7 {
						t.Fatalf("v%d: invalid recent-days chart: %+v", version, item)
					}
				}
			}
		}
		if version == 1 && charts != 0 || version >= 2 && charts != 1 {
			t.Fatalf("v%d: got %d charts after fitting", version, charts)
		}
	}
}

func TestHealthStrengthCatalogFitsOldClientsAndFollowsModule(t *testing.T) {
	s, f, d, _, _ := strengthCardHarness(t)
	ctx := t.Context()
	id := "00000000-0000-4000-8000-" + randomHex(6)
	e := assistantwire.StrengthExercise{ID: id, Name: "Incline press " + randomHex(4), Setting: "Seat 4"}
	if _, _, err := d.HealthStrengthExerciseSave(ctx, e); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	if _, err := d.HealthStrengthSetAdd(ctx, []assistantwire.StrengthSet{{
		ID: "00000000-0000-4000-8000-" + randomHex(6), ExerciseID: id, Weight: 40, Reps: 8, At: now,
	}}); err != nil {
		t.Fatal(err)
	}
	state := `{"page":"strength.exercise","exercise":"` + id + `"}`
	editor := intakePageResult(t, intakePageHTTP(s, "", "catalog_edit:"+id, nil, state, 14, "full"))
	values := map[string]string{"catalog_key": "machine_incline_chest_press"}
	linked := intakePageResult(t, intakePageHTTP(s, "", "catalog_save", values, editor.View.State, 14, "full"))
	if linked.View == nil || linked.Toast == "" {
		t.Fatalf("link action result: %+v", linked)
	}
	for _, version := range []int{1, 5, 13, 14, 15} {
		for _, page := range []string{state, `{"page":"strength.home"}`} {
			res := intakePageResult(t, intakePageHTTP(s, "", "", nil, page, version, "full"))
			raw, err := json.Marshal(res.View)
			text := string(raw)
			if err != nil || strings.Contains(text, `"type":"diagram"`) != (version >= 14) ||
				!strings.Contains(text, "Front and back muscle map") || !strings.Contains(text, "Primary muscles") {
				t.Fatalf("v%d: missing map or fallback text for %s, err %v", version, page, err)
			}
			if page == state && (!strings.Contains(text, "Seat 4") || !strings.Contains(text, "40 kg × 8")) {
				t.Fatalf("v%d: lost the personal settings or set history", version)
			}
		}
	}
	off := New(Options{Hub: f, Store: func() Store { return d }, ModulesOff: []string{"health"}})
	for _, action := range []string{"", "catalog_edit:" + id, "catalog_save", "catalog_unlink"} {
		w := intakePageHTTP(off, "", action, values, editor.View.State, 14, "full")
		if w.Code != 404 {
			t.Fatalf("disabled Health served %q: %d", action, w.Code)
		}
	}
	if w := intakePageHTTP(s, "", "", nil, state, 14, "full"); w.Code != 200 || !strings.Contains(w.Body.String(), "Machine incline chest press") {
		t.Fatal("disabling Health changed the stored exercise link")
	}
}
