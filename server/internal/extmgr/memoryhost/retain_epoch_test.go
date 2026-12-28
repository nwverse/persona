package memoryhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestRetainChatEpochManifest(t *testing.T) {
	grant := retainGrant{binding: &Binding{}}
	event, m := retainEvent(3, "revision", "body")
	m.Ref.EpochStart = true
	other := m.Ref
	other.Day = "2026-01-02"
	event.SourceRefs = []kbwire.DurableSourceRef{m.Ref, other}
	params := retainParams(grant, event, m)
	if params.Epoch != "source-generation" || len(params.EpochSegments) != 2 || params.EpochSegments[0] != params.SourceRef.Segment || params.EpochSegments[1] != retainIdentity("archive-stream", params.Epoch, other.Day) {
		t.Fatal(params)
	}
	m.Ref.EpochStart = false
	if delta := retainParams(grant, event, m); delta.Epoch != params.Epoch || len(delta.EpochSegments) != 0 {
		t.Fatal(delta)
	}
}
