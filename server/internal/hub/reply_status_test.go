package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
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
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "local"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session {
		return []proto.Session{interruptedPlaceholderSession()}
	})
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}

	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	noticeID := replyNoticeIDForTest("box", "s1", owner.ID)
	var request assistantwire.HTTPRequest
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		request = req
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: noticeID, Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	got := h.markSettledReplyPlaceholders(t.Context(), m, "s1", []proto.Item{owner, placeholder})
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
			h := newTestHub(t)
			m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
			m.info.Home = "/home/u"
			registerMachine(h, m)
			editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
			h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
			connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
				return assistantwire.HTTPResponse{Status: tc.status, Body: []byte(tc.body)}
			})
			items := []proto.Item{
				{ID: "u1#0", Role: "user", Kind: proto.KindText},
				{ID: "a1#0", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
			}
			got := h.markSettledReplyPlaceholders(t.Context(), m, "s1", items)
			if got[1].Kind != proto.KindText {
				t.Fatalf("kind=%q, want text fail-open", got[1].Kind)
			}
		})
	}
}

func TestRefreshSettledReplyProjectionSendsOnlyChangedItem(t *testing.T) {
	for _, foldWork := range []bool{true, false} {
		t.Run(map[bool]string{true: "folded", false: "expanded"}[foldWork], func(t *testing.T) {
			h := newTestHub(t)
			m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
			m.info.Home = "/home/u"
			registerMachine(h, m)
			editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
			h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
			key := [2]string{"box", "s1"}
			c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{key: true}, fold: foldWork}
			h.clients[c] = struct{}{}
			h.mu.Lock()
			h.audienceLocked().subscribe(c, key)
			h.mu.Unlock()
			h.recordReplyPlaceholders(m, "s1", []proto.Item{
				{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
				{ID: "tool#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse},
				{ID: "a1#0", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
			})

			nodeCalls := 0
			pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != "session.items" {
					return map[string]any{}, nil
				}
				nodeCalls++
				return map[string]any{
					"has_more": false,
					"items": []proto.Item{
						{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
						{ID: "tool#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse},
						{ID: "a1#0", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
					},
				}, nil
			})
			connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
				body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
					ID: replyNoticeIDForTest("box", "s1", "u1#0"), Conversation: "s1", Kind: assistantwire.FeedNotice,
				}}})
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
			})

			h.refreshSettledReplyProjection("s1", "u1#0")
			if nodeCalls != 0 {
				t.Fatalf("node calls=%d, want recovery event to use the pending index", nodeCalls)
			}
			select {
			case frame := <-c.out:
				var got struct {
					Items []proto.Item `json:"items"`
				}
				if err := json.Unmarshal(frame, &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Items) != 1 || got.Items[0].ID != "a1#0" || got.Items[0].Kind != proto.KindNotice {
					t.Fatalf("frame=%s, want only the changed placeholder", frame)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("subscriber did not receive projection")
			}
		})
	}
}

func TestRefreshSettledReplyProjectionNoChangeSendsNothing(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
	key := [2]string{"box", "s1"}
	c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{key: true}, fold: true}
	h.clients[c] = struct{}{}
	h.mu.Lock()
	h.audienceLocked().subscribe(c, key)
	h.mu.Unlock()
	h.recordReplyPlaceholders(m, "s1", []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
	})

	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		return map[string]any{"items": []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
		}}, nil
	})
	connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"items":[]}`)}
	})

	h.refreshSettledReplyProjection("s1", "u1#0")
	select {
	case frame := <-c.out:
		t.Fatalf("unexpected frame=%s", frame)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSessionItemsAfterSeqUsesPendingRegistryWithoutOwner(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}

	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	var nodeCalls []map[string]any
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		nodeCalls = append(nodeCalls, params)
		// The delta contains only the placeholder; the owner is resolved from the registered latest turn.
		return map[string]any{"items": []proto.Item{placeholder}, "to_seq": 2, "history": "h1"}, nil
	})
	connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeIDForTest("box", "s1", owner.ID), Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	// Seed the registry from the latest page the open client read.
	h.recordReplyPlaceholders(m, "s1", []proto.Item{owner, placeholder})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?after_seq=1&lazy_images=1", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	h.sessionItems(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Kind != proto.KindNotice || page.Items[0].Text != transcript.InterruptedNotice {
		t.Fatalf("items=%+v, want localized interrupted notice", page.Items)
	}
	if len(nodeCalls) != 1 {
		t.Fatalf("node calls=%d, want one delta read", len(nodeCalls))
	}
}

func TestSessionItemsEmptyAfterSeqProjectsCachedPendingPlaceholder(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}

	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	nodeCalls := 0
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		nodeCalls++
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		// A cached reopen asks after the covered cursor. The node may return no new rows.
		if params["after_seq"] == float64(2) {
			return map[string]any{"items": []proto.Item{}, "from_seq": 2, "to_seq": 2, "history": "h1"}, nil
		}
		return map[string]any{"items": []proto.Item{owner, placeholder}, "to_seq": 2, "history": "h1"}, nil
	})
	noticeWritten := false
	connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		items := []assistantwire.FeedItem{}
		if noticeWritten {
			items = append(items, assistantwire.FeedItem{
				ID: replyNoticeIDForTest("box", "s1", owner.ID), Conversation: "s1", Kind: assistantwire.FeedNotice,
			})
		}
		body, _ := json.Marshal(map[string]any{"items": items})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	// The first latest-page read records the pending placeholder before the recovery notice exists.
	latestReq := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?turns=2&fold_work=1&lazy_images=1", nil)
	latestReq.SetPathValue("sid", "s1")
	latestW := httptest.NewRecorder()
	h.sessionItems(latestW, latestReq, m)
	if latestW.Code != http.StatusOK {
		t.Fatalf("latest status=%d body=%s", latestW.Code, latestW.Body.String())
	}
	noticeWritten = true

	// Reopen from the client cache: after_seq equals the covered cursor and the delta is empty.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?after_seq=2&lazy_images=1", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	h.sessionItems(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != placeholder.ID || page.Items[0].Kind != proto.KindNotice {
		t.Fatalf("items=%+v, want only the cached placeholder update", page.Items)
	}
	if nodeCalls != 2 {
		t.Fatalf("node calls=%d, want latest read plus one authoritative delta", nodeCalls)
	}
}

func TestSessionItemsIncrementalWithoutPendingPlaceholderNoExtraCalls(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
	nodeCalls := 0
	managerCalls := 0
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		nodeCalls++
		return map[string]any{"items": []proto.Item{{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "ok"}}, "to_seq": 2, "history": "h1"}, nil
	})
	connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		managerCalls++
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"items":[]}`)}
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?after_seq=1&lazy_images=1", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	h.sessionItems(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if nodeCalls != 1 || managerCalls != 0 {
		t.Fatalf("node calls=%d manager calls=%d, want one normal node read and no manager call", nodeCalls, managerCalls)
	}
}

func TestSessionItemsAfterSeqDeclaredPendingReplyResolvesOwnerAfterHubRestart(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}

	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	var nodeParams []map[string]any
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		nodeParams = append(nodeParams, params)
		if _, ok := params["after_seq"]; ok {
			return map[string]any{"items": []proto.Item{}, "from_seq": 2, "to_seq": 2, "history": "h1"}, nil
		}
		return map[string]any{"items": []proto.Item{owner, placeholder}, "to_seq": 2, "history": "h1"}, nil
	})
	connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeIDForTest("box", "s1", owner.ID), Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	// A hub restart loses the in-memory index; the cached web client declares the placeholder it still holds.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items?after_seq=2&lazy_images=1&pending_reply=a1%230", nil)
	req.SetPathValue("sid", "s1")
	w := httptest.NewRecorder()
	h.sessionItems(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != placeholder.ID || page.Items[0].Kind != proto.KindNotice {
		t.Fatalf("items=%+v, want declared placeholder updated after authoritative owner resolution", page.Items)
	}
	if len(nodeParams) != 2 || nodeParams[0]["after_seq"] != float64(2) || nodeParams[1]["turns"] != float64(2) {
		t.Fatalf("node params=%+v, want the cached delta then one latest-turn owner read", nodeParams)
	}
}

func TestSendBacklogSinceSeqProjectsRegisteredPlaceholder(t *testing.T) {
	for _, declared := range []string{"", "a1#0"} {
		t.Run(map[bool]string{true: "declared", false: "indexed"}[declared != ""], func(t *testing.T) {
			h := newTestHub(t)
			m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
			m.info.Home = "/home/u"
			registerMachine(h, m)
			editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
			h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
			owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText}
			placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
				Text: "No response requested.", RuntimePlaceholder: true}
			if declared == "" {
				h.recordReplyPlaceholders(m, "s1", []proto.Item{owner, placeholder})
			}

			nodeCalls := 0
			pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method != "session.items" {
					return map[string]any{}, nil
				}
				nodeCalls++
				var params map[string]any
				_ = json.Unmarshal(raw, &params)
				if params["after_seq"] == float64(1) {
					return map[string]any{"items": []proto.Item{placeholder}, "from_seq": 1, "to_seq": 2, "history": "h1"}, nil
				}
				return map[string]any{"items": []proto.Item{owner, placeholder}, "to_seq": 2, "history": "h1"}, nil
			})
			connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
				body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
					ID: replyNoticeIDForTest("box", "s1", owner.ID), Conversation: "s1", Kind: assistantwire.FeedNotice,
				}}})
				return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
			})

			c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{{"box", "s1"}: true}, fold: true}
			h.sendBacklog(t.Context(), c, m, "s1", 1, declared)
			select {
			case frame := <-c.out:
				var got struct {
					Items []proto.Item `json:"items"`
				}
				if err := json.Unmarshal(frame, &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Items) != 1 || got.Items[0].ID != placeholder.ID || got.Items[0].Kind != proto.KindNotice {
					t.Fatalf("frame=%s, want only the placeholder update", frame)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("backlog did not send projection")
			}
			if declared == "" && nodeCalls != 1 {
				t.Fatalf("node calls=%d, want one delta read", nodeCalls)
			}
			if declared != "" && nodeCalls != 2 {
				t.Fatalf("node calls=%d, want latest-turn owner read plus delta", nodeCalls)
			}
		})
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

func replyNoticeIDForTest(machine, sid, owner string) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + sid + "\x00" + owner))
	return "assistant-reply-" + hex.EncodeToString(sum[:])
}
