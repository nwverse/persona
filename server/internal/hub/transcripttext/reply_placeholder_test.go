package transcripttext

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func pendingOwner() proto.Item {
	return proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
}

func pendingPlaceholder() proto.Item {
	return proto.Item{ID: "a1#0", Seq: 2, TS: time.Unix(1700000000, 0).UTC(), Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
}

func pendingCall() ManagerCall {
	return func(_ context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		_ = req
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeID("box", "s1", "u1#0"), Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: 200, Body: body}, nil
	}
}

func TestReplyPlaceholderStateIncrementalUpdatesPresentRow(t *testing.T) {
	state := NewReplyPlaceholderState()
	owner, placeholder := pendingOwner(), pendingPlaceholder()
	state.Record("box", "s1", []proto.Item{owner, placeholder})
	got := MarkIncremental(t.Context(), state, "box", "s1", []proto.Item{placeholder}, "", pendingCall(), nil)
	if len(got) != 1 || got[0].Kind != proto.KindNotice || got[0].Text != "已中断" {
		t.Fatalf("got=%+v, want the placeholder updated in place", got)
	}
}

func TestReplyPlaceholderStateEmptyDeltaAppendsCachedUpdate(t *testing.T) {
	state := NewReplyPlaceholderState()
	state.Record("box", "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})
	got := MarkIncremental(t.Context(), state, "box", "s1", nil, "", pendingCall(), nil)
	if len(got) != 1 || got[0].ID != "a1#0" || got[0].Kind != proto.KindNotice ||
		got[0].Seq != pendingPlaceholder().Seq || got[0].TS != pendingPlaceholder().TS {
		t.Fatalf("got=%+v, want one cached placeholder update", got)
	}
}

func TestReplyPlaceholderStateDeclaredIDResolvesOwner(t *testing.T) {
	state := NewReplyPlaceholderState()
	read := func(context.Context, string) {
		state.Record("box", "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})
	}
	got := MarkIncremental(t.Context(), state, "box", "s1", nil, "a1#0", pendingCall(), read)
	if len(got) != 1 || got[0].Kind != proto.KindNotice {
		t.Fatalf("got=%+v, want declared placeholder settled after owner resolution", got)
	}
}

func TestReplyPlaceholderStateWithoutCandidateMakesNoCall(t *testing.T) {
	called := false
	call := func(context.Context, assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		called = true
		return assistantwire.HTTPResponse{Status: 200}, nil
	}
	got := MarkIncremental(t.Context(), NewReplyPlaceholderState(), "box", "s1",
		[]proto.Item{{ID: "a9#0", Role: "assistant", Kind: proto.KindText, Text: "ok"}}, "", call, nil)
	if called || len(got) != 1 || got[0].Kind != proto.KindText {
		t.Fatalf("called=%v got=%+v, want no manager call and unchanged row", called, got)
	}
}

func TestReplyPlaceholderStateDoesNotAppendSupersededCandidate(t *testing.T) {
	state := NewReplyPlaceholderState()
	state.Record("box", "s1", []proto.Item{pendingOwner(), pendingPlaceholder()})
	rows := []proto.Item{{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "next"},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer"}}
	state.Record("box", "s1", rows)
	if _, ok := state.Latest("box", "s1"); ok {
		t.Fatal("stale placeholder was retained after a newer answer")
	}
	call := pendingCall()
	got := MarkIncremental(t.Context(), state, "box", "s1", rows, "a1#0", call, nil)
	if len(got) != len(rows) || got[0].ID != "u2#0" || got[1].ID != "a2#0" {
		t.Fatalf("got=%+v, want only the newer delta", got)
	}
}
