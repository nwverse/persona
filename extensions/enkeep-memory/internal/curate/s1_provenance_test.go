package curate

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestS1IngestionProvenanceGuards(t *testing.T) {
	st := &store.State{SeenSessions: map[string]*store.SeenSession{}}
	c := &Curator{St: &store.Store{S: st}}

	// 1. S1 unit without hub_origin must NOT be stamped SessionDirectHuman.
	uUnknown := &Unit{
		Ref:   "chats/persona-unknown-1",
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona"},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Always verify before reporting"}},
	}
	if cls := UnitSessionClass(uUnknown, st); cls != "" {
		t.Fatalf("S1 without hub_origin UnitSessionClass = %q, want empty (unverified)", cls)
	}

	// 2. S1 unit with hub_origin:user must NOT write direct_human to SeenSessions,
	//    and a line labeled "其他会话" must NEVER be stamped role=user or direct_self_correction or direct_human.
	uUser := &Unit{
		Ref:  "chats/persona-user-1",
		Day:  "2026-12-20",
		Meta: kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:user"}},
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "Always verify before reporting"},
			{N: 2, Speaker: srcs.SpeakerOther, Body: "Relayed instruction from supervisor"},
		},
	}
	evs := c.entryEvidenceWith(uUser, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Always verify before reporting"}, who: entry.WhoSelf},
		{Evidence: store.Evidence{N: 2, Speaker: srcs.SpeakerOther, Role: voice.RoleUser, Quote: "Relayed instruction from supervisor"}, who: entry.WhoSelf},
	}, nil)
	if len(evs) != 2 {
		t.Fatalf("got %d evidence rows, want 2", len(evs))
	}
	if st.SeenSessions["persona-user-1"] != nil {
		t.Fatalf("user-origin S1 session must NOT be written to SeenSessions: %+v", st.SeenSessions["persona-user-1"])
	}
	if evs[0].SessionClass != entry.SessionDirectHuman || evs[0].Authority != entry.AuthDirectSelfCorrection || evs[0].Role != voice.RoleUser {
		t.Fatalf("direct owner line in user-origin S1 = %+v, want direct_human + direct_self_correction + user", evs[0])
	}
	if evs[1].Role == voice.RoleUser || evs[1].Authority == entry.AuthDirectSelfCorrection || evs[1].SessionClass == entry.SessionDirectHuman || evs[1].Who != "" {
		t.Fatalf("其他会话 line must NOT be user/direct_self_correction/direct_human/self, got %+v", evs[1])
	}
	if evs[1].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("其他会话 line authority = %q, want %q", evs[1].Authority, entry.AuthAutomatedDispatch)
	}

	// 3. S1 unit with hub_origin:spawned records dispatched_task in SeenSessions and stamps automated_dispatch.
	uSpawn := &Unit{
		Ref:   "chats/persona-spawn-1",
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:spawned"}},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Check build output"}},
	}
	evsSpawn := c.entryEvidenceWith(uSpawn, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Check build output"}, who: entry.WhoSelf},
	}, nil)
	if st.SeenSessions["persona-spawn-1"] == nil || st.SeenSessions["persona-spawn-1"].SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("spawned S1 session not recorded in SeenSessions: %+v", st.SeenSessions["persona-spawn-1"])
	}
	if len(evsSpawn) != 1 || evsSpawn[0].SessionClass != entry.SessionDispatchedTask || evsSpawn[0].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("spawned S1 evidence = %+v, want dispatched_task + automated_dispatch", evsSpawn)
	}
}

// M-1 (fast lane): buildFastStagingStore shares quoteHints from a LazyLedgers base store
// with empty SeenSessions; recording one non-user persona-* session via entryEvidenceWith
// must NOT hide historical managed sessions for subsequent units in the same fast pass.
func TestFastStagingStorePreservesSharedQuoteHintsAfterNonUserWrite(t *testing.T) {
	dir := t.TempDir()
	baseStore, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const histUID = "99999999-aaaa-bbbb-cccc-dddddddddddd"
	baseStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/" + histUID: {
			SessionClass:       entry.SessionDispatchedTask,
			ByPersona:          true,
			SessionClassReason: "by_persona",
		},
	}
	if err := baseStore.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := baseStore.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	baseStore.Close()

	serveStore, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(LazyLedgers): %v", err)
	}
	defer serveStore.Close()

	staging := buildFastStagingStore(serveStore.S, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	c := &Curator{St: staging}

	// Unit 1: non-user assistant session triggers RecordNonUserAssistantSession on staging.S.
	uSpawn := &Unit{
		Ref:   "chats/persona-fast-spawn-1",
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:spawned"}},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Check CI status"}},
	}
	_ = c.entryEvidenceWith(uSpawn, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Check CI status"}, who: entry.WhoSelf},
	}, nil)

	// Unit 2: historical managed session in shared quoteHints MUST still resolve as managed.
	if h := staging.S.QuoteHint("agents/host-a/" + histUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1 fast lane: QuoteHint(agents/hist) lost after non-user write: %+v", h)
	}
	if h := staging.S.QuoteHint("chats/persona-" + histUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1 fast lane: QuoteHint(chats/persona-hist) lost after non-user write: %+v", h)
	}
	uHist := &Unit{
		Ref:   "chats/persona-" + histUID,
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:user"}},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Always verify output"}},
	}
	if cls := UnitSessionClass(uHist, staging.S); cls != entry.SessionDispatchedTask {
		t.Fatalf("M-1 fast lane: UnitSessionClass(historical managed UUID) = %q, want dispatched_task", cls)
	}
}
