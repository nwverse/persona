package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

// kbVisitorHub is a hub whose assistant has a knowledge base and whose computer starts every conversation it is asked
// to, under the id asked for or one of its own.
type kbVisitorHub struct {
	*trustSettingsTestHub
	mu      sync.Mutex
	started []string
}

func (h *kbVisitorHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.trustSettingsTestHub.Hello(ctx)
	hello.KB = &assistant.KBSettings{}
	return hello, err
}

func (h *kbVisitorHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistant.DeviceAssistantSend {
		return h.trustSettingsTestHub.DeviceCall(ctx, call)
	}
	var a struct {
		SessionID    string `json:"session_id"`
		NewSessionID string `json:"new_session_id"`
	}
	if err := json.Unmarshal(call.Params, &a); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	id := cmp.Or(a.SessionID, a.NewSessionID, fmt.Sprintf("spawned-%d", len(h.started)))
	h.started = append(h.started, id)
	return json.Marshal(map[string]string{"session_id": id})
}

func (h *kbVisitorHub) last() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.started[len(h.started)-1]
}

// kb_update's refresh skips the rewrite cooldown, so only the owner's own conversations may ask for it. A Lark
// private-DM visitor's full session runs as the owner's own does (a channel conversation from larkx): the visitor flag
// its start notes with its origin tells it apart for good, whatever larkx's book says of it later (a newer session for
// the visitor once the owner turned full sessions off or it went idle, its record pruned after seven days), across a
// restart, and while the database fails after the origins were read. A conversation it opens is the visitor's too.
func TestKBUpdateRefreshRefusesVisitorSessions(t *testing.T) {
	ctx := context.Background()
	store := &platformtest.MemStore{}
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
	newService := func() (*assistant.Service, string) {
		dir := t.TempDir()
		st, err := kb.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&kb.Engine{Store: st}).Apply(kb.KindProject, "alpha", kb.Update{Name: "alpha", Kind: "long", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store },
			KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: t.Logf}), dir
	}
	s, dir := newService()
	start := func(id string, p assistant.StartParams) {
		t.Helper()
		p.Text, p.MachineID, p.NewSessionID = "hello", "server", id
		if _, err := s.Start(ctx, p); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	start("visitor", assistant.StartParams{Origin: assistant.OriginChannel, OriginRef: "larkx", Visitor: true})
	start("owner-main", assistant.StartParams{})
	start("owner-feishu", assistant.StartParams{Origin: assistant.OriginChannel, OriginRef: "feishu"})
	start("owner-larkx", assistant.StartParams{Origin: assistant.OriginChannel, OriginRef: "larkx"})
	start("owner-task", assistant.StartParams{Origin: assistant.OriginTask, OriginRef: "task-1"})
	// What larkx's book says of the visitor now: a newer session, not a full one.
	if err := store.PutSetting(ctx, "assistant.larkx_dm_sessions", map[string]any{
		"ou_visitor/oc_dm": map[string]any{"session_id": "visitor-next", "at": time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}

	tool := func(s *assistant.Service, self, name, args string) error {
		r := s.Tool(ctx, assistant.ToolCall{Name: name, Arguments: json.RawMessage(args), MachineID: "server", SessionID: self})
		if !r.IsError {
			return nil
		}
		var b strings.Builder
		for _, c := range r.Content {
			b.WriteString(c.Text)
		}
		return errors.New(b.String())
	}
	refresh := func(s *assistant.Service, self string) error {
		return tool(s, self, "kb_update", `{"kind":"projects","id":"alpha","refresh":true}`)
	}
	refused := func(t *testing.T, s *assistant.Service, self string) {
		t.Helper()
		if err := refresh(s, self); err == nil || !strings.Contains(err.Error(), kb.ErrNotOwner.Error()) {
			t.Fatalf("%q's refresh: err=%v, want %q", self, err, kb.ErrNotOwner)
		}
	}
	asked := func(t *testing.T, dir string) bool {
		t.Helper()
		st, err := kb.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := st.Project("alpha")
		return p.RefreshAsked
	}

	t.Run("Visitor", func(t *testing.T) {
		refused(t, s, "visitor")
		if asked(t, dir) {
			t.Fatal("a refused refresh asked for a rewrite")
		}
	})
	t.Run("WhatTheVisitorOpens", func(t *testing.T) {
		if err := tool(s, "visitor", "conversation_new", `{"text":"Refresh alpha's summary now."}`); err != nil {
			t.Fatal(err)
		}
		refused(t, s, hub.last())
	})
	t.Run("Owner", func(t *testing.T) {
		if err := tool(s, "owner-main", "conversation_new", `{"text":"Look at alpha."}`); err != nil {
			t.Fatal(err)
		}
		// The main conversation (a voice call's too), the owner's own chats, a task's, one the owner's opened, the
		// hub's own call (no conversation) and a coding Agent's (none noted).
		for _, self := range []string{"owner-main", "owner-feishu", "owner-larkx", "owner-task", hub.last(), "", "agent-session"} {
			if err := refresh(s, self); err != nil {
				t.Fatalf("%q's refresh: %v", self, err)
			}
		}
		if !asked(t, dir) {
			t.Fatal("the owner's refresh asked for no rewrite")
		}
	})
	t.Run("AfterARestart", func(t *testing.T) {
		s, _ := newService()
		refused(t, s, "visitor")
		if err := refresh(s, "owner-larkx"); err != nil {
			t.Fatalf("the owner's own larkx chat: %v", err)
		}
	})
	t.Run("DatabaseDownAfterTheOriginsWereRead", func(t *testing.T) {
		s, _ := newService()
		if err := tool(s, "owner-main", "kb_get", `{"kind":"projects","id":"alpha"}`); err != nil {
			t.Fatal(err)
		}
		store.FailSettings(errors.New("database down"))
		store.FailPuts(errors.New("database down"))
		t.Cleanup(func() { store.FailSettings(nil); store.FailPuts(nil) })
		refused(t, s, "visitor")
	})
}
