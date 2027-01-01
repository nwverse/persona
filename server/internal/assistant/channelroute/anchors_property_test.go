package channelroute

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestAnchorsWithInvalidInputsAndDuplicates(t *testing.T) {
	valid := assistantwire.ChannelAnchor{
		Contribution: "chat",
		ChatID:       "group-1",
		TopicID:      "topic-1",
		ReplyTo:      "msg-1",
		Sequence:     1,
	}

	t.Run("invalid arguments are no-ops on nil and non-nil maps", func(t *testing.T) {
		base := channel.Anchors(nil).With("m1", "s1", valid)
		invalids := []struct {
			name    string
			machine string
			session string
			anchor  assistantwire.ChannelAnchor
		}{
			{"empty machine", "", "s1", valid},
			{"empty session", "m1", "", valid},
			{"empty contribution", "m1", "s1", assistantwire.ChannelAnchor{ReplyTo: "r", Sequence: 2}},
			{"empty reply_to", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", Sequence: 2}},
			{"zero sequence", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", ReplyTo: "r", Sequence: 0}},
			{"negative sequence", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", ReplyTo: "r", Sequence: -7}},
		}
		for _, tc := range invalids {
			if got := channel.Anchors(nil).With(tc.machine, tc.session, tc.anchor); got != nil {
				t.Errorf("%s on nil returned non-nil: %+v", tc.name, got)
			}
			if got := base.With(tc.machine, tc.session, tc.anchor); !reflect.DeepEqual(got, base) {
				t.Errorf("%s mutated base: got %+v, want %+v", tc.name, got, base)
			}
		}
	})

	t.Run("duplicate sequence in latest or previous does not flip Shared", func(t *testing.T) {
		a1 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", TopicID: "t1", ReplyTo: "r1", Sequence: 1}
		a2 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", TopicID: "t1", ReplyTo: "r2", Sequence: 2}
		saved := channel.Anchors(nil).With("m", "s", a1).With("m", "s", a2)

		// Duplicate sequence against latest (even with a different destination) must be ignored.
		dupLatestSeq := assistantwire.ChannelAnchor{Contribution: "other", ChatID: "g2", ReplyTo: "r9", Sequence: 2}
		if got := saved.With("m", "s", dupLatestSeq); !reflect.DeepEqual(got, saved) {
			t.Fatalf("duplicate latest sequence altered anchors: %+v", got)
		}
		// Duplicate (Contribution, ReplyTo) against latest with a different sequence must be ignored.
		dupLatestPair := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g2", ReplyTo: "r2", Sequence: 99}
		if got := saved.With("m", "s", dupLatestPair); !reflect.DeepEqual(got, saved) {
			t.Fatalf("duplicate latest (contribution, reply_to) altered anchors: %+v", got)
		}
		// Duplicate sequence against an entry in Previous (with different destination) must not mark Shared.
		dupPrevSeq := assistantwire.ChannelAnchor{Contribution: "other", ChatID: "g2", ReplyTo: "r8", Sequence: 1}
		after := saved.With("m", "s", dupPrevSeq)
		if !reflect.DeepEqual(after, saved) {
			t.Fatalf("duplicate previous sequence altered anchors: %+v", after)
		}
		if latest, ok := after.Resolve("m", "s", ""); !ok || latest != a2 {
			t.Fatalf("implicit Resolve failed after ignored duplicate: got %+v ok=%v", latest, ok)
		}
	})
}

func TestAnchorsKeyAndIDDelimiterIsolation(t *testing.T) {
	a1 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", ReplyTo: "m1", Sequence: 1}
	a2 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g2", ReplyTo: "m2", Sequence: 1}
	a3 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g3", ReplyTo: "m3", Sequence: 1}

	anchors := channel.Anchors(nil).
		With("a/b", "c", a1).
		With("a", "b/c", a2).
		With("a%2Fb", "c", a3)

	for _, tc := range []struct {
		m, s string
		want assistantwire.ChannelAnchor
	}{
		{"a/b", "c", a1},
		{"a", "b/c", a2},
		{"a%2Fb", "c", a3},
	} {
		got, ok := anchors.Resolve(tc.m, tc.s, "")
		if !ok || got != tc.want {
			t.Fatalf("Resolve(%q, %q) = (%+v, %v), want %+v", tc.m, tc.s, got, ok, tc.want)
		}
	}

	if channel.AnchorID("a:b", "c") == channel.AnchorID("a", "b:c") {
		t.Fatal("channel.AnchorID collided across colon boundary")
	}
	if channel.AnchorID(`a"b`, "c") == channel.AnchorID("a", `b"c`) {
		t.Fatal("channel.AnchorID collided across quote boundary")
	}
}

func TestAnchorsWithoutBoundariesAndNilSafe(t *testing.T) {
	if got := channel.Anchors(nil).Without("chat"); got != nil {
		t.Fatalf("nil.Without returned %+v, want nil", got)
	}
	if _, ok := channel.Anchors(nil).Lookup("m", "s"); ok {
		t.Fatal("nil.Lookup must fail")
	}
	if _, ok := channel.Anchors(nil).Lookup("", "s"); ok {
		t.Fatal("empty machine Lookup must fail")
	}
	if _, ok := channel.Anchors(nil).Lookup("m", ""); ok {
		t.Fatal("empty session Lookup must fail")
	}

	// Removing an absent contribution must leave an existing conversation untouched.
	a1 := assistantwire.ChannelAnchor{Contribution: "c1", ChatID: "g1", ReplyTo: "r1", Sequence: 1}
	a2 := assistantwire.ChannelAnchor{Contribution: "c2", ChatID: "g2", ReplyTo: "r2", Sequence: 2}
	saved := channel.Anchors(nil).With("m", "s", a1).With("m", "s", a2)
	unchanged := saved.Without("c3")
	if !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("Without(absent) altered anchors: %+v", unchanged)
	}
	// Removing latest contribution promotes highest remaining Previous anchor and clears Shared.
	promoted := saved.Without("c2")
	if got, ok := promoted.Resolve("m", "s", ""); !ok || got != a1 {
		t.Fatalf("Without(latest) did not promote remaining single anchor: %+v ok=%v", got, ok)
	}
	// Removing the sole remaining contribution deletes the conversation key completely.
	empty := promoted.Without("c1")
	if len(empty) != 0 {
		t.Fatalf("Without(last) left stale keys: %+v", empty)
	}
}

func TestSendReplyErrorPropagationAndEnvelope(t *testing.T) {
	anchor := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", ReplyTo: "m1", Sequence: 1}
	anchors := channel.Anchors(nil).With("machine", "session", anchor)

	// Transport error from send callback propagates verbatim with empty confirmation text.
	wantErr := errors.New("delivery unavailable")
	out, err := SendReply(anchors, "machine", "session", []byte(`{"text":"hello"}`), func(assistantwire.ChannelAnchor, string, channel.SendParams) error {
		return wantErr
	})
	if !errors.Is(err, wantErr) || out != "" {
		t.Fatalf("SendReply error = (%q, %v), want (\"\", %v)", out, err, wantErr)
	}

	// Non-object and empty JSON payloads are rejected before invoking send.
	for _, bad := range []string{"", "null", "[]", `"text"`, "42"} {
		if _, err := SendReply(anchors, "machine", "session", []byte(bad), func(assistantwire.ChannelAnchor, string, channel.SendParams) error {
			t.Fatalf("invalid payload %q reached send", bad)
			return nil
		}); err == nil {
			t.Errorf("SendReply accepted invalid payload %q", bad)
		}
	}

	// ObserveReplyEnvelope produces deterministic anonymous summary and matches nil vs empty option slices.
	envNil := ObserveReplyEnvelope("Check ch_9f8e7d6c and task 305132802.", nil, nil)
	envEmpty := ObserveReplyEnvelope("Check ch_9f8e7d6c and task 305132802.", []string{}, []string{})
	if !envNil.Result().Checked() || !envNil.Result().HasFindings() {
		t.Fatalf("expected findings from ObserveReplyEnvelope, got %+v", envNil.Observations())
	}
	if envNil.TelemetrySummary("").DraftHash() == "" || envNil.TelemetrySummary("").DraftHash() != envEmpty.TelemetrySummary("").DraftHash() {
		t.Fatalf("draft hash mismatch: nil=%q empty=%q",
			envNil.TelemetrySummary("").DraftHash(), envEmpty.TelemetrySummary("").DraftHash())
	}
}
