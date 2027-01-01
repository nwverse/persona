package kbtools

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// Creating a project goes through the create-only validation, which rejects any non-nil LockLists. The kb_update
// default that locks a whole list when no lock field is sent must not be injected on the create path.
func TestKBUpdateCreateProjectAcceptsNoLockLists(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	out, err := New(h).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"alpha","create":true,"op_id":"op-alpha-1","name":"Alpha Core"}`))
	if err != nil {
		t.Fatalf("create project: err=%v\nout=%s", err, out)
	}
	p, ok := h.e.Store.Project("alpha")
	if !ok {
		t.Fatal("project alpha was not created")
	}
	if p.Name != "Alpha Core" {
		t.Fatalf("name=%q, want Alpha Core", p.Name)
	}
}

// On an existing project the default injection stays as it was: a removal without lock_lists leaves the list
// unlocked, and an explicit lock_lists:true still locks the whole list.
func TestKBUpdateExistingProjectLockListsDefaultUnchanged(t *testing.T) {
	h := newHost(t)
	ctx := context.Background()
	for _, id := range []string{"chat-a", "chat-b"} {
		if err := h.e.Store.PutChat(&kb.Chat{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	if err := h.e.Store.PutProject(&kb.Project{Slug: "garden", Name: "Garden", Status: "active", Chats: []string{"chat-a", "chat-b"}, Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	locked := func() []string {
		t.Helper()
		p, ok := h.e.Store.Project("garden")
		if !ok {
			t.Fatal("no project garden")
		}
		return p.LockedFields
	}

	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"garden","remove_chats":["chat-a"]}`)); err != nil {
		t.Fatal(err)
	}
	if got := locked(); slices.Contains(got, "chats") {
		t.Fatalf("a removal without lock_lists locked the list: %q", got)
	}
	if _, err := New(h).Tool(ctx, "kb_update", json.RawMessage(`{"kind":"projects","id":"garden","remove_chats":["chat-b"],"lock_lists":true}`)); err != nil {
		t.Fatal(err)
	}
	if got := locked(); !slices.Contains(got, "chats") {
		t.Fatalf("an explicit lock_lists:true did not lock the list: %q", got)
	}
}
