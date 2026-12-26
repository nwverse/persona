//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type personaScopeHub struct {
	mu       sync.Mutex
	features assistantwire.FeishuFeatures
	posted   []map[string]any
	postCh   chan map[string]any
	statusCh chan struct{}
	seq      int
}

func newPersonaScopeHub(features assistantwire.FeishuFeatures) *personaScopeHub {
	return &personaScopeHub{
		features: features,
		postCh:   make(chan map[string]any, 32),
		statusCh: make(chan struct{}, 64),
	}
}

func (h *personaScopeHub) setFeatures(f assistantwire.FeishuFeatures) {
	h.mu.Lock()
	h.features = f
	h.mu.Unlock()
}

func (h *personaScopeHub) waitStatus(t *testing.T, label string) {
	t.Helper()
	select {
	case <-h.statusCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Feishu status check: %s", label)
	}
}

func (h *personaScopeHub) drainStatus() {
	for {
		select {
		case <-h.statusCh:
		default:
			return
		}
	}
}

func (h *personaScopeHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "mac"}}, nil
}

func (h *personaScopeHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *personaScopeHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuStatusGet:
		select {
		case h.statusCh <- struct{}{}:
		default:
		}
		return json.Marshal(assistantwire.FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
			Features: h.features,
		})
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuPost:
		var m map[string]any
		_ = json.Unmarshal(call.Params, &m)
		h.seq++
		h.posted = append(h.posted, m)
		h.postCh <- m
		return json.Marshal(map[string]any{"message_id": fmt.Sprintf("om_card_%d", h.seq)})
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuUpdateCard:
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*personaScopeHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*personaScopeHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*personaScopeHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*personaScopeHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*personaScopeHub) Tell(string, any) error                                   { return nil }
func (*personaScopeHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *personaScopeHub) postCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.posted)
}

func (h *personaScopeHub) waitPost(t *testing.T, label string) map[string]any {
	t.Helper()
	select {
	case m := <-h.postCh:
		return m
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Feishu post: %s", label)
		return nil
	}
}

type personaScopeStore struct {
	*platformtest.MemStore
	mu      sync.Mutex
	custody map[[2]string]db.CustodyRow
}

func (s *personaScopeStore) PutCustody(_ context.Context, r db.CustodyRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.custody == nil {
		s.custody = map[[2]string]db.CustodyRow{}
	}
	s.custody[[2]string{r.ChildMachine, r.ChildSession}] = r
	return nil
}

func (s *personaScopeStore) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.custody[[2]string{machine, session}]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func newPersonaScopeService(t *testing.T, h *personaScopeHub, st *personaScopeStore) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		Hub:   h,
		Store: func() assistant.Store { return st },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s
}

func TestFeishuPersonaCardsEndToEndScopeAndDelayedOwnership(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	st := &personaScopeStore{MemStore: &platformtest.MemStore{}}
	// Manager durable launch record for a Persona-launched task outside Feishu.
	resolvedRaw, _ := json.Marshal(assistantwire.ResolvedLaunchWire{Runtime: "claude", Machine: "mac"})
	_ = st.PutCustody(ctx, db.CustodyRow{
		ChildMachine: "mac", ChildSession: "persona-launched",
		ParentKind: db.CustodyParentConversation, ParentSession: "main-conv",
		Origin: "assistant_start", TodoID: "todo_1", ResolvedLaunch: resolvedRaw,
	})
	// Manual todo link without ResolvedLaunch must NOT mark an independently opened desktop session.
	_ = st.PutCustody(ctx, db.CustodyRow{
		ChildMachine: "mac", ChildSession: "desktop-manual",
		ParentKind: db.CustodyParentConversation, ParentSession: "main-conv",
		Origin: "todo", TodoID: "todo_2",
	})

	h := newPersonaScopeHub(assistantwire.FeishuFeatures{Main: true, Cards: true, PersonaCards: true, AllCards: false})
	s := newPersonaScopeService(t, h, st)

	// 1. Persona-launched task outside Feishu sends Question, Plan, and Permission cards with existing controls.
	for _, tc := range []struct {
		ix   proto.Interaction
		want []string
	}{
		{
			ix: proto.Interaction{
				ID: "ix_q", Kind: proto.IxQuestion, MachineID: "mac", SessionID: "persona-launched", CreatedAt: t0,
				Questions: []proto.Question{{Question: "Ship scope?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
			},
			want: []string{"Yes", "No", `"q_submit"`},
		},
		{
			ix: proto.Interaction{
				ID: "ix_plan", Kind: proto.IxPlan, MachineID: "mac", SessionID: "persona-launched", CreatedAt: t0.Add(time.Second),
				Plan: "1. Enable opt-in scope\n2. Run checks",
			},
			want: []string{`"bypassPermissions"`, `"acceptEdits"`, `"plan_reject"`},
		},
		{
			ix: proto.Interaction{
				ID: "ix_perm", Kind: proto.IxPermission, MachineID: "mac", SessionID: "persona-launched", CreatedAt: t0.Add(2 * time.Second),
				ToolName: "Bash", Summary: "go test ./...",
			},
			want: []string{`"allow":"1"`, `"allow":"0"`},
		},
	} {
		s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: tc.ix})
		post := h.waitPost(t, tc.ix.ID)
		cardJSON, _ := post["card"].(string)
		for _, needle := range tc.want {
			if !strings.Contains(cardJSON, needle) {
				t.Fatalf("%s card missing %q: %s", tc.ix.ID, needle, cardJSON)
			}
		}
	}

	// 2. Independently opened desktop session on the SAME computer, unverified session, and private card stay out of Feishu.
	h.drainStatus()
	s.SessionsChanged(ctx, assistant.DeviceSessions{
		MachineID: "mac",
		Connected: t0,
		Sessions: []proto.Session{
			{SessionID: "desktop-manual", StartedByPersona: false},
			{SessionID: "delayed-persona", StartedByPersona: false},
		},
	})
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: proto.Interaction{
		ID: "ix_desktop", Kind: proto.IxPermission, MachineID: "mac", SessionID: "desktop-manual",
		ToolName: "Bash", Summary: "ls", CreatedAt: t0.Add(3 * time.Second),
	}})
	h.waitStatus(t, "ix_desktop")
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: proto.Interaction{
		ID: "ix_unverified", Kind: proto.IxPermission, MachineID: "mac", SessionID: "unlisted-session",
		ToolName: "Bash", Summary: "pwd", CreatedAt: t0.Add(4 * time.Second),
	}})
	h.waitStatus(t, "ix_unverified")
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: proto.Interaction{
		ID: "ix_private", Kind: proto.IxQuestion, MachineID: "mac", SessionID: "persona-launched",
		Private: true, Questions: []proto.Question{{Question: "Private?"}}, CreatedAt: t0.Add(5 * time.Second),
	}})
	h.waitStatus(t, "ix_private")
	// Delayed session starts unverified -> must stay out of Feishu until verified.
	delayedIx := proto.Interaction{
		ID: "ix_delayed", Kind: proto.IxPermission, MachineID: "mac", SessionID: "delayed-persona",
		ToolName: "Bash", Summary: "git status", CreatedAt: t0.Add(6 * time.Second),
	}
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: delayedIx})
	h.waitStatus(t, "ix_delayed_initial")
	// Ended interaction must never post even when delayed ownership arrives later.
	endedIx := proto.Interaction{
		ID: "ix_ended_before_verify", Kind: proto.IxPermission, MachineID: "mac", SessionID: "delayed-ended",
		ToolName: "Bash", Summary: "git diff", CreatedAt: t0.Add(7 * time.Second),
	}
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: endedIx})
	h.waitStatus(t, "ix_ended_before_verify")
	s.InteractionEnded(ctx, assistant.InteractionEnded{Interaction: endedIx})

	// 3. Delayed ownership update verifies delayed-persona and delayed-ended while desktop-manual stays false.
	s.SessionsChanged(ctx, assistant.DeviceSessions{
		MachineID: "mac",
		Connected: t0,
		Sessions: []proto.Session{
			{SessionID: "persona-launched", StartedByPersona: true},
			{SessionID: "delayed-persona", StartedByPersona: true},
			{SessionID: "delayed-ended", StartedByPersona: true},
			{SessionID: "desktop-manual", StartedByPersona: false},
		},
	})
	delayedPost := h.waitPost(t, "ix_delayed")
	if cardJSON, _ := delayedPost["card"].(string); !strings.Contains(cardJSON, "ix_delayed") {
		t.Fatalf("expected delayed card ix_delayed, got %s", cardJSON)
	}

	// Repeat the delayed ownership update; neither persona-launched nor delayed-persona may duplicate.
	s.SessionsChanged(ctx, assistant.DeviceSessions{
		MachineID: "mac",
		Connected: t0,
		Sessions: []proto.Session{
			{SessionID: "persona-launched", StartedByPersona: true},
			{SessionID: "delayed-persona", StartedByPersona: true},
			{SessionID: "desktop-manual", StartedByPersona: false},
		},
	})

	// 4. Reversibility: turning persona_cards back off stops admitting new Persona-launched tasks.
	h.drainStatus()
	h.setFeatures(assistantwire.FeishuFeatures{Main: true, Cards: true, PersonaCards: false, AllCards: false})
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: proto.Interaction{
		ID: "ix_after_off", Kind: proto.IxPermission, MachineID: "mac", SessionID: "persona-launched",
		ToolName: "Bash", Summary: "echo off", CreatedAt: t0.Add(8 * time.Second),
	}})
	h.waitStatus(t, "ix_after_off")

	// Confirm all_cards=true backward compatibility by admitting desktop-manual once all_cards is enabled.
	if got := h.postCount(); got != 4 {
		t.Fatalf("posts before all_cards = %d, want 4 (ix_q, ix_plan, ix_perm, ix_delayed)", got)
	}
	h.setFeatures(assistantwire.FeishuFeatures{Main: true, Cards: true, PersonaCards: false, AllCards: true})
	s.InteractionAnnounced(ctx, assistant.InteractionAnnounced{Interaction: proto.Interaction{
		ID: "ix_all_cards", Kind: proto.IxPermission, MachineID: "mac", SessionID: "desktop-manual",
		ToolName: "Bash", Summary: "echo all", CreatedAt: t0.Add(9 * time.Second),
	}})
	allPost := h.waitPost(t, "ix_all_cards")
	if cardJSON, _ := allPost["card"].(string); !strings.Contains(cardJSON, "ix_all_cards") {
		t.Fatalf("expected ix_all_cards under all_cards=true, got %s", cardJSON)
	}
	if got := h.postCount(); got != 5 {
		t.Fatalf("total posts = %d, want 5", got)
	}
}
