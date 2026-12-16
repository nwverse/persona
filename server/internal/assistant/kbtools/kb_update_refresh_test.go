package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// kb_update's refresh skips the rewrite cooldown: the assistant's own conversation may ask for it; a conversation that
// writes to other people (the Inbox's, Lark /agent's), which what they wrote may steer, may not, and its merges only
// mark the projects.
func TestKBUpdateRefreshIsTheOwnersConversations(t *testing.T) {
	put := func(t *testing.T, h *fakeHost, slugs ...string) {
		t.Helper()
		now := time.Now().UTC()
		for _, slug := range slugs {
			if err := h.e.Store.PutProject(&kb.Project{Slug: slug, Name: slug, Kind: "long", Status: "active", Created: now.Add(-time.Hour), Updated: now, RewrittenAt: now}); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("Owner", func(t *testing.T) {
		h := newHost(t)
		put(t, h, "alpha")
		if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(`{"kind":"projects","id":"alpha","refresh":true}`)); err != nil {
			t.Fatal(err)
		}
		if p, _ := h.e.Store.Project("alpha"); !p.Dirty || !p.RefreshAsked {
			t.Fatalf("the owner's refresh: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
		}
	})
	t.Run("Outward", func(t *testing.T) {
		h := newHost(t)
		h.outward = true
		put(t, h, "beta", "beta-tmp")
		_, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(`{"kind":"projects","id":"beta","refresh":true}`))
		if !errors.Is(err, kb.ErrNotOwner) {
			t.Fatalf("an outward conversation's refresh: err=%v, want kb.ErrNotOwner", err)
		}
		if p, _ := h.e.Store.Project("beta"); p.Dirty || p.RefreshAsked {
			t.Fatalf("a refused refresh marked the project: dirty=%v refresh_asked=%v", p.Dirty, p.RefreshAsked)
		}
		if _, err := New(h).Tool(context.Background(), "kb_update", json.RawMessage(`{"kind":"projects","id":"beta-tmp","merge_into":"beta"}`)); err != nil {
			t.Fatal(err)
		}
		if p, _ := h.e.Store.Project("beta"); !p.Dirty || p.RefreshAsked {
			t.Fatalf("an outward conversation's merge: dirty=%v refresh_asked=%v, want true and false", p.Dirty, p.RefreshAsked)
		}
	})
}
