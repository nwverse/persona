package tonecards_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func intp(n int) *int { return &n }

func ownerDraft() assistantwire.ToneCardDraft {
	return assistantwire.ToneCardDraft{Name: "Briefly", Rules: "Key points only; a full write-up only when a report is asked for.",
		Examples: []assistantwire.ToneExample{{Lang: assistantwire.ToneLangEN, Text: "Done. Two things left."}},
		Source:   assistantwire.ToneCardSourceHandWritten, DefaultUse: assistantwire.ToneDefaultUseOwner}
}

func casualDraft() assistantwire.ToneCardDraft {
	return assistantwire.ToneCardDraft{Name: "my tone – casual", Rules: "Relaxed and short, correct capitalization.",
		Source: assistantwire.ToneCardSourceFromHistory, DefaultUse: assistantwire.ToneDefaultUseOutwardCasual}
}

func formalDraft() assistantwire.ToneCardDraft {
	return assistantwire.ToneCardDraft{Name: "my tone – formal", Rules: "Conclusion first, then bullet points.",
		Source: assistantwire.ToneCardSourceFromHistory, DefaultUse: assistantwire.ToneDefaultUseOutwardFormal}
}

// commit plans p and commits it at once, as the owner allowing the card would.
func commit(t *testing.T, c *tonecards.Component, by string, p assistantwire.ToneProposal) assistantwire.ToneSet {
	t.Helper()
	ask, err := c.Plan(t.Context(), by, p)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	set, err := c.Commit(t.Context(), ask)
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return set
}

func code(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func cardNamed(t *testing.T, set assistantwire.ToneSet, name string) assistantwire.ToneCard {
	t.Helper()
	for _, c := range set.Cards {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no card %q in %+v", name, set.Cards)
	return assistantwire.ToneCard{}
}

var (
	ownerPlace    = assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceMainChat, Audience: assistantwire.ToneAudienceOwner}
	familiarPlace = assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceInboxDraft, Audience: assistantwire.ToneAudienceContact,
		Signals: assistantwire.ToneSignals{Chat: assistantwire.ToneChatDirect, Members: intp(2), OwnerDays: intp(6), Reach: assistantwire.ToneReachInternal}}
	bigGroupPlace = assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceChannelReply, Audience: assistantwire.ToneAudienceGroup,
		Signals: assistantwire.ToneSignals{Chat: assistantwire.ToneChatGroup, Members: intp(40), OwnerDays: intp(20), Reach: assistantwire.ToneReachInternal}}
	agentPlace = assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceMainChat, Audience: assistantwire.ToneAudienceAgent}
)

// With no card stored every place resolves to none with an empty block, and nothing else changes.
func TestNoCardsResolvesNone(t *testing.T) {
	h := newHost(&memSets{})
	h.name = "Juniper"
	c := tonecards.New(h)
	for _, place := range []assistantwire.TonePlace{ownerPlace, familiarPlace, bigGroupPlace, agentPlace} {
		res := c.Resolve(t.Context(), place)
		if res.Level != assistantwire.ToneLevelNone || res.Card != nil || res.Block != "" {
			t.Fatalf("Resolve(%+v) = %+v, want none", place, res)
		}
		if res.AssistantName != "Juniper" {
			t.Fatalf("AssistantName = %q, want the Host's", res.AssistantName)
		}
	}
	if c.HasCards(t.Context()) || c.Revision(t.Context()) != 0 {
		t.Fatal("an empty store has cards or a revision")
	}
	// Without a database nothing resolves and nothing saves.
	bare := tonecards.New(newHost(nil))
	if res := bare.Resolve(t.Context(), ownerPlace); res.Level != assistantwire.ToneLevelNone {
		t.Fatalf("Resolve without a store = %+v", res)
	}
	if _, err := bare.Plan(t.Context(), "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft()}}); err == nil {
		t.Fatal("Plan without a store succeeded")
	}
}

// The first save that starts with no bindings and brings none binds each card by its default use: the owner's card
// where the owner reads, the casual register in the familiar setting, the formal one in large groups and public or
// professional settings, and no card for Agents.
func TestFirstSaveMakesTheDefaultBindings(t *testing.T) {
	h := newHost(&memSets{})
	c := tonecards.New(h)
	set := commit(t, c, "persona.example", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft(), casualDraft(), formalDraft()}})
	if set.Revision != 1 || len(set.Bindings) == 0 {
		t.Fatalf("first save = %+v, want revision 1 with default bindings", set)
	}
	id := regexp.MustCompile(`^tc_[0-9a-f]{16}$`)
	for _, card := range set.Cards {
		if !id.MatchString(string(card.ID)) || card.Version != 1 {
			t.Fatalf("new card %+v: want a tc_ id and version 1", card)
		}
	}
	for _, tc := range []struct {
		place   assistantwire.TonePlace
		card    string
		setting assistantwire.ToneSetting
	}{
		{ownerPlace, "Briefly", ""},
		{familiarPlace, "my tone – casual", assistantwire.ToneSettingFamiliar},
		{bigGroupPlace, "my tone – formal", assistantwire.ToneSettingLargeGroup},
		{assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceChannelReply, Audience: assistantwire.ToneAudienceGroup,
			Signals: assistantwire.ToneSignals{Chat: assistantwire.ToneChatAnnouncement}}, "my tone – formal", assistantwire.ToneSettingPublicProfessional},
		// A missing signal never makes a setting casual.
		{assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceInboxDraft, Audience: assistantwire.ToneAudienceContact,
			Signals: assistantwire.ToneSignals{Chat: assistantwire.ToneChatDirect}}, "my tone – formal", assistantwire.ToneSettingLargeGroup},
	} {
		res := c.Resolve(t.Context(), tc.place)
		if res.Card == nil || res.Card.Name != tc.card || res.Setting != tc.setting {
			t.Fatalf("Resolve(%+v) = %+v, want card %q in setting %q", tc.place, res, tc.card, tc.setting)
		}
		if !strings.Contains(res.Block, `<tone-card name="`) || !strings.Contains(res.Block, res.Card.Rules) {
			t.Fatalf("block = %q, want the card inside the guardrail", res.Block)
		}
	}
	if res := c.Resolve(t.Context(), agentPlace); res.Card != nil || res.Block != "" {
		t.Fatalf("an Agent got a card: %+v", res)
	}
	if len(h.changed) != 1 || h.changed[0] != 1 {
		t.Fatalf("Host.Changed = %v, want [1]", h.changed)
	}
	// The owner clears every binding of the cards they keep: a later edit does not bring the defaults back.
	cleared := commit(t, c, "persona.example", assistantwire.ToneProposal{Base: set.Revision, Bindings: &assistantwire.ToneBindingsChange{}})
	edited := ownerDraft()
	edited.ID, edited.Rules = set.Cards[slices.IndexFunc(set.Cards, func(c assistantwire.ToneCard) bool { return c.Name == "Briefly" })].ID, "Even shorter."
	if again := commit(t, c, "persona.example", assistantwire.ToneProposal{Base: cleared.Revision,
		Cards: []assistantwire.ToneCardDraft{edited}}); len(again.Bindings) != 0 {
		t.Fatalf("defaults came back after the owner cleared them: %+v", again.Bindings)
	}
}

// The owner's card in the main chat names the assistant and the owner, speaks in the place's language with that
// language's examples only, and says it covers notifications when the push surface resolves to the same card.
func TestResolveRendersTheBlockInTheLanguage(t *testing.T) {
	h := newHost(&memSets{})
	h.name = "Juniper"
	c := tonecards.New(h)
	draft := ownerDraft()
	draft.Examples = append(draft.Examples, assistantwire.ToneExample{Lang: assistantwire.ToneLangJA, Text: "完了。残りは二つ。"})
	commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{draft}})
	en := c.Resolve(t.Context(), ownerPlace)
	if !strings.Contains(en.Block, "Juniper") || !strings.Contains(en.Block, "Alex") || !strings.Contains(en.Block, "Done. Two things left.") ||
		strings.Contains(en.Block, "完了") || !strings.Contains(en.Block, "notification") {
		t.Fatalf("en block = %q", en.Block)
	}
	place := ownerPlace
	place.Lang = assistantwire.ToneLangJA
	ja := c.Resolve(t.Context(), place)
	if !strings.Contains(ja.Block, "完了。残りは二つ。") || strings.Contains(ja.Block, "Done.") {
		t.Fatalf("ja block = %q", ja.Block)
	}
}

// A changed card takes its next version, an unchanged one keeps its version, and a proposal that changes nothing is
// refused.
func TestVersionsFollowContent(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	set := commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft(), casualDraft()}})
	owner, casual := cardNamed(t, set, "Briefly"), cardNamed(t, set, "my tone – casual")
	changed := ownerDraft()
	changed.ID, changed.Rules = owner.ID, "Even shorter."
	same := casualDraft()
	same.ID = casual.ID
	set = commit(t, c, "", assistantwire.ToneProposal{Base: 1, Cards: []assistantwire.ToneCardDraft{changed, same}})
	if v := cardNamed(t, set, "Briefly").Version; v != 2 {
		t.Fatalf("changed card version = %d, want 2", v)
	}
	if v := cardNamed(t, set, "my tone – casual").Version; v != 1 {
		t.Fatalf("unchanged card version = %d, want 1", v)
	}
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 2, Cards: []assistantwire.ToneCardDraft{same}}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("a proposal that changes nothing: %v, want tone_invalid", err)
	}
	unknown := ownerDraft()
	unknown.ID = "tc_00000000000000ff"
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 2, Cards: []assistantwire.ToneCardDraft{unknown}}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("changing an unknown card: %v, want tone_invalid", err)
	}
}

// Retiring a card removes it and, when the proposal keeps the bindings, the bindings that named it.
func TestRetireDropsItsBindings(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	set := commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft(), casualDraft()}})
	casual := cardNamed(t, set, "my tone – casual")
	set = commit(t, c, "", assistantwire.ToneProposal{Base: 1, Retire: []assistantwire.ToneCardID{casual.ID}})
	for _, b := range set.Bindings {
		if b.Card == casual.ID {
			t.Fatalf("binding %+v still names the retired card", b)
		}
	}
	if res := c.Resolve(t.Context(), familiarPlace); res.Card != nil {
		t.Fatalf("the retired card still speaks: %+v", res)
	}
	if res := c.Resolve(t.Context(), ownerPlace); res.Card == nil || res.Card.Name != "Briefly" {
		t.Fatalf("the owner's card is gone: %+v", res)
	}
}

// A rollback makes a new revision equal to the earlier one; versions never go back: a card whose content differs from
// now takes the version after its last one, retired cards included, and one whose content is unchanged keeps its own.
func TestRollbackMakesANewRevision(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	set := commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft(), casualDraft()}})
	owner, casual := cardNamed(t, set, "Briefly"), cardNamed(t, set, "my tone – casual")
	changed := casualDraft()
	changed.ID, changed.Rules = casual.ID, "Very relaxed."
	commit(t, c, "", assistantwire.ToneProposal{Base: 1, Cards: []assistantwire.ToneCardDraft{changed}}) // casual v2
	commit(t, c, "", assistantwire.ToneProposal{Base: 2, Retire: []assistantwire.ToneCardID{casual.ID}}) // casual gone
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 3, RollbackTo: 1, Reason: "back", Cards: []assistantwire.ToneCardDraft{ownerDraft()}}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("a rollback with other changes: %v, want tone_invalid", err)
	}
	set = commit(t, c, "", assistantwire.ToneProposal{Base: 3, RollbackTo: 1})
	if set.Revision != 4 {
		t.Fatalf("rollback revision = %d, want 4", set.Revision)
	}
	back := cardNamed(t, set, "my tone – casual")
	if back.ID != casual.ID || back.Rules != casual.Rules || back.Version != 3 {
		t.Fatalf("restored card = %+v, want %s with the first rules at version 3", back, casual.ID)
	}
	if o := cardNamed(t, set, "Briefly"); o.Version != owner.Version {
		t.Fatalf("unchanged card version = %d, want %d", o.Version, owner.Version)
	}
	if res := c.Resolve(t.Context(), familiarPlace); res.Card == nil || res.Card.Version != 3 {
		t.Fatalf("after the rollback the familiar setting resolves to %+v", res)
	}
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 4, RollbackTo: 4}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("a rollback to the current revision: %v, want tone_invalid", err)
	}
}

// A proposal on a stale base, and a planned change someone else saved before, are tone_conflict; so are two
// bindings at one level that could match one place.
func TestStaleBaseAndConflictsAreRefused(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	first, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft()}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{casualDraft()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commit(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commit(t.Context(), second); code(err) != assistantwire.CodeToneConflict {
		t.Fatalf("committing on a stale base: %v, want tone_conflict", err)
	}
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 0, Cards: []assistantwire.ToneCardDraft{casualDraft()}}); code(err) != assistantwire.CodeToneConflict {
		t.Fatalf("planning on a stale base: %v, want tone_conflict", err)
	}
	set, _ := c.Current(t.Context(), 0)
	card := set.Cards[0].ID
	overlapping := &assistantwire.ToneBindingsChange{Bindings: []assistantwire.ToneBinding{
		{Surface: assistantwire.ToneSurfaceInboxDraft, Card: card},
		{Surface: assistantwire.ToneSurfaceInboxDraft, Audience: assistantwire.ToneAudienceContact},
	}}
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 1, Bindings: overlapping}); code(err) != assistantwire.CodeToneConflict {
		t.Fatalf("two surface-level bindings that meet: %v, want tone_conflict", err)
	}
	dangling := &assistantwire.ToneBindingsChange{Bindings: []assistantwire.ToneBinding{{Audience: assistantwire.ToneAudienceOwner, Card: "tc_00000000000000ff"}}}
	if _, err := c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 1, Bindings: dangling}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("a binding to no card: %v, want tone_invalid", err)
	}
}

// H4: a commit refreshes the cached set at once, so the next resolution speaks with the new card; a save another
// process made arrives once the cache is a minute old.
func TestCommitRefreshesTheCache(t *testing.T) {
	store := &memSets{}
	h := newHost(store)
	c := tonecards.New(h)
	set := commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{ownerDraft()}})
	if res := c.Resolve(t.Context(), ownerPlace); res.Card == nil || res.Card.Version != 1 {
		t.Fatalf("after the first commit: %+v", res)
	}
	changed := ownerDraft()
	changed.ID, changed.Rules = set.Cards[0].ID, "One line answers."
	commit(t, c, "", assistantwire.ToneProposal{Base: 1, Cards: []assistantwire.ToneCardDraft{changed}})
	if res := c.Resolve(t.Context(), ownerPlace); res.Card == nil || res.Card.Version != 2 || !strings.Contains(res.Block, "One line answers.") {
		t.Fatalf("right after the second commit: %+v", res)
	}
	// Another process saves revision 3 straight into the store.
	other := tonecards.New(newHost(store))
	changed.Rules = "Bullet points."
	commit(t, other, "", assistantwire.ToneProposal{Base: 2, Cards: []assistantwire.ToneCardDraft{changed}})
	if res := c.Resolve(t.Context(), ownerPlace); res.Card.Version != 2 {
		t.Fatalf("a fresh cache read the store again: %+v", res)
	}
	h.advance(2 * time.Minute)
	if res := c.Resolve(t.Context(), ownerPlace); res.Card.Version != 3 {
		t.Fatalf("a stale cache kept revision 2: %+v", res)
	}
}

// The owner's card names the extension, the reason, the cards added, changed and removed with their versions, and the
// bindings changed in plain words, in each language; Outward tells a change that reaches what is written as the owner.
func TestSummaryAndOutward(t *testing.T) {
	h := newHost(&memSets{})
	c := tonecards.New(h)
	ask, err := c.Plan(t.Context(), "persona.example", assistantwire.ToneProposal{Reason: "Learned from your chats.",
		Cards: []assistantwire.ToneCardDraft{ownerDraft(), casualDraft(), formalDraft()}})
	if err != nil {
		t.Fatal(err)
	}
	en := ask.Summary(i18n.En)
	for _, want := range []string{"persona.example asks to change your tone cards.", "Why: Learned from your chats.",
		"New card “my tone – casual” (version 1)", "It says: Relaxed and short", "Use “my tone – formal” for large groups",
		"Use “Briefly” for what you read", "Use no card for messages to Agents"} {
		if !strings.Contains(en, want) {
			t.Fatalf("en summary lacks %q:\n%s", want, en)
		}
	}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		s := ask.Summary(l)
		if !strings.Contains(s, "persona.example") || !strings.Contains(s, "my tone – casual") || strings.Contains(s, "assistant-tone.") {
			t.Fatalf("%s summary:\n%s", l, s)
		}
	}
	if !ask.Outward() {
		t.Fatal("binding outward registers is not Outward")
	}
	if _, err := c.Commit(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	set, _ := c.Current(t.Context(), 0)
	owner := cardNamed(t, set, "Briefly")
	changed := ownerDraft()
	changed.ID, changed.Rules = owner.ID, "Shorter."
	ask, err = c.Plan(t.Context(), "", assistantwire.ToneProposal{Base: 1, Cards: []assistantwire.ToneCardDraft{changed}})
	if err != nil {
		t.Fatal(err)
	}
	if ask.Outward() {
		t.Fatal("a change to the owner's own card is Outward")
	}
	if s := ask.Summary(i18n.En); !strings.HasPrefix(s, "Change your tone cards.") || !strings.Contains(s, "Changed card “Briefly” (version 1 → 2)") {
		t.Fatalf("owner summary:\n%s", s)
	}
}

// An Ask that went through JSON (a card persisted across a restart) commits what it showed.
func TestAskSurvivesJSON(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	ask, err := c.Plan(t.Context(), "persona.example", assistantwire.ToneProposal{Conversation: "lark:oc_example", Cards: []assistantwire.ToneCardDraft{ownerDraft()}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	var back tonecards.Ask
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Summary(i18n.En) != ask.Summary(i18n.En) || back.By() != "persona.example" || back.Conversation() != "lark:oc_example" || back.Base() != 0 {
		t.Fatalf("the Ask changed through JSON: %s", b)
	}
	set, err := c.Commit(t.Context(), back)
	if err != nil {
		t.Fatal(err)
	}
	if set.Cards[0].ID != ask.Next().Cards[0].ID {
		t.Fatal("the commit saved another card than the one shown")
	}
	if _, err := c.Commit(t.Context(), tonecards.Ask{}); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("committing the zero Ask: %v, want tone_invalid", err)
	}
}

// The style.* calls decode strictly, propose through the owner's card, and leave every other method alone.
func TestRequest(t *testing.T) {
	h := newHost(&memSets{})
	c := tonecards.New(h)
	ctx := assistantwire.WithToneCaller(context.Background(), "persona.example")
	call := func(method, params string) (any, bool, error) {
		return c.Request(ctx, method, json.RawMessage(params))
	}
	if _, ok, _ := call("assistant.rulebooks.list", `{}`); ok {
		t.Fatal("another method was answered")
	}
	out, ok, err := call(assistantwire.MethodStylePropose, `{"base":0,"cards":[{"name":"Briefly","rules":"Short.","source":"hand_written","default_use":"owner"}]}`)
	if !ok || err != nil {
		t.Fatalf("style.propose: %v", err)
	}
	if st := out.(assistantwire.ToneProposalStatus); st.State != assistantwire.ToneProposalPending || st.Approval == "" {
		t.Fatalf("style.propose = %+v, want pending with an approval id", st)
	}
	if len(h.asks) != 1 || h.asks[0].By() != "persona.example" || c.Revision(t.Context()) != 0 {
		t.Fatalf("the proposal was not asked of the owner alone: %d asks, revision %d", len(h.asks), c.Revision(t.Context()))
	}
	if _, err := c.Commit(t.Context(), h.asks[0]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := call(assistantwire.MethodStylePropose, `{"base":0,"bogus":1}`); code(err) != "invalid_params" {
		t.Fatalf("an unknown field: %v, want invalid_params", err)
	}
	out, _, err = call(assistantwire.MethodStyleResolve, `{"surface":"inbox_draft","audience":"group","signals":{"chat":"group","members":11,"owner_days":9,"reach":"internal"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if res := out.(assistantwire.ToneResolution); res.Setting != assistantwire.ToneSettingLargeGroup || res.Speaker != assistantwire.ToneSpeakerAsOwner {
		t.Fatalf("style.resolve = %+v, want large_group as the owner", res)
	}
	if _, _, err := call(assistantwire.MethodStyleResolve, `{"surface":"supervision"}`); code(err) != assistantwire.CodeToneInvalid {
		t.Fatalf("an unknown surface: %v, want tone_invalid", err)
	}
	out, _, err = call(assistantwire.MethodStyleCurrent, `{}`)
	if err != nil || out.(assistantwire.ToneSet).Revision != 1 {
		t.Fatalf("style.current = %+v, %v", out, err)
	}
	if _, _, err := call(assistantwire.MethodStyleCurrent, `{"revision":7}`); code(err) != "not_found" {
		t.Fatalf("style.current of no revision: %v, want not_found", err)
	}
	out, _, err = call(assistantwire.MethodStyleProposal, `{"approval_id":"ix_tone_proposal_test"}`)
	if err != nil || out.(assistantwire.ToneProposalStatus).State != assistantwire.ToneProposalApplied {
		t.Fatalf("style.proposal = %+v, %v", out, err)
	}
}

// GET /api/v1/style/resolve reads the place and its signals from the query and answers the resolution, with the
// derived setting; a parameter it does not know is a 400 tone_invalid.
func TestServeResolve(t *testing.T) {
	c := tonecards.New(newHost(&memSets{}))
	commit(t, c, "", assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{casualDraft(), formalDraft()}})
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c.ServeResolve(w, httptest.NewRequest(http.MethodGet, "/api/v1/style/resolve?"+query, nil))
		return w
	}
	w := get("surface=inbox_draft&audience=contact&chat=direct&members=2&owner_days=3&reach=internal&lang=en")
	var res assistantwire.ToneResolution
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil {
		t.Fatalf("GET = %d %s", w.Code, w.Body)
	}
	if res.Setting != assistantwire.ToneSettingFamiliar || res.Card == nil || res.Card.Name != "my tone – casual" || res.Block == "" {
		t.Fatalf("resolution = %+v, want the casual card in the familiar setting", res)
	}
	for _, q := range []string{"surface=inbox_draft&bogus=1", "surface=inbox_draft&members=-1", "audience=group", "surface=voice&surface=push"} {
		if w := get(q); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), assistantwire.CodeToneInvalid) {
			t.Fatalf("GET ?%s = %d %s, want 400 tone_invalid", q, w.Code, w.Body)
		}
	}
}
