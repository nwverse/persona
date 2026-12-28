package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestSeenSessionKeyAndQuoteHintAssistantUUIDParity(t *testing.T) {
	const uid = "00000000-1111-2222-3333-444444444444"
	if got := SeenSessionKeyFromRef("chats/persona-" + uid + "@n1"); got != "persona-"+uid {
		t.Fatalf("SeenSessionKeyFromRef(chats/persona-...) = %q, want persona-%s", got, uid)
	}
	if got := SeenSessionKeyFromRef("agents/host-a/" + uid + "#frag"); got != "host-a/"+uid {
		t.Fatalf("SeenSessionKeyFromRef(agents/...) = %q, want host-a/%s", got, uid)
	}
	if got := SeenSessionKeyFromRef("chats/regular-chat"); got != "" {
		t.Fatalf("SeenSessionKeyFromRef(non-persona chat) = %q, want empty", got)
	}

	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/" + uid: {
				SessionClass:       entry.SessionDispatchedTask,
				ByPersona:          true,
				SessionClassReason: "by_persona",
			},
			// Even if a weaker direct_human entry existed under persona-<uid>, stronger mark wins.
			"persona-" + uid: {
				SessionClass: entry.SessionDirectHuman,
			},
		},
	}

	hLoaded := st.QuoteHint("chats/persona-" + uid)
	if !hLoaded.ByPersona || hLoaded.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("loaded QuoteHint(chats/persona-uuid) = %+v, want ByPersona=true dispatched_task", hLoaded)
	}

	// Verify 100% parity after unloading SeenSessions into hot quoteHints summary.
	st.captureSeenSessionHotSummaries()
	st.SeenSessions = nil
	hUnloaded := st.QuoteHint("chats/persona-" + uid)
	if !hUnloaded.ByPersona || hUnloaded.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("unloaded QuoteHint(chats/persona-uuid) = %+v, want ByPersona=true dispatched_task", hUnloaded)
	}
}

// M-1 (serve / LazyLedgers): writing a new non-user persona-* session while SeenSessions
// is unloaded must NEVER shadow the historical quoteHints map.
func TestQuoteHintLazyLedgersPreservesHistoricalHintsAfterWrite(t *testing.T) {
	dir := t.TempDir()
	stStore, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const managedUID = "11111111-2222-3333-4444-555555555555"
	const humanUID = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	stStore.S.SeenSessions = map[string]*SeenSession{
		"host-a/" + managedUID: {
			SessionClass:       entry.SessionDispatchedTask,
			ByPersona:          true,
			SessionClassReason: "by_persona",
		},
		"host-a/" + humanUID: {
			SessionClass:       entry.SessionDirectHuman,
			SessionClassReason: "legacy_personal_flow_space",
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := stStore.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	stStore.Close()

	serveStore, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(LazyLedgers): %v", err)
	}
	defer serveStore.Close()

	if len(serveStore.S.SeenSessions) != 0 {
		t.Fatalf("expected SeenSessions unloaded under LazyLedgers, got %d", len(serveStore.S.SeenSessions))
	}
	if h := serveStore.S.QuoteHint("agents/host-a/" + managedUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("pre-write QuoteHint(agents/managed) = %+v, want ByPersona+dispatched_task", h)
	}

	// Write a brand-new persona-* session into SeenSessions (len 0 -> 1).
	if serveStore.S.SeenSessions == nil {
		serveStore.S.SeenSessions = map[string]*SeenSession{}
	}
	serveStore.S.SeenSessions["persona-other-spawn-1"] = &SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: "synthetic_origin",
	}

	// Historical managed sessions in quoteHints MUST still be visible under both prefixes.
	if h := serveStore.S.QuoteHint("agents/host-a/" + managedUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1: post-write QuoteHint(agents/managed) lost historical hint: %+v", h)
	}
	if h := serveStore.S.QuoteHint("chats/persona-" + managedUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1: post-write QuoteHint(chats/persona-managed) lost historical hint: %+v", h)
	}
	// Newly written session must also be visible.
	if h := serveStore.S.QuoteHint("chats/persona-other-spawn-1"); h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("newly written persona-* session missing from QuoteHint: %+v", h)
	}
	// M-2 cross-prefix: agents/host-a/<humanUID> direct_human must NEVER leak to chats/persona-<humanUID>.
	if h := serveStore.S.QuoteHint("chats/persona-" + humanUID); h.SessionClass == entry.SessionDirectHuman {
		t.Fatalf("M-2: cross-prefix QuoteHint leaked direct_human from agents/* to chats/persona-*: %+v", h)
	}
	// Same-prefix lookup on agents/host-a/<humanUID> still sees its own direct_human.
	if h := serveStore.S.QuoteHint("agents/host-a/" + humanUID); h.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("same-prefix QuoteHint(agents/human) = %+v, want direct_human", h)
	}
}
