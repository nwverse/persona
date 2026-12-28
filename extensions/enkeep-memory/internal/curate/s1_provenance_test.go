package curate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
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

type feishuTopicStubKB struct{}

func (feishuTopicStubKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (feishuTopicStubKB) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (feishuTopicStubKB) Get(context.Context, string, string) (wire.KBDetail, error) {
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (feishuTopicStubKB) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}
func (feishuTopicStubKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (feishuTopicStubKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{}, nil
}

type feishuTopicStubReader struct {
	convs []convsrc.Conversation
	msgs  map[string][]convsrc.Turn
}

func (r feishuTopicStubReader) Conversations(context.Context, time.Time, time.Time) ([]convsrc.Conversation, error) {
	return r.convs, nil
}
func (r feishuTopicStubReader) Messages(_ context.Context, id string, since, until time.Time) ([]convsrc.Turn, error) {
	var out []convsrc.Turn
	for _, t := range r.msgs[id] {
		if !t.At.Before(since) && t.At.Before(until) {
			out = append(out, t)
		}
	}
	return out, nil
}

// End-to-end regression: another human speaking in a Feishu topic (origin=channel_human,
// sender_kind=human) across multiple days must NEVER count toward the 2-day direct-owner
// standing threshold, even when combined with 1 genuine owner day. Reverting isDirectOwnerTurn
// to accept channel_human makes this test fail because the rule enters standing with 3 days.
func TestFeishuTopicOtherSpeakerChannelHumanNotCountedInOwnerDays(t *testing.T) {
	memsrc.ClearPagePoolCache()
	day1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	day3 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	reader := feishuTopicStubReader{
		convs: []convsrc.Conversation{
			{ID: "feishu-topic-1", Title: "Feishu Topic", Origin: "channel", Updated: day3},
		},
		msgs: map[string][]convsrc.Turn{
			"feishu-topic-1": {
				{At: day1, User: true, Text: "Keep deployment logs concise.", Origin: "channel_human", SenderKind: "human"},
				{At: day2, User: true, Text: "Keep deployment logs concise.", Origin: "channel_human", SenderKind: "human"},
				{At: day3, User: true, Text: "Keep deployment logs concise.", Origin: "human_direct", SenderKind: "human"},
			},
		},
	}
	src := convsrc.With(feishuTopicStubKB{}, reader, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, day1.Add(-time.Hour), day3.Add(24*time.Hour)); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	st := &store.State{
		Entries:      map[string]*entry.Entry{},
		SeenSessions: map[string]*store.SeenSession{},
		ActiveDays:   []string{"2026-12-22"},
	}
	c := &Curator{St: &store.Store{S: st}}

	var collected []entry.Evidence
	for _, day := range []string{"2026-12-20", "2026-12-21", "2026-12-22"} {
		res, err := src.Day(ctx, convsrc.Prefix+"feishu-topic-1", day)
		if err != nil || len(res.Messages) != 1 {
			t.Fatalf("Day(%s) = %+v (err=%v)", day, res, err)
		}
		line := voice.Relabel(norm.Parse(res.Messages[0].N, res.Messages[0].Text))
		u := &Unit{
			Ref:   "chats/" + convsrc.Prefix + "feishu-topic-1",
			Day:   day,
			Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:channel"}},
			Lines: []norm.Line{line},
		}
		evs := c.entryEvidenceWith(u, nil, nil, true, []obsEvidence{
			{Evidence: store.Evidence{N: line.N, Speaker: line.Speaker, Role: voice.RoleUser, Quote: line.Body}, who: entry.WhoSelf},
		}, nil)
		collected = append(collected, evs...)
	}

	if len(collected) != 3 {
		t.Fatalf("collected %d evidence rows, want 3", len(collected))
	}
	// Days 1 & 2 (channel_human) must NOT be user/direct_human/direct_self_correction.
	for i := 0; i < 2; i++ {
		if collected[i].Role == voice.RoleUser || collected[i].SessionClass == entry.SessionDirectHuman || collected[i].Authority == entry.AuthDirectSelfCorrection {
			t.Errorf("Feishu channel_human day %d misattributed as direct owner: %+v", i+1, collected[i])
		}
	}
	// Day 3 (human_direct) IS direct owner.
	if collected[2].Role != voice.RoleUser || collected[2].SessionClass != entry.SessionDirectHuman || collected[2].Authority != entry.AuthDirectSelfCorrection {
		t.Errorf("human_direct day 3 lost direct-owner attribution: %+v", collected[2])
	}

	// Compile standing under nucleus4k: 1 direct-owner day + 2 channel_human days must NOT enter standing.
	st.Entries["i-feishu-topic"] = &entry.Entry{
		ID:       "i-feishu-topic",
		Facet:    entry.Interaction,
		Status:   entry.Stable,
		Last:     "2026-12-22",
		Text:     "Keep deployment logs concise.",
		Evidence: collected,
	}
	items := []entry.ResidentLedgerItem{
		{
			ID:             "lr-feishu-channel-human",
			Kind:           entry.LedgerKindRule,
			Status:         entry.LedgerStatusHard,
			Origin:         "extracted",
			ConfirmedBy:    "evidence_auto",
			HardReason:     "violation_promoted",
			Scope:          "global",
			CoveredIDs:     []string{"i-feishu-topic"},
			Text:           "Keep deployment logs concise.",
			EvidenceCount:  6,
			ViolationCount: 5,
			LastEvidenceAt: "2026-12-22",
		},
	}
	chosen, _ := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: items}}, memsrc.Nucleus4KContentBudgetBytes, memsrc.CompileOptions{
		AsOfDay:         "2026-12-26",
		StandingProfile: memsrc.StandingProfileNucleus4K,
		UnifiedLine:     true,
	})
	for _, it := range chosen {
		if it.ID == "lr-feishu-channel-human" {
			t.Fatalf("Feishu topic channel_human speaker days leaked into standing: %+v", it)
		}
	}
}
