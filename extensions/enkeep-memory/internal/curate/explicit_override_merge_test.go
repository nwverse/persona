package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestMergedSessionQuoteHintKeepsExplicitAutomatedOverride(t *testing.T) {
	base := &store.State{SeenSessions: map[string]*store.SeenSession{
		"host-a/ses-x": {SessionClass: entry.SessionDispatchedTask, SessionClassReason: "dispatch_title"},
	}}
	staged := &store.State{SeenSessions: map[string]*store.SeenSession{
		"host-a/ses-x": {SessionClass: entry.SessionDispatchedTask, SessionClassReason: "explicit_override:manual"},
	}}
	h := mergedSessionQuoteHint(base, staged, "agents/host-a/ses-x")
	if h.SessionClass != entry.SessionDispatchedTask || h.StickyBy != "explicit_override:manual" {
		t.Fatalf("merged hint=%+v", h)
	}
	ev := entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-x", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}
	if p := entry.ResolveEvidenceSessionProvenance(ev, h); !p.Managed {
		t.Fatalf("provenance=%+v, want Managed", p)
	}
}
