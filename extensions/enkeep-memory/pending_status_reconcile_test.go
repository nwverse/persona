package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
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
