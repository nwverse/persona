package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestCorrectionListTotalEqualsStandingSentPlusBlocked(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	good := dispEntry("entry-good-pending", "2026-12-01")
	good.Status = entry.Candidate
	blocked := dispEntry("entry-blocked-pending", "2026-12-01")
	blocked.Status = entry.Candidate
	blocked.Flags = append(blocked.Flags, entry.PermissionGrantOrRelax)
	a, st := newDispositionApp(t, map[string]*entry.Entry{good.ID: good, blocked.ID: blocked})
	raw, err := a.correctionListTool(json.RawMessage(`{"state":"pending","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil {
		t.Fatal(err)
	}
	_, traces := a.exitTraces(st.S)
	sum := memsrc.SummarizePendingCorrections(st.S, traces)
	if listed.Total != sum.Total || sum.Total != sum.Sent+sum.Blocked {
		t.Fatalf("list=%d summary=%+v", listed.Total, sum)
	}
}

func TestDispositionDecideAndUndoChangeOnlyPendingSegment(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	e := dispEntry("entry-decide-roundtrip", "2026-12-01")
	e.Status = entry.Candidate
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	compile := func() bool {
		chosen, _ := memsrc.CompileResidentWithOptions(st.S, nil, 4096, memsrc.CompileOptions{
			StandingProfile: memsrc.StandingProfileNucleus4K, AsOfDay: "2026-12-30", UnifiedLine: true,
		})
		for _, c := range chosen {
			if c.ID == e.ID {
				return true
			}
		}
		return false
	}
	if !compile() {
		t.Fatal("pending correction missing before disposition")
	}
	out, err := callDecide(a, dispositionDecision{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic destination"})
	if err != nil {
		t.Fatal(err)
	}
	if compile() {
		t.Fatal("decided correction remained in the pending segment")
	}
	opID, _ := out["op_id"].(string)
	if err := callUndo(a, opID); err != nil {
		t.Fatal(err)
	}
	if !compile() {
		t.Fatal("undone correction did not return to the pending segment")
	}
}

func TestOverviewPendingSummaryUsesEffectiveLiveDeltaState(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileNucleus4K)
	old := dispEntry("entry-live-wrong", "2026-12-01")
	old.Status = entry.Candidate
	a, st := newDispositionApp(t, map[string]*entry.Entry{old.ID: old})
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaMarkWrong, At: "2026-12-30T12:00:00Z", Day: "2026-12-30",
		TargetIDs: []string{old.ID}, EvidenceIDs: []string{old.ID}, MarkedBy: "user", Reason: "synthetic wrong",
	}); err != nil {
		t.Fatal(err)
	}
	fresh := dispEntry("entry-live-fresh", "2026-12-02")
	fresh.Status = entry.Candidate
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastObserve, At: "2026-12-30T12:01:00Z", Day: "2026-12-30",
		Entry: fresh, FastHot: true,
	}); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	a.writeV05OverviewStatus(&b)
	line := ""
	for _, part := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(part, "Pending corrections:") {
			line = part
		}
	}
	if !strings.Contains(line, "total=1 sent=1 blocked=0") {
		t.Fatalf("pending status line=%q full=%s", line, b.String())
	}
	raw, err := a.correctionListTool(json.RawMessage(`{"state":"pending","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Total int `json:"total"`
		Items []struct {
			CorrectionID string `json:"correction_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].CorrectionID != fresh.ID {
		t.Fatalf("list total=%d items=%+v, overview must describe only %s", listed.Total, listed.Items, fresh.ID)
	}
}
