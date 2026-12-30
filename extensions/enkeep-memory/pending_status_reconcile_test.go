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
