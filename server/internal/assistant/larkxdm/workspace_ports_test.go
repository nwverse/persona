package larkxdm

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type raceWorkspaceHost struct {
	testHost
	appCalls  atomic.Int64
	stopCalls atomic.Int64
}

func (h *raceWorkspaceHost) AppCall(_ context.Context, _, method string, params, out any) error {
	if method == "plugins.larkx_dm_workspace" {
		h.appCalls.Add(1)
		var req assistantwire.LarkxWorkspaceRequest
		if b, _ := json.Marshal(params); json.Unmarshal(b, &req) == nil && req.Action == "check" {
			return nil
		}
		if r, ok := out.(*assistantwire.LarkxWorkspaceResponse); ok {
			r.Text = "ok"
		}
	}
	return nil
}

func (h *raceWorkspaceHost) StopGuestSession(context.Context, string, string) bool {
	h.stopCalls.Add(1)
	return true
}

func TestWorkspaceAndThreadBinderNotAssertedImplicitlyFromHost(t *testing.T) {
	ctx := t.Context()
	h := &raceWorkspaceHost{testHost: testHost{store: &testStore{}}}
	s := &Service{newID: h.allocSessionID}
	// Deliberately bind only Host without WithWorkspaceHost or WithThreadBinder.
	s.Bind(h)

	rec := &record{
		Key: "u_guest/oc_dm", ChatID: "oc_dm", SenderID: "u_guest", MachineID: "mac",
		SessionID: "sess_dm", RequestID: "om_1", State: stateAsked, Mode: "all_confirm",
		Review: "rules", At: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		WorkspaceRevision: "rev-1",
	}
	b := s.larkxDMBook()
	b.records = map[string]*record{rec.Key: rec}
	b.loaded = true
	if err := b.save(ctx, h); err != nil {
		t.Fatal(err)
	}

	// WorkspaceTools must not expose workspace tools without explicit WithWorkspaceHost.
	tools := s.WorkspaceTools(ctx, rec.Key, rec.SessionID)
	for _, tool := range tools {
		if strings.HasPrefix(tool.Name, "workspace_") {
			t.Fatalf("unexpected workspace tool %q without WithWorkspaceHost", tool.Name)
		}
	}

	// WorkspaceRead fails closed without invoking host.AppCall.
	res := s.WorkspaceRead(ctx, rec.Key, rec.SessionID, "workspace_log_read", wsArgs(t, rec.RequestID, "example_repo"))
	if !res.IsError || !containsText(res, "workspace read is unavailable") {
		t.Fatalf("WorkspaceRead without WithWorkspaceHost = %+v, want unavailable error", res)
	}

	// RevokeWorkspace refuses cleanly without invoking host.StopGuestSession.
	if err := s.RevokeWorkspace(ctx, assistantwire.LarkxWorkspaceRevoke{
		SenderID: assistantwire.LarkxDMSenderID(rec.SenderID), ChatID: assistantwire.LarkxDMRequestChatID(rec.ChatID),
	}); err == nil || !strings.Contains(err.Error(), "workspace host unavailable") {
		t.Fatalf("RevokeWorkspace without WithWorkspaceHost = %v, want workspace host unavailable", err)
	}

	// Failed visitor start must not implicitly assert WorkspaceHost to call StopGuestSession.
	_, _, err := s.KeepStart(ctx, "", "", "mac", "session.start", map[string]any{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := func(string) (bool, error) { return false, nil }
	if _, err := s.KeepAnswer(ctx, "root", "mac", "session.start", map[string]any{"launcher": "claude", "session_id": "given-1"},
		json.RawMessage(`{"session":{"session_id":"ambiguous-1"}}`), nil, known); err == nil {
		t.Fatal("expected ambiguous visitor start refusal")
	}

	// Full-session start must not implicitly assert FullSessionThreadBinder.
	turn := basePhase1Turn()
	turn.FullSession = true
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("full session start failed: %v", err)
	}

	if h.appCalls.Load() != 0 || h.stopCalls.Load() != 0 || len(h.threadBindings) != 0 {
		t.Fatalf("implicit host methods called: appCalls=%d stopCalls=%d threadBindings=%d",
			h.appCalls.Load(), h.stopCalls.Load(), len(h.threadBindings))
	}
}

func TestExplicitWorkspaceHostConcurrentRace(t *testing.T) {
	ctx := t.Context()
	h := &raceWorkspaceHost{testHost: testHost{store: &testStore{}}}
	s := &Service{newID: h.allocSessionID}
	s.Bind(h, WithWorkspaceHost(h), WithThreadBinder(h))

	rec := &record{
		Key: "u_guest/oc_dm", ChatID: "oc_dm", SenderID: "u_guest", MachineID: "mac",
		SessionID: "sess_dm", RequestID: "om_1", State: stateAsked, Mode: "all_confirm",
		Review: "rules", At: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		WorkspaceRevision: "rev-1",
	}
	b := s.larkxDMBook()
	b.records = map[string]*record{rec.Key: rec}
	b.loaded = true
	if err := b.save(ctx, h); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			tools := s.WorkspaceTools(ctx, rec.Key, rec.SessionID)
			found := false
			for _, tool := range tools {
				if strings.HasPrefix(tool.Name, "workspace_") {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("expected workspace tools when WithWorkspaceHost is bound")
			}
		})
	}
	wg.Wait()
	if h.appCalls.Load() != 6 {
		t.Fatalf("workspace check calls = %d, want 6", h.appCalls.Load())
	}
}
