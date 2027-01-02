package views

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type starHost struct{ onStore }

func (starHost) timelineHistory(context.Context) TimelineHistoryStore {
	history := "h"
	return &timelineHistoryFake{
		history: &history,
		meta: map[string]db.ConversationItemSummary{
			"segment:two:line1#0": {Seq: 1, SourceFingerprint: "segment:two:abcdef0123456789abcdef0123456789"},
			"segment:two:line2#0": {Seq: 2, SourceFingerprint: "segment:two:abcdef0123456789abcdef0123456789"},
		},
	}
}

func TestPositionalStarsStayInTheOverlayForFingerprintChecks(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	h := starHost{onStore{fakeHub: newFakeHub(), store: store}}
	c := New(h, WithTimelineHistory(h.timelineHistory))
	star := func(id, fingerprint string, seq int) saved.Star {
		return saved.Star{StarInput: saved.StarInput{
			StarSource: saved.StarSource{Machine: "server", Session: "chat", Item: id, SourceFingerprint: fingerprint},
			Seq:        seq,
		}}
	}
	stars := []saved.Star{
		star("segment:two:line1#0", "segment:two:abcdef0123456789abcdef0123456789", 1),
		star("segment:two:line2#0", "segment:two:00000000000000000000000000000000", 2),
		star("segment:two:line3#0", "", 3),
		star("segment:two:stable", "", 0),
		{StarInput: saved.StarInput{
			StarSource: saved.StarSource{Machine: "server", Session: "chat", Conversation: "agent", Item: "3#0", InputGeneration: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			Role:       "user", Seq: 3,
		}},
	}
	if err := store.PutSetting(ctx, saved.StarredKey, map[string][]saved.Star{"stars": stars}); err != nil {
		t.Fatal(err)
	}
	req := json.RawMessage(`{"session_id":"chat","user_inputs":true,"highlights":true}`)
	params, ok := ParseHighlightRequest(req)
	if !ok {
		t.Fatal("expected a highlight request")
	}
	var forwarded struct {
		Stars []string `json:"starred_item_ids"`
	}
	if err := json.Unmarshal(c.PrepareHighlightParams(ctx, "server", params, req), &forwarded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(forwarded.Stars, []string{"segment:two:stable"}) {
		t.Fatalf("forwarded %q, want only the stable ID", forwarded.Stars)
	}

	index := json.RawMessage(`{"total":3,"inputs":[
		{"id":"segment:two:line1#0","seq":1},
		{"id":"segment:two:line2#0","seq":2},
		{"id":"segment:two:line3#0","seq":3}
	]}`)
	raw := c.OverlayTimelineHighlights(ctx, "server", "chat", index)
	var got proto.UserInputIndex
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Inputs) != 3 || !slices.Equal(got.Inputs[0].Marks, []string{proto.MarkStarred}) ||
		len(got.Inputs[1].Marks) != 0 || len(got.Inputs[2].Marks) != 0 {
		t.Fatalf("only the matching fingerprint should mark a turn, got %s", raw)
	}
}

func TestOverlayTimelineHighlightsIncludeEventsAndDensityCapIsolation(t *testing.T) {
	req := json.RawMessage(`{"session_id":"chat","user_inputs":true,"highlights":true,"include_events":true}`)
	hp, ok := ParseHighlightRequest(req)
	if !ok || !hp.IncludeEvents {
		t.Fatalf("ParseHighlightRequest failed to decode include_events: ok=%v hp=%+v", ok, hp)
	}

	ctx := t.Context()
	store := &platformtest.MemStore{}
	h := starHost{onStore{fakeHub: newFakeHub(), store: store}}
	c := New(h, WithTimelineHistory(h.timelineHistory))

	// 10 owner turns (2 marked conclusion -> 10% cap allows only 1) + 40 unmarked non-user event turns.
	inputs := make([]proto.UserInputPosition, 0, 50)
	seq := 1
	for i := 0; i < 10; i++ {
		pos := proto.UserInputPosition{ID: "u-" + string(rune('a'+i)), Seq: seq}
		if i == 2 || i == 7 {
			pos.Marks = []string{proto.MarkConclusion}
		}
		inputs = append(inputs, pos)
		seq += 2
	}
	for i := 0; i < 40; i++ {
		inputs = append(inputs, proto.UserInputPosition{
			ID:     "ev-" + string(rune('A'+(i%26))) + string(rune('0'+(i/26))),
			Seq:    seq,
			Origin: proto.OriginScheduledTask,
		})
		seq += 2
	}
	rawIndex, err := json.Marshal(proto.UserInputIndex{Total: len(inputs), Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}

	// Default includeEvents=false drops all 40 unmarked origin turns and enforces the 10% cap (1 conclusion).
	defaultRaw := c.OverlayTimelineHighlights(ctx, "server", "chat", rawIndex)
	var defaultGot proto.UserInputIndex
	if err := json.Unmarshal(defaultRaw, &defaultGot); err != nil {
		t.Fatal(err)
	}
	if defaultGot.Total != 10 || len(defaultGot.Inputs) != 10 {
		t.Fatalf("default overlay kept unmarked origin turns: total=%d", defaultGot.Total)
	}

	// includeEvents=true preserves all 40 unmarked origin turns, while baseTurns stays 10 (still max 1 conclusion).
	eventsRaw := c.OverlayTimelineHighlightsWithEvents(ctx, "server", "chat", rawIndex, true)
	var eventsGot proto.UserInputIndex
	if err := json.Unmarshal(eventsRaw, &eventsGot); err != nil {
		t.Fatal(err)
	}
	if eventsGot.Total != 50 || len(eventsGot.Inputs) != 50 {
		t.Fatalf("include_events overlay dropped unmarked origin turns: total=%d", eventsGot.Total)
	}
	conclusions := 0
	for _, pos := range eventsGot.Inputs {
		if slices.Contains(pos.Marks, proto.MarkConclusion) {
			conclusions++
		}
	}
	if conclusions != 1 {
		t.Fatalf("unmarked origin turns inflated density cap: got %d conclusions, want 1", conclusions)
	}

	// Owner-turn-free conversation: default CapTimelineImportanceDensity preserves legacy
	// baseTurns = len(inputs) fallback (20 turns -> cap 2), whereas include_events=true
	// counts only marked turns in the baseTurns == 0 fallback (2 marked -> cap 1).
	makeOriginOnly := func() []proto.UserInputPosition {
		out := make([]proto.UserInputPosition, 20)
		for i := range out {
			out[i] = proto.UserInputPosition{
				ID:     "o-" + string(rune('a'+i)),
				Seq:    i*2 + 1,
				Origin: proto.OriginScheduledTask,
			}
		}
		out[0].Marks = []string{proto.MarkConclusion}
		out[1].Marks = []string{proto.MarkConclusion}
		return out
	}
	legacyInputs := makeOriginOnly()
	CapTimelineImportanceDensity(legacyInputs, nil)
	if !slices.Contains(legacyInputs[0].Marks, proto.MarkConclusion) || !slices.Contains(legacyInputs[1].Marks, proto.MarkConclusion) {
		t.Fatalf("default CapTimelineImportanceDensity altered owner-turn-free fallback: %+v", legacyInputs[:2])
	}
	eventsOnlyRaw, err := json.Marshal(proto.UserInputIndex{Total: 20, Inputs: makeOriginOnly()})
	if err != nil {
		t.Fatal(err)
	}
	eventsOnlyOut := c.OverlayTimelineHighlightsWithEvents(ctx, "server", "chat", eventsOnlyRaw, true)
	var eventsOnlyGot proto.UserInputIndex
	if err := json.Unmarshal(eventsOnlyOut, &eventsOnlyGot); err != nil {
		t.Fatal(err)
	}
	eventsOnlyConclusions := 0
	for _, pos := range eventsOnlyGot.Inputs {
		if slices.Contains(pos.Marks, proto.MarkConclusion) {
			eventsOnlyConclusions++
		}
	}
	if eventsOnlyConclusions != 1 {
		t.Fatalf("include_events owner-turn-free fallback should cap at 1 conclusion, got %d", eventsOnlyConclusions)
	}
}
