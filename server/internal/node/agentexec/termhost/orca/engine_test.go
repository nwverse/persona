package orca

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestEngineReportTracksDeltasAndPollInterval(t *testing.T) {
	var r EngineReport
	if got := r.Found(); got != nil {
		t.Fatalf("Found before Said = %v, want nil", got)
	}
	if got := r.Replace(proto.Engine{ID: proto.EngineOrca, Available: true}); got != nil {
		t.Fatalf("Replace before Said = %v, want nil", got)
	}
	herdrRow := proto.Engine{ID: proto.EngineHerdr, Name: "herdr", Available: true, Version: "0.9.5"}
	orcaRunning := proto.Engine{ID: proto.EngineOrca, Name: "Orca", Available: true, State: proto.EngineRunning, Version: "1.4.277"}
	said := r.Said([]proto.Engine{herdrRow, orcaRunning})
	if len(said) != 2 || !slices.Equal(r.Found(), said) {
		t.Fatalf("Said/Found mismatch: said=%+v found=%+v", said, r.Found())
	}
	// Mutating the returned Found slice must not mutate internal state.
	found := r.Found()
	found[0].Name = "mutated"
	if r.Found()[0].Name != "herdr" {
		t.Fatalf("Found did not clone internal slice: %+v", r.Found())
	}
	// Identical row reports nil (no change).
	if got := r.Replace(orcaRunning); got != nil {
		t.Fatalf("Replace unchanged = %+v, want nil", got)
	}
	// Unknown engine ID reports nil.
	if got := r.Replace(proto.Engine{ID: "unknown", Available: true}); got != nil {
		t.Fatalf("Replace unknown = %+v, want nil", got)
	}
	// Changed Orca row preserves sibling rows.
	orcaStopped := proto.Engine{ID: proto.EngineOrca, Name: "Orca", Available: false, State: proto.EngineStopped, Version: "1.4.277"}
	updated := r.Replace(orcaStopped)
	if len(updated) != 2 || updated[0] != herdrRow || updated[1] != orcaStopped {
		t.Fatalf("Replace stopped = %+v", updated)
	}
	// Repeating the same state returns nil.
	if got := r.Replace(orcaStopped); got != nil {
		t.Fatalf("Replace repeated = %+v, want nil", got)
	}
	// Default and overridden poll interval.
	if got := r.PollInterval(); got != EngineEvery {
		t.Fatalf("default PollInterval = %v, want %v", got, EngineEvery)
	}
	r.SetPollInterval(25 * time.Millisecond)
	if got := r.PollInterval(); got != 25*time.Millisecond {
		t.Fatalf("overridden PollInterval = %v, want 25ms", got)
	}
	r.SetPollInterval(0)
	if got := r.PollInterval(); got != EngineEvery {
		t.Fatalf("reset PollInterval = %v, want %v", got, EngineEvery)
	}
}
