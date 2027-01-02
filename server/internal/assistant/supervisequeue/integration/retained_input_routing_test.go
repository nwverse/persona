package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// retainedRoutingStore adds just the logical reads and leases a direct session.send uses. The embedded interfaces
// forward all ordinary store behavior and keep this test outside the assistant root package's line ratchet.
type retainedRoutingStore struct {
	assistant.Store
	ports.LogicalConversationStore
	convs []db.LogicalConversation
}

func (s *retainedRoutingStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range s.convs {
		c := &s.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return c, nil
			}
		}
	}
	return nil, nil
}

func (s *retainedRoutingStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return s.convs, nil
}

func (s *retainedRoutingStore) CheckConversationEpoch(ctx context.Context, machine, session string, _ int64) (*db.LogicalConversation, error) {
	c, err := s.LogicalConversation(ctx, machine, session)
	if err == nil && c == nil {
		return nil, db.ErrConversationEpoch
	}
	return c, err
}

func (s *retainedRoutingStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	c, err := s.CheckConversationEpoch(ctx, req.Machine, req.Session, req.Epoch)
	if err != nil {
		return nil, nil, err
	}
	lease := &db.ConversationLease{
		ID: "retained-lease", Token: "retained-token", Machine: req.Machine, Session: req.Session,
		Epoch: req.Epoch, Kind: req.Kind, InputMsgID: req.InputMsgID, ExpiresAt: time.Now().Add(req.TTL),
	}
	return lease, c, nil
}

func (s *retainedRoutingStore) RenewConversationLease(_ context.Context, lease *db.ConversationLease, ttl time.Duration) (time.Time, error) {
	return time.Now().Add(ttl), nil
}

func (s *retainedRoutingStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}

func (s *retainedRoutingStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}

func TestRetainedKeptRetryAndDeleteCrossLogicalSegments(t *testing.T) {
	st := newBacklogStore(false)
	st.seedSetting("assistant.settings", map[string]any{"machine_id": "server", "main": "side-chat"})
	if err := st.PutSetting(t.Context(), "assistant.undelivered", map[string][]undelivered.KeptMessage{
		"mobile-chat": {
			{
				ID: "retry-root", Machine: "mobile", Session: "mobile-chat", Human: true, Lang: "en",
				State: proto.UndeliveredFailed, At: time.Now().Add(-time.Hour),
				Params: map[string]any{"text": "retry after the move", "client_msg_id": "retry-root"},
			},
			{
				ID: "delete-root", Machine: "mobile", Session: "mobile-chat", Human: true, Lang: "en",
				State: proto.UndeliveredFailed, At: time.Now().Add(-time.Hour),
				Params: map[string]any{"text": "delete after the move", "client_msg_id": "delete-root"},
			},
		},
	}); err != nil {
		t.Fatalf("seed kept rows: %v", err)
	}
	conv := db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat", Epoch: 1,
		Segments: []logwire.Segment{
			{MachineID: "server", SessionID: "side-chat", State: "retired"},
			{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"},
			{MachineID: "server", SessionID: "target-chat", State: "active", Engine: "claude", Launcher: "claude", Model: "claude-sonnet"},
		},
	}
	store := &retainedRoutingStore{Store: st, convs: []db.LogicalConversation{conv}}
	hub := &backlogHub{sessions: []proto.Session{
		{MachineID: "server", SessionID: "side-chat", Assistant: true, Status: proto.StatusIdle},
	}, transcript: map[string][]proto.Item{}}
	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf,
	})
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() { defer close(runDone); svc.Run(runCtx) }()
	t.Cleanup(func() {
		cancelRun()
		select {
		case <-runDone:
		case <-time.After(5 * time.Second):
		}
		svc.Close()
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side-chat/undelivered/retry-root/retry", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Retry: %d %s", rec.Code, rec.Body)
	}
	var sends []recordedSend
	waitUntil(t, "the kept Retry to reach the active node", func() bool {
		sends = hub.snapshotSends()
		return len(sends) > 0
	})
	if sends[0].SessionID != "target-chat" || sends[0].Text == "" {
		t.Fatalf("node send = %+v, want target-chat", sends[0])
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/side-chat/undelivered/delete-root?machine_id=server", nil)
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Delete: %d %s", rec.Code, rec.Body)
	}
	var saved map[string][]undelivered.KeptMessage
	if ok, err := st.Setting(t.Context(), "assistant.undelivered", &saved); err != nil || !ok {
		t.Fatalf("read saved kept rows: ok=%v err=%v", ok, err)
	}
	for _, rows := range saved {
		for _, row := range rows {
			if row.ID == "delete-root" {
				t.Fatalf("deleted retired-segment row remains: %+v", row)
			}
		}
	}
}
