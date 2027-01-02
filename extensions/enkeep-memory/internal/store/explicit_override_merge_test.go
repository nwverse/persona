package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestQuoteHintExplicitAutomatedOverrideWinsBothOrders(t *testing.T) {
	for _, explicitFirst := range []bool{false, true} {
		normal := entry.SessionQuoteHint{SessionClass: entry.SessionDispatchedTask, StickyBy: "dispatch_title"}
		explicit := entry.SessionQuoteHint{SessionClass: entry.SessionDispatchedTask, StickyBy: "explicit_override:manual"}
		st := &State{SeenSessions: map[string]*SeenSession{}, quoteHints: map[string]entry.SessionQuoteHint{}}
		if explicitFirst {
			st.quoteHints["host-a/ses-x"] = explicit
			st.SeenSessions["host-a/ses-x"] = &SeenSession{SessionClass: normal.SessionClass, SessionClassReason: normal.StickyBy}
		} else {
			st.quoteHints["host-a/ses-x"] = normal
			st.SeenSessions["host-a/ses-x"] = &SeenSession{SessionClass: explicit.SessionClass, SessionClassReason: explicit.StickyBy}
		}
		h := st.QuoteHint("agents/host-a/ses-x")
		if h.SessionClass != entry.SessionDispatchedTask || h.StickyBy != explicit.StickyBy {
			t.Fatalf("explicitFirst=%v hint=%+v", explicitFirst, h)
		}
		ev := entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-x", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}
		if p := entry.ResolveEvidenceSessionProvenance(ev, h); !p.Managed {
			t.Fatalf("explicitFirst=%v provenance=%+v, want Managed", explicitFirst, p)
		}
	}
	direct := entry.SessionQuoteHint{SessionClass: entry.SessionDirectHuman, StickyBy: "explicit_override:manual"}
	dispatched := entry.SessionQuoteHint{SessionClass: entry.SessionDispatchedTask, StickyBy: "dispatch_title"}
	if got := mergeStrongerQuoteHint(direct, dispatched); got.SessionClass != entry.SessionDispatchedTask || got.StickyBy != dispatched.StickyBy {
		t.Fatalf("direct explicit override must keep current stronger-session behavior: %+v", got)
	}
}
