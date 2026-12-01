package collab_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
)

func doValidatedMessagingRequest(t *testing.T, srv *httptest.Server, method, path string, reqBody any, schemaDef string, out any) {
	t.Helper()
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			t.Fatalf("marshal request %s %s: %v", method, path, err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, srv.URL+path, bodyReader)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		t.Fatalf("%s %s returned HTTP %d: %s", method, path, resp.StatusCode, respBytes)
	}
	if schemaDef != "" {
		if err := wire.ValidateJSON(schemaDef, respBytes); err != nil {
			t.Fatalf("%s %s failed messaging.schema.json (%s): %v\nbody: %s", method, path, schemaDef, err, respBytes)
		}
	}
	if out != nil {
		if err := json.Unmarshal(respBytes, out); err != nil {
			t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
}

func TestMessagingCollabAdapterSchemaConformanceAndPushNotifications(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	var (
		chgMu   sync.Mutex
		changes []wire.MessagingChanged
	)

	eng, g1, _ := setupStandardGroup(t, collab.NewMemoryStore(), clock, collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear})
	eng.SubscribeMessagingChanged(func(ev wire.MessagingChanged) {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Errorf("marshal MessagingChanged: %v", err)
			return
		}
		if err := wire.ValidateJSON("MessagingChanged", raw); err != nil {
			t.Errorf("MessagingChanged failed schema validation: %v (%s)", err, raw)
		}
		chgMu.Lock()
		changes = append(changes, ev)
		chgMu.Unlock()
	})

	// Create a second pinned group and a private group where p_owner is NOT a member (visibility isolation check).
	clock.Advance(time.Second)
	gPinned, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{
		ID:            "grp_pinned",
		Name:          "Release Readiness",
		Topic:         "Ship v1.4",
		Visibility:    collabwire.GroupVisibilityPrivate,
		Pinned:        true,
		DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
	})
	if err != nil {
		t.Fatalf("CreateGroup(grp_pinned): %v", err)
	}
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       gPinned.ID,
		ParticipantID: "p_owner",
		DisplayName:   "Owner",
		Kind:          collabwire.ParticipantKindHuman,
		Role:          collabwire.GroupMemberRoleOwner,
	}); err != nil {
		t.Fatalf("AddMember(grp_pinned): %v", err)
	}

	if _, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{
		ID:            "grp_hidden",
		Name:          "Subordinate Private Scratchpad",
		Visibility:    collabwire.GroupVisibilityPrivate,
		DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
	}); err != nil {
		t.Fatalf("CreateGroup(grp_hidden): %v", err)
	}

	// Validate manifest item against MessagingItem schema.
	itemBytes, err := json.Marshal(collab.CollabMessagingItem())
	if err != nil {
		t.Fatalf("marshal CollabMessagingItem: %v", err)
	}
	if err := wire.ValidateJSON("MessagingItem", itemBytes); err != nil {
		t.Fatalf("CollabMessagingItem failed schema validation: %v", err)
	}

	adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))
	mux := http.NewServeMux()
	mux.Handle("/api/v1/messaging/collab/", adapter.Handler())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. GET /status and GET /me
	var st wire.MessagingStatus
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/status", nil, "MessagingStatus", &st)
	if !st.Configured || !st.Connected || !st.SignedIn {
		t.Fatalf("expected active collab status, got %+v", st)
	}

	var me wire.MessagingMe
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/me", nil, "MessagingMe", &me)
	if me.UserID != "p_owner" {
		t.Fatalf("expected user_id=p_owner, got %+v", me)
	}

	// 2. GET /conversations (pagination + hidden private group excluded) & GET /pinned
	var page1 wire.MessagingConversationPage
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations?limit=1", nil, "MessagingConversationPage", &page1)
	if len(page1.Conversations) != 1 || page1.Conversations[0].ID != "grp_pinned" || page1.NextCursor == "" {
		t.Fatalf("unexpected page 1 conversations: %+v", page1)
	}
	var page2 wire.MessagingConversationPage
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations?limit=5&cursor="+page1.NextCursor, nil, "MessagingConversationPage", &page2)
	if len(page2.Conversations) != 1 || page2.Conversations[0].ID != "grp_core" {
		t.Fatalf("expected only grp_core on page 2 (grp_hidden excluded), got %+v", page2)
	}

	var pinned wire.MessagingConversationPage
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/pinned", nil, "MessagingConversationPage", &pinned)
	if len(pinned.Conversations) != 1 || pinned.Conversations[0].ID != "grp_pinned" {
		t.Fatalf("unexpected pinned conversations: %+v", pinned)
	}

	// 3. GET /conversations/{id}/members (@-mention picker)
	var membersAns wire.MessagingMembers
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/members?q=cod", nil, "MessagingMembers", &membersAns)
	if len(membersAns.Members) != 1 || membersAns.Members[0].ID != "p_coder" {
		t.Fatalf("expected member search to return p_coder, got %+v", membersAns)
	}

	// 4. POST /conversations/{id}/messages -> starts linear run, deduplicates client_id, updates active speaker preview
	clock.Advance(time.Second)
	outgoing := wire.MessagingOutgoing{
		ClientID: "01937d10-aaaa-7000-8000-000000000001",
		Text:     "@Coder please benchmark this change",
		Mentions: []wire.MessagingMention{{UserID: "p_coder", Name: "Coder"}},
	}
	var receipt1, receipt2 wire.MessagingSendReceipt
	doValidatedMessagingRequest(t, srv, http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/messages", outgoing, "MessagingSendReceipt", &receipt1)
	doValidatedMessagingRequest(t, srv, http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/messages", outgoing, "MessagingSendReceipt", &receipt2)
	if receipt1.MessageID == "" || receipt1.MessageID != receipt2.MessageID {
		t.Fatalf("expected idempotent send receipt, got %+v vs %+v", receipt1, receipt2)
	}

	// Active turn should show "[Speaking: p_coder]" in conversation preview!
	var activeConvs wire.MessagingConversationPage
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations", nil, "MessagingConversationPage", &activeConvs)
	if !strings.Contains(activeConvs.Conversations[0].Preview, "[Speaking: p_coder]") {
		t.Fatalf("expected active speaker indicator in conversation preview, got %q", activeConvs.Conversations[0].Preview)
	}

	// Agent p_coder replies, mentioning @p_owner -> unread=1, mentioned=true for p_owner!
	grpState, _ := eng.GetGroup(ctx, g1.ID)
	runState, _ := eng.GetRun(ctx, grpState.ActiveRunID)
	clock.Advance(time.Second)
	turnOut, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:   *runState.ActiveTurn,
		Text:     "@p_owner Benchmark finished: 4.1ms p99",
		Mentions: []collabwire.ParticipantID{"p_owner"},
		ReplyTo:  collabwire.GroupMessageID(receipt1.MessageID),
	})
	if err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}

	// 5. Reaction via HTTP + GET /messages/{id} + GET /conversations/{id}/messages + POST /read
	doValidatedMessagingRequest(t, srv, http.MethodPost, "/api/v1/messaging/collab/messages/"+string(turnOut.Message.ID)+"/reactions",
		map[string]any{"key": "thumbsup", "remove": false}, "", nil)

	var singleMsg wire.MessagingMessageAnswer
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/messages/"+string(turnOut.Message.ID), nil, "MessagingMessageAnswer", &singleMsg)
	if len(singleMsg.Message.Reactions) != 1 || singleMsg.Message.Reactions[0].Key != "thumbsup" || !singleMsg.Message.Reactions[0].Mine {
		t.Fatalf("expected thumbsup reaction on message, got %+v", singleMsg.Message.Reactions)
	}

	var msgPage wire.MessagingMessagePage
	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages?limit=10", nil, "MessagingMessagePage", &msgPage)
	if len(msgPage.Messages) != 2 {
		t.Fatalf("expected 2 messages in grp_core, got %d", len(msgPage.Messages))
	}

	// Mark read and verify unread drops to 0.
	doValidatedMessagingRequest(t, srv, http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/read",
		wire.MessagingReadReport{Position: msgPage.Messages[1].Position}, "", nil)

	doValidatedMessagingRequest(t, srv, http.MethodGet, "/api/v1/messaging/collab/conversations", nil, "MessagingConversationPage", &activeConvs)
	for _, c := range activeConvs.Conversations {
		if c.ID == "grp_core" && c.Unread != 0 {
			t.Fatalf("expected unread=0 after MarkRead, got %d", c.Unread)
		}
	}

	chgMu.Lock()
	totalNotifications := len(changes)
	chgMu.Unlock()
	if totalNotifications == 0 {
		t.Fatal("expected messaging.changed notifications emitted during collab lifecycle")
	}
}
