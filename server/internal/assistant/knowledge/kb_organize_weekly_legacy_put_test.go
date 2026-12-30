package knowledge

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// A legacy organizing-settings client (the daily-page card) sends only enabled and expected_enabled. If a newer
// client already saved a computer/launcher and left weekly unset (nil, which follows enabled), that legacy PUT
// silently switches the weekly pass on: the response carries no weekly field, and the next Sunday starts a session.
// Explicit weekly:false stays off; no computer skips the week with machine_unset and starts nothing.
func TestKBOrganizeWeeklyLegacySettingsPUT(t *testing.T) {
	put := func(w *weeklyRig, body string) (int, kbOrganizingDoc, string) {
		r := httptest.NewRequest("PUT", "/api/v1/kb/organizing/settings", strings.NewReader(body))
		rec := httptest.NewRecorder()
		serveHTTP(w.c, rec, r)
		var d kbOrganizingDoc
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		return rec.Code, d, rec.Body.String()
	}

	t.Run("weekly unset and machine configured: legacy PUT turns it on", func(t *testing.T) {
		w := newWeeklyRig(t)
		w.settings(func(d *kbOrganizingDoc) { d.Enabled, d.Weekly = false, nil }) // machine/launcher from the new card
		code, d, body := put(w, `{"enabled":true,"expected_enabled":false}`)
		if code != 200 || d.Weekly != nil || !w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn() || d.Machine != "studio" || d.Launcher != "claude" {
			t.Fatalf("legacy PUT: %d %s weeklyOn=%v", code, body, w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn())
		}
		if strings.Contains(body, `"weekly":`) {
			t.Fatalf("the response told the legacy client about weekly: %s", body)
		}
		if !w.lane() || w.state() == nil || w.state().Phase != organizeWeeklyStarted {
			t.Fatalf("the weekly round did not start; state %+v", w.state())
		}
		if got := len(w.pc.called(assistantwire.DeviceSessionStart)); got != 1 {
			t.Fatalf("session.start calls: %d, want 1", got)
		}
	})

	t.Run("explicit weekly false stays off", func(t *testing.T) {
		w := newWeeklyRig(t)
		w.settings(func(d *kbOrganizingDoc) { off := false; d.Enabled, d.Weekly = false, &off })
		code, d, body := put(w, `{"enabled":true,"expected_enabled":false}`)
		if code != 200 || d.Weekly == nil || *d.Weekly || w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn() {
			t.Fatalf("legacy PUT with weekly false: %d %s weeklyOn=%v", code, body, w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn())
		}
		w.lane()
		if w.state().Run != nil {
			t.Fatalf("a weekly round started with weekly false: %+v", w.state().Run)
		}
		if got := len(w.pc.called(assistantwire.DeviceSessionStart)); got != 0 {
			t.Fatalf("session.start calls: %d, want 0", got)
		}
	})

	t.Run("no machine: weeklyOn is true but the week is skipped with machine_unset", func(t *testing.T) {
		w := newWeeklyRig(t)
		w.settings(func(d *kbOrganizingDoc) { d.Enabled, d.Weekly, d.Machine, d.Launcher = false, nil, "", "" })
		code, d, body := put(w, `{"enabled":true,"expected_enabled":false}`)
		if code != 200 || d.Weekly != nil || !w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn() {
			t.Fatalf("legacy PUT without machine: %d %s weeklyOn=%v", code, body, w.c.kb.organizing.Bind(w.c.host).Settings().WeeklyOn())
		}
		w.lane()
		if w.state() == nil || w.state().Run != nil || w.state().Wait != organizeWeeklyNoMachine || w.outcome().Outcome != "skipped" || w.outcome().Reason != organizeWeeklyNoMachine {
			t.Fatalf("without machine: state %+v, outcome %+v", w.state(), w.outcome())
		}
		if got := len(w.pc.called(assistantwire.DeviceSessionStart)); got != 0 {
			t.Fatalf("session.start calls: %d, want 0", got)
		}
		if got := len(w.pc.called(organizeFileWrite)); got != 0 {
			t.Fatalf("file.write calls: %d, want 0", got)
		}
	})
}

// Whatever the settings hold, a weekly merge is only ever a pending proposal: it is never applied by the round, and
// confirming that proposal is refused by the interface ("merging topics is not available yet"). The topics stay two.
func TestKBOrganizeWeeklyMergeOnlyProposes(t *testing.T) {
	w := newWeeklyRig(t)
	run := w.began()
	w.running()
	w.answer(weeklyList(run.ID, weeklyFirstEntries()...), weeklyAnswer(8))
	w.collected()
	if p := w.step(); p != organizeWeeklyApplying {
		t.Fatalf("phase %q after collecting", p)
	}
	if p := w.step(); p != organizeWeeklyIdle {
		t.Fatalf("phase %q after applying", p)
	}
	var merge *kb.TopicBatch
	for _, b := range w.batches() {
		if len(b.Edits) == 1 && b.Edits[0].MergeInto != "" {
			if b.State != kbwire.TopicBatchPending {
				t.Fatalf("merge batch %s state %q, want pending", b.ID, b.State)
			}
			bb := b
			merge = &bb
		}
	}
	if merge == nil || merge.Edits[0].Topic != "compost" || merge.Edits[0].MergeInto != "beds" {
		t.Fatalf("no pending merge proposal: %+v", w.batches())
	}
	if _, err := w.e.ConfirmTopicBatch("compost", merge.ID, w.now); err == nil || !strings.Contains(err.Error(), "merging topics is not available yet") {
		t.Fatalf("confirming a merge proposal: %v", err)
	}
	if _, ok := w.e.Store.Topic("compost"); !ok {
		t.Fatal("compost was merged away")
	}
	if _, ok := w.e.Store.Topic("beds"); !ok {
		t.Fatal("beds is gone")
	}
}
