//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDeliverExternalWatchesCooldownSuppressesEventsAndSkipsRunIf(t *testing.T) {
	hub := &failingNotifyHub{Hub: newFakeHub()}
	var mu sync.Mutex
	var checkCalls int
	over := &hubOver{
		Hub:           hub.Hub,
		notifyRequest: hub.notifyRequest,
		deviceCall: func(_ context.Context, p DeviceCall) (json.RawMessage, error) {
			if p.Method == proto.MethodRoutineCheck {
				mu.Lock()
				checkCalls++
				mu.Unlock()
				return json.RawMessage(`{"exit_code":0}`), nil
			}
			return json.RawMessage(`{}`), nil
		},
	}
	s := New(Options{
		Hub:   over,
		Store: func() Store { return &memStore{} },
		Logf:  testLogf(t),
	})
	watch := w.ExternalWatch{
		ID:              "watch_cooldown",
		Title:           "Alice ping",
		ExternalRef:     w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_alice"}},
		OnMatch:         w.ExternalWatchActionNotify,
		Status:          w.ExternalWatchActive,
		MachineID:       "server",
		SessionID:       "main",
		CooldownSeconds: 180,
		RunIf:           &w.ExternalWatchRunIf{Command: "true", Timeout: 10, OnError: w.ExternalWatchRunIfErrorSkip},
	}
	st := newFakeExternalWatchInboxStore(watch)
	base := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)

	ev1 := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "lark:ev-1", Ref: watch.ExternalRef, Title: "First", Senders: []string{"Alice"}}}
	if err := s.deliverExternalWatches(t.Context(), st, base, ev1, []w.ExternalWatch{watch}); err != nil {
		t.Fatalf("ev1 failed: %v", err)
	}
	if hub.notifyCount != 1 || checkCalls != 1 {
		t.Fatalf("after ev1: notify=%d checkCalls=%d, want 1/1", hub.notifyCount, checkCalls)
	}

	// Simulate fresh snapshot carrying last_triggered_at from ev1.
	st.mu.Lock()
	afterEv1 := st.watches[watch.ID]
	st.mu.Unlock()
	ev2 := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "lark:ev-2", Ref: watch.ExternalRef, Title: "Second", Senders: []string{"Alice"}}}
	if err := s.deliverExternalWatches(t.Context(), st, base.Add(60*time.Second), ev2, []w.ExternalWatch{afterEv1}); err != nil {
		t.Fatalf("ev2 returned error during cooldown: %v", err)
	}
	if hub.notifyCount != 1 || checkCalls != 1 {
		t.Fatalf("during cooldown: notify=%d checkCalls=%d, want 1/1", hub.notifyCount, checkCalls)
	}

	// After 180s elapsed, the next event fires again.
	ev3 := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "lark:ev-3", Ref: watch.ExternalRef, Title: "Third", Senders: []string{"Alice"}}}
	if err := s.deliverExternalWatches(t.Context(), st, base.Add(180*time.Second), ev3, []w.ExternalWatch{afterEv1}); err != nil {
		t.Fatalf("ev3 failed after cooldown: %v", err)
	}
	if hub.notifyCount != 2 || checkCalls != 2 {
		t.Fatalf("after cooldown: notify=%d checkCalls=%d, want 2/2", hub.notifyCount, checkCalls)
	}
}

func TestDeliverExternalWatchWakeRoutesToExplicitCodingSessionWithoutNewChatFallback(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var sentText string
	var sendErr error
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"box-1": {{MachineID: "box-1", SessionID: "claude.target", Assistant: false, Status: proto.StatusIdle}},
	}
	over := &hubOver{
		Hub: hub,
		deviceCall: func(_ context.Context, p DeviceCall) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			if p.Method == DeviceSessionSendOnce {
				calls = append(calls, p.Device+":"+p.Method)
				if sendErr != nil {
					return nil, sendErr
				}
				var m map[string]any
				_ = json.Unmarshal(p.Params, &m)
				sentText, _ = m["text"].(string)
				return json.RawMessage(`{}`), nil
			}
			return hub.DeviceCall(context.Background(), p)
		},
	}
	s := New(Options{Hub: over, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
	watch := w.ExternalWatch{
		ID:              "watch_target_code",
		Title:           "Alice -> coder",
		ExternalRef:     w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_alice"}},
		OnMatch:         w.ExternalWatchActionWake,
		Status:          w.ExternalWatchActive,
		MachineID:       "server",
		SessionID:       "main",
		TargetMachineID: "box-1",
		TargetSessionID: "claude.target",
		Instruction:     "Check the deploy log when Alice pings",
	}
	work := w.ExternalInboxWork{
		ExternalInboxEvent: w.ExternalInboxEvent{
			Key:     "lark:ev-code-1",
			Ref:     watch.ExternalRef,
			Title:   "Alice ping",
			Summary: "prod check please",
			Senders: []string{"Alice"},
		},
	}
	st := newFakeExternalWatchInboxStore(watch)
	if err := s.deliverExternalWatches(t.Context(), st, time.Now().UTC(), work, []w.ExternalWatch{watch}); err != nil {
		t.Fatalf("explicit coding session wake failed: %v", err)
	}
	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	gotText := sentText
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != "box-1:"+DeviceSessionSendOnce {
		t.Fatalf("calls = %v, want [box-1:%s]", gotCalls, DeviceSessionSendOnce)
	}
	if gotText == "" {
		t.Fatal("expected non-empty wake text sent to coding session")
	}

	// Failure on explicit target returns error and never opens a new conversation.
	mu.Lock()
	calls = nil
	sendErr = errors.Join(rpc.ErrNotSent, errors.New("target gone"))
	mu.Unlock()
	work2 := work
	work2.Key = "lark:ev-code-2"
	if err := s.deliverExternalWatches(t.Context(), st, time.Now().UTC(), work2, []w.ExternalWatch{watch}); err == nil {
		t.Fatal("expected error when explicit coding target session fails")
	}
	mu.Lock()
	afterFail := append([]string(nil), calls...)
	mu.Unlock()
	if len(afterFail) != 1 || afterFail[0] != "box-1:"+DeviceSessionSendOnce {
		t.Fatalf("unexpected fallback calls after explicit target failure: %v", afterFail)
	}
}

func TestDeliverExternalWatchWakeExplicitAssistantTargetDoesNotOpenNewChat(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var failSend bool
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"srv": {{MachineID: "srv", SessionID: "assistant-target", Assistant: true, Status: proto.StatusIdle}},
	}
	over := &hubOver{
		Hub: hub,
		deviceCall: func(_ context.Context, p DeviceCall) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			if p.Method == DeviceAssistantSend {
				calls = append(calls, p.Device+":"+p.Method)
				if failSend {
					return nil, errors.Join(rpc.ErrNotSent, errors.New("session not found"))
				}
				return json.RawMessage(`{}`), nil
			}
			return hub.DeviceCall(context.Background(), p)
		},
	}
	s := New(Options{Hub: over, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
	watch := w.ExternalWatch{
		ID:              "watch_target_asst",
		Title:           "Alice -> assistant",
		ExternalRef:     w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_alice"}},
		OnMatch:         w.ExternalWatchActionWake,
		Status:          w.ExternalWatchActive,
		MachineID:       "srv",
		SessionID:       "main",
		TargetMachineID: "srv",
		TargetSessionID: "assistant-target",
		Instruction:     "Handle Alice message",
	}
	work := w.ExternalInboxWork{
		ExternalInboxEvent: w.ExternalInboxEvent{
			Key:     "lark:ev-asst-1",
			Ref:     watch.ExternalRef,
			Title:   "Alice ping",
			Summary: "quick check",
			Senders: []string{"Alice"},
		},
	}
	st := newFakeExternalWatchInboxStore(watch)
	if err := s.deliverExternalWatches(t.Context(), st, time.Now().UTC(), work, []w.ExternalWatch{watch}); err != nil {
		t.Fatalf("explicit assistant target wake failed: %v", err)
	}
	mu.Lock()
	gotCalls := append([]string(nil), calls...)
	calls = nil
	failSend = true
	mu.Unlock()
	if len(gotCalls) != 1 || gotCalls[0] != "srv:"+DeviceAssistantSend {
		t.Fatalf("calls = %v, want [srv:%s]", gotCalls, DeviceAssistantSend)
	}

	work2 := work
	work2.Key = "lark:ev-asst-2"
	if err := s.deliverExternalWatches(t.Context(), st, time.Now().UTC(), work2, []w.ExternalWatch{watch}); err == nil {
		t.Fatal("expected error when explicit assistant target fails")
	}
	mu.Lock()
	afterFail := append([]string(nil), calls...)
	mu.Unlock()
	if len(afterFail) != 1 || afterFail[0] != "srv:"+DeviceAssistantSend {
		t.Fatalf("unexpected fallback calls after explicit assistant target failure: %v", afterFail)
	}
}
