package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestMergeStricterSessionHintKeepsExplicitAutomatedOverride(t *testing.T) {
	caller := entry.SessionQuoteHint{SessionClass: entry.SessionDispatchedTask, StickyBy: "dispatch_title"}
	stored := entry.SessionQuoteHint{SessionClass: entry.SessionDispatchedTask, StickyBy: "explicit_override:manual"}
	h := mergeStricterSessionHint(caller, stored)
	if h.SessionClass != entry.SessionDispatchedTask || h.StickyBy != stored.StickyBy {
		t.Fatalf("merged hint=%+v", h)
	}
	ev := entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-x", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}
	if p := entry.ResolveEvidenceSessionProvenance(ev, h); !p.Managed {
		t.Fatalf("provenance=%+v, want Managed", p)
	}
}
