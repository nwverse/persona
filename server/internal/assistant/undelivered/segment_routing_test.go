package undelivered

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type segmentResolverHost struct {
	*fakeHost
	conv    *db.LogicalConversation
	resolve func(machine, session string) (*db.LogicalConversation, error)
}

func (h *segmentResolverHost) LogicalInputConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if h.resolve != nil {
		return h.resolve(machine, session)
	}
	return h.conv, nil
}

func segmentConversation() *db.LogicalConversation {
	return &db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat", Epoch: 3,
		Segments: []logwire.Segment{
			{MachineID: "server", SessionID: "side-chat", State: "retired"},
			{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"},
			{MachineID: "linux", SessionID: "linux-chat", State: "active"},
		},
	}
}

func newSegmentBook(t *testing.T, conv *db.LogicalConversation) (*Component, *segmentResolverHost) {
	t.Helper()
	base := &fakeHost{FakeBase: platformtest.NewBase(t), mu: new(sync.Mutex)}
	host := &segmentResolverHost{fakeHost: base, conv: conv}
	c := New(host, host.mu, WithCollaborators(
		func() ports.Devices { return nil },
		func() ports.Hub { return host.hub },
		nil, nil, nil, nil,
	))
	c.host.logicalResolveFn = host.LogicalInputConversation
	return c, host
}

func keepSegmentMessage(t *testing.T, c *Component, machine, session, id, text, state string) {
	t.Helper()
	_, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"text": text, "client_msg_id": id},
	})
	if err != nil {
		t.Fatalf("keep %s/%s: %v", session, id, err)
	}
	if state == proto.UndeliveredFailed {
		if err := c.ChangeKept(session, id, func(m *KeptMessage) {
			m.State = proto.UndeliveredFailed
			m.NextAt = time.Time{}
			m.Error = "the old computer could not take it"
		}); err != nil {
			t.Fatalf("fail %s/%s: %v", session, id, err)
		}
	}
}

func retainedRootMessages(t *testing.T, c *Component, h *segmentResolverHost) []proto.UndeliveredMessage {
	t.Helper()
	views, logical, ok := c.RetainedViews(t.Context(), h.LogicalInputConversation)
	if !ok {
		t.Fatal("retained views could not be read")
	}
	key := [2]string{"server", "side-chat"}
	if messages := views[key]; len(messages) > 0 && !logical[key] {
		t.Fatalf("root key %v was not marked logical: %+v", key, logical)
	}
	return views[key]
}

func assertInputDeliveryState(t *testing.T, messages []proto.UndeliveredMessage, want reconcile.ExecutionState, reason string) {
	t.Helper()
	row := proto.Session{Status: proto.StatusIdle, State: proto.StateIdle, Undelivered: &messages}
	view := reconcile.DeriveConversationState(reconcile.NewConversationSignals(row, false, 0, true, false, false, false, false, ""))
	if view.State() != want || view.Reason() != reason {
		t.Fatalf("execution = %s/%s, want %s/%s (messages %+v)", view.State(), view.Reason(), want, reason, messages)
	}
}

func segmentOwnerAction(t *testing.T, h *segmentResolverHost, method, id string, retry bool) *httptest.ResponseRecorder {
	t.Helper()
	action := "DELETE"
	pattern := "DELETE /api/v1/assistant/conversations/{id}/undelivered/{msg}"
	if retry {
		action = "POST"
		pattern = "POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry"
	}
	req := httptest.NewRequest(action, "/api/v1/assistant/conversations/side-chat/undelivered/"+id, nil)
	req.SetPathValue("id", "side-chat")
	req.SetPathValue("msg", id)
	rec := httptest.NewRecorder()
	h.Route(pattern)(rec, req)
	return rec
}

func TestRetainedSegmentInputsStayTogetherAndDeleteClearsTheBlock(t *testing.T) {
	conv := segmentConversation()
	c, h := newSegmentBook(t, conv)
	c.Routes()
	keepSegmentMessage(t, c, "mobile", "mobile-chat", "failed-old", "old failed", proto.UndeliveredFailed)
	// A historical record can keep the public session id while its computer disappeared from the segment list.
	keepSegmentMessage(t, c, "forgotten", "side-chat", "failed-root-key", "old failed", proto.UndeliveredFailed)
	keepSegmentMessage(t, c, "linux", "linux-chat", "waiting-new", "still waiting", proto.UndeliveredWaiting)

	messages := retainedRootMessages(t, c, h)
	if len(messages) != 3 {
		t.Fatalf("root messages = %+v, want both failures and the waiting input", messages)
	}
	failed := slices.DeleteFunc(slices.Clone(messages), func(m proto.UndeliveredMessage) bool {
		return m.State != proto.UndeliveredFailed
	})
	assertInputDeliveryState(t, failed, reconcile.StateBlocked, "input_delivery_failed")

	for _, id := range []string{"failed-old", "failed-root-key"} {
		rec := segmentOwnerAction(t, h, http.MethodDelete, id, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("Delete %s: %d %s", id, rec.Code, rec.Body)
		}
	}
	messages = retainedRootMessages(t, c, h)
	if len(messages) != 1 || messages[0].ID != "waiting-new" || messages[0].State != proto.UndeliveredWaiting {
		t.Fatalf("waiting input was lost or changed: %+v", messages)
	}
	if !logicalrow.HasPendingInput(&proto.Session{Undelivered: &messages}) {
		t.Fatalf("waiting input no longer blocks idle work: %+v", messages)
	}
	assertInputDeliveryState(t, messages, reconcile.StateRecovering, "input_delivery_pending")

	rec := segmentOwnerAction(t, h, http.MethodDelete, "waiting-new", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("Delete waiting input: %d %s", rec.Code, rec.Body)
	}
	if messages = retainedRootMessages(t, c, h); len(messages) != 0 {
		t.Fatalf("inputs remain after Delete: %+v", messages)
	}
	assertInputDeliveryState(t, messages, reconcile.StateIdle, "")
}

func TestRetryFailedSegmentInputThroughLogicalRoot(t *testing.T) {
	c, h := newSegmentBook(t, segmentConversation())
	c.Routes()
	keepSegmentMessage(t, c, "forgotten", "side-chat", "failed-root-key", "old failed", proto.UndeliveredFailed)

	rec := segmentOwnerAction(t, h, http.MethodPost, "failed-root-key", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("Retry through logical root: %d %s", rec.Code, rec.Body)
	}
	q := undeliveredOf(t, c, "side-chat")
	if len(q) != 1 || q[0].ID != "failed-root-key" || q[0].State != proto.UndeliveredWaiting {
		t.Fatalf("retry did not requeue the actual book record: %+v", q)
	}
}

func undeliveredOf(t *testing.T, c *Component, sid string) []KeptMessage {
	t.Helper()
	views, ok := c.Views(t.Context())
	if !ok {
		t.Fatal("kept messages could not be read")
	}
	return views[sid]
}

func TestDeliveryTargetUsesTheLogicalRoot(t *testing.T) {
	host := &segmentResolverHost{fakeHost: &fakeHost{}, conv: segmentConversation()}
	c := New(host, nil)
	c.host.logicalResolveFn = host.LogicalInputConversation
	machine, session := c.deliveryTarget(t.Context(), KeptMessage{Machine: "mobile", Session: "mobile-chat"})
	if machine != "server" || session != "side-chat" {
		t.Fatalf("delivery target = %s/%s, want server/side-chat", machine, session)
	}
}

func TestDeliveryTargetWithoutLogicalConversationKeepsOwner(t *testing.T) {
	host := &segmentResolverHost{fakeHost: &fakeHost{}}
	c := New(host, nil)
	c.host.logicalResolveFn = host.LogicalInputConversation
	machine, session := c.deliveryTarget(t.Context(), KeptMessage{Machine: "mobile", Session: "mobile-chat"})
	if machine != "mobile" || session != "mobile-chat" {
		t.Fatalf("delivery target = %s/%s, want the unchanged owner", machine, session)
	}
}

func TestDeliverKeptUsesRootForLogicalSendRelayAndTranscript(t *testing.T) {
	c, h := newSegmentBook(t, segmentConversation())
	type nodeCall struct{ target, method, session string }
	var calls []nodeCall
	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		p, _ := params.(map[string]any)
		session, _ := p["session_id"].(string)
		calls = append(calls, nodeCall{target, method, session})
		if method == assistantwire.DeviceSessionItems {
			return map[string]any{"items": []proto.Item{}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	var prepared [][2]string
	h.messageParams = func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
		prepared = append(prepared, [2]string{p.MachineID, p.SessionID})
		return p.Params, nil
	}
	var relays [][2]string
	h.withOwnerRelayLater = func(_ context.Context, machine, sid, _ string, _ map[string]any, _ bool) (func(bool), error) {
		relays = append(relays, [2]string{machine, sid})
		return func(bool) {}, nil
	}
	k := KeptMessage{
		Machine: "mobile", Session: "mobile-chat", ID: "retry-root", Human: true, Lang: "en",
		TriedAt: time.Now().Add(-time.Minute), // first inspect the transcript for the earlier try
		Params:  map[string]any{"text": "hello", "client_msg_id": "retry-root"},
	}
	doubt, _, err := c.deliverKept(t.Context(), k)
	if err != nil || doubt {
		t.Fatalf("deliverKept = doubt %v, err %v", doubt, err)
	}
	if len(prepared) != 1 || prepared[0] != [2]string{"server", "side-chat"} {
		t.Fatalf("MessageParams targets = %v, want the logical root", prepared)
	}
	if len(relays) != 1 || relays[0] != [2]string{"server", "side-chat"} {
		t.Fatalf("relay targets = %v, want the logical root", relays)
	}
	if len(calls) != 2 {
		t.Fatalf("node calls = %+v, want transcript lookup then send", calls)
	}
	for _, call := range calls {
		if call.target != "server" || call.session != "side-chat" {
			t.Fatalf("%s went to %s/%s, want server/side-chat", call.method, call.target, call.session)
		}
	}
	if calls[0].method != assistantwire.DeviceSessionItems || calls[1].method != assistantwire.DeviceSessionSend {
		t.Fatalf("node call order = %+v", calls)
	}
}

func TestActionConversationKeyDoesNotTrustADirectHitOutsideTheRoot(t *testing.T) {
	c, h := newSegmentBook(t, segmentConversation())
	keepSegmentMessage(t, c, "other", "side-chat", "direct-other", "other root", proto.UndeliveredFailed)
	h.resolve = func(machine, _ string) (*db.LogicalConversation, error) {
		if machine == "" {
			return segmentConversation(), nil
		}
		return nil, nil // the direct row's stored pair is unrelated to the requested root
	}
	if got := c.actionConversationKey(t.Context(), "side-chat", "direct-other"); got != "" {
		t.Fatalf("direct hit from another ownership pair returned book %q", got)
	}
	h.resolve = func(string, string) (*db.LogicalConversation, error) {
		return nil, errors.New("ambiguous root")
	}
	if got := c.actionConversationKey(t.Context(), "side-chat", "direct-other"); got != "" {
		t.Fatalf("ambiguous public id returned book %q", got)
	}
}

func TestDeliverKeptAbortsBeforeNodeIOOnResolutionError(t *testing.T) {
	c, h := newSegmentBook(t, segmentConversation())
	h.resolve = func(string, string) (*db.LogicalConversation, error) {
		return nil, errors.New("index unavailable")
	}
	prepared := false
	h.messageParams = func(context.Context, assistantwire.SendParams, bool) (map[string]any, error) {
		prepared = true
		return nil, nil
	}
	_, _, err := c.deliverKept(t.Context(), KeptMessage{
		Machine: "mobile", Session: "mobile-chat", ID: "unresolved",
		Params: map[string]any{"text": "hello"},
	})
	if err == nil || prepared {
		t.Fatalf("deliverKept err=%v prepared=%v; want an ownership error before preparation", err, prepared)
	}
}

func TestUndeliveredLookReadsThePublicRootTranscript(t *testing.T) {
	c, h := newSegmentBook(t, segmentConversation())
	var target, session string
	h.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionItems {
			target = machine
			p, _ := params.(map[string]any)
			session, _ = p["session_id"].(string)
		}
		return map[string]any{"items": []proto.Item{}}, nil
	})
	k := KeptMessage{Machine: "mobile", Session: "mobile-chat", ID: "look-root", TriedAt: time.Now().Add(-time.Minute)}
	c.undeliveredLook(t.Context(), "mobile-chat", k)
	if target != "server" || session != "side-chat" {
		t.Fatalf("transcript read = %s/%s, want server/side-chat", target, session)
	}
}
