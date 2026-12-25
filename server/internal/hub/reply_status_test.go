package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func interruptedPlaceholderSession() proto.Session {
	return proto.Session{SessionID: "s1", Cwd: "/home/u/.persona/assistant", Assistant: true}
}

func connectReplyStatusManager(t *testing.T, h *Hub, handle func(assistantwire.HTTPRequest) assistantwire.HTTPResponse) {
	t.Helper()
	peer, _ := testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return map[string]any{}, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return handle(req), nil
	}, nil)
	c := &busConn{ctx: t.Context(), peer: peer, ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: "manager"}, presence: busPresence{ID: assistantwire.AssistantID}}
	h.bus.mu.Lock()
	if h.bus.current == nil {
		h.bus.current = map[string]*busConn{}
	}
	h.bus.current[assistantwire.AssistantID] = c
	h.bus.mu.Unlock()
}
func TestMarkSettledReplyPlaceholdersUsesFeed(t *testing.T) {
	_, _, _, got, request := newReplyStatusFixture(t)
	if got[1].Kind != proto.KindNotice || got[1].Text != "已中断" {
		t.Fatalf("item=%+v, want interrupted notice", got[1])
	}
	if request.Method != http.MethodGet || request.Path != "/api/v1/assistant/conversations/s1/feed" ||
		request.Header[assistantwire.RoleHeader][0] != roleFull {
		t.Fatalf("manager request=%+v", request)
	}
}

func TestMarkSettledReplyPlaceholdersFailsOpen(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "old manager", status: http.StatusNotFound},
		{name: "bad body", status: http.StatusOK, body: "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, got, _ := newReplyStatusFixture(t, func() assistantwire.HTTPResponse {
				return assistantwire.HTTPResponse{Status: tc.status, Body: []byte(tc.body)}
			})
			if got[1].Kind != proto.KindText {
				t.Fatalf("kind=%q, want text fail-open", got[1].Kind)
			}
		})
	}
}
func newReplyStatusFixture(t *testing.T, response ...func() assistantwire.HTTPResponse) (*Hub, *Machine, []proto.Item, []proto.Item, assistantwire.HTTPRequest) {
	t.Helper()
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	var request assistantwire.HTTPRequest
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		request = req
		if len(response) > 0 && response[0] != nil {
			return response[0]()
		}
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeIDForTest("box", "s1", owner.ID), Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})
	items := []proto.Item{owner, placeholder}
	got := m.replyPending.MarkLatest(t.Context(), m.session, "s1", items)
	return h, m, items, got, request
}
func TestRefreshSettledReplyProjectionRepushesToSubscriber(t *testing.T) {
	h, m, items, _, _ := newReplyStatusFixture(t)
	key := [2]string{"box", "s1"}
	c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{key: true}}
	h.clients[c] = struct{}{}
	h.mu.Lock()
	h.audienceLocked().subscribe(c, key)
	h.mu.Unlock()
	m.replyPending.Record(m.session, "s1", items)
	h.refreshSettledReplyProjection("s1", "u1#0")
	select {
	case frame := <-c.out:
		var got struct {
			Items []proto.Item `json:"items"`
		}
		if err := json.Unmarshal(frame, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != 1 || got.Items[0].Kind != proto.KindNotice {
			t.Fatalf("frame=%s", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subscriber did not receive projection")
	}
}

func TestSessionItemFullLocalizesSettledInterruptedNotice(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session {
		return []proto.Session{interruptedPlaceholderSession()}
	})
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}

	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{
		ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.item" {
			return placeholder, nil
		}
		var params map[string]any
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params["turns"] != float64(1) {
			return nil, nil
		}
		return map[string]any{"items": []proto.Item{owner, placeholder}, "has_more": false}, nil
	})
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID:           replyNoticeIDForTest("box", "s1", owner.ID),
			Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items/a1%230/full", nil)
	req.Header.Set("Accept-Language", "en")
	req.SetPathValue("sid", "s1")
	req.SetPathValue("iid", "a1#0")
	w := httptest.NewRecorder()
	h.sessionItemFull(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != proto.KindNotice || got.Text != "Interrupted" {
		t.Fatalf("full item = %+v, want localized Interrupted notice", got)
	}
}

func TestIncrementalPendingReplyAfterEmptyDelta(t *testing.T) {
	h, m, _, _, _ := newReplyStatusFixture(t)
	pipeNodeRPC(t, h, "box", func(_ context.Context, _ string, raw json.RawMessage) (any, error) {
		var p struct {
			AfterSeq *int `json:"after_seq"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.AfterSeq != nil {
			return map[string]any{"items": []proto.Item{}}, nil
		}
		return map[string]any{"items": []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText}, {ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true}}}, nil
	})
	want := `"items":[{"id":"a1#0"`
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?after_seq=2&pending_reply=a1%230", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	h.sessionItems(w, req, m)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{[2]string{"box", "s1"}: true}}
	h.sendBacklog(t.Context(), c, m, "s1", 2, "a1#0")
	select {
	case raw := <-c.out:
		if !strings.Contains(string(raw), want) {
			t.Fatalf("frame=%s", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no backlog frame")
	}
}

func replyNoticeIDForTest(machine, sid, owner string) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + sid + "\x00" + owner))
	return "assistant-reply-" + hex.EncodeToString(sum[:])
}
