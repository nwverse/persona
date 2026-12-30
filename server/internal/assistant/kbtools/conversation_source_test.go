package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *fakeHost) SessionPlaces(ctx context.Context, ids []wireids.SessionID) (assistantwire.AssistantSessionPlacesResult, error) {
	lookup := func(machine, id string) (*db.LogicalConversation, error) {
		var row db.LogicalConversation
		row.MachineID, row.SessionID = machine, "work"
		if id == "ambiguous" || machine == "a" && (id == "work" || id == "old" || id == "new") {
			return &row, nil
		}
		return nil, nil
	}
	places := func(context.Context, []string) (map[string]string, map[string]string) {
		return map[string]string{"room": "private"}, map[string]string{"work": "atlas", "other": "garden"}
	}
	return conversationhistory.NewOptions(false, []string{"a", "b"}, nil, nil, nil).Logical(lookup, nil).Places(places).Read(time.Time{}, time.Time{}, 0, 0, "main").SessionPlaces(ctx, ids)
}

func TestConversationMemorySources(t *testing.T) {
	h := newHost(t)
	for _, slug := range []string{"atlas", "garden"} {
		if _, err := h.e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Summary: "Use blue for delivery."}}); err != nil {
			t.Fatal(err)
		}
	}
	const query = "Which color for warehouse delivery?"
	for _, tc := range []struct {
		name, caller, ref string
		refs              []string
		want              int
	}{
		{"owner", "main", "conversation:main", nil, 1},
		{"leader", "leader", "conversation:work", nil, 1},
		{"leader_other", "leader", "conversation:other", nil, 0},
		{"leader_mixed", "leader", "conversation:work", []string{"conversation:main"}, 0},
		{"ordinary", "ordinary", "conversation:main", nil, 0},
		{"worker", "worker", "conversation:work", nil, 1},
		{"segments", "worker", "conversation:old", []string{"conversation:new", "project:atlas"}, 1},
		{"worker_mixed", "worker", "conversation:work", []string{"conversation:other"}, 0},
		{"main_denied", "worker", "conversation:main", nil, 0},
		{"other_denied", "worker", "conversation:other", nil, 0},
		{"unknown", "worker", "conversation:unknown", nil, 0},
		{"ambiguous", "worker", "conversation:ambiguous", nil, 0},
		{"space", "worker", "conversation:room", nil, 0},
		{"outward", "outward", "conversation:work", nil, 0},
		{"published", "worker", "project:atlas", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.outward = tc.caller == "outward"
			ctx := WithMemoryPersonal(t.Context(), true)
			if tc.caller == "main" {
				ctx = WithOwnerMain(ctx)
			}
			if tc.caller == "leader" {
				ctx = WithMemoryProject(ctx, "atlas")
			}
			c := NewWithSync(h, semanticReadFunc(func(p wire.MemoryEntriesParams, private bool) []wire.MemoryEntriesResult {
				if tc.caller == "main" && p.CallerScene != wire.MemoryCallerSceneOwnerMain || tc.caller == "ordinary" && p.CallerScene == wire.MemoryCallerSceneOwnerMain || tc.caller == "leader" && p.CallerScene != wire.MemoryCallerSceneOwnerLeader {
					t.Errorf("unexpected scene %q", p.CallerScene)
				}
				row := wire.MemoryEntry{ID: "item", Text: "Use blue for delivery.", Status: "active", Layer: "fact", SourceRef: tc.ref, SourceRefs: tc.refs}
				return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{row}}}
			}))
			var got int
			if tc.caller == "worker" || tc.caller == "outward" {
				search := c.WorkerSearch(func(context.Context) (string, string) { return "task", "atlas" }, t.Logf)
				rows, _, _ := search(ctx, query)
				got = len(rows)
				opening, recheck := c.PrepareTaskHandoff(ctx, BeginWorkerHandoff(), nil, query, "", "atlas", "en", func(context.Context) bool { return true })
				if len(opening) != tc.want || tc.want == 1 && (recheck == nil || !recheck(ctx)) {
					t.Errorf("opening delivered %d, want %d with current grant", len(opening), tc.want)
				}
			} else {
				for _, entry := range c.MainFacts(ctx, query) {
					if entry.Assistant("").Text == "Use blue for delivery." {
						got++
					}
				}
			}
			if got != tc.want {
				t.Fatalf("delivered %d, want %d", got, tc.want)
			}
		})
	}
}

type movingConversationHost struct {
	*fakeHost
	moved bool
}

func (h *movingConversationHost) SessionPlaces(ctx context.Context, ids []wireids.SessionID) (assistantwire.AssistantSessionPlacesResult, error) {
	result, err := h.fakeHost.SessionPlaces(ctx, ids)
	if h.moved && len(result.Items) > 0 {
		result.Items[0].Project = "garden"
	}
	return result, err
}

func TestConversationHandoffRechecksProject(t *testing.T) {
	h := &movingConversationHost{fakeHost: newHost(t)}
	if _, err := h.e.ApplyUser(kb.KindProject, "atlas", kb.UserUpdate{Update: kb.Update{Summary: "Warehouse"}}); err != nil {
		t.Fatal(err)
	}
	c := NewWithSync(h, semanticReadFunc(func(wire.MemoryEntriesParams, bool) []wire.MemoryEntriesResult {
		row := wire.MemoryEntry{ID: "item", Text: "Use blue for delivery.", Status: "active", Layer: "fact", SourceRef: "conversation:work"}
		return []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{row}}}
	}))
	rows, check := c.PrepareTaskHandoff(t.Context(), BeginWorkerHandoff(), nil, "warehouse delivery", "", "atlas", "en", func(context.Context) bool { return true })
	if len(rows) != 1 || check == nil || !check(t.Context()) {
		t.Fatal("missing authorized opening")
	}
	h.outward = true
	if check(t.Context()) {
		t.Fatal("delivered after task became outward")
	}
	h.outward = false
	h.moved = true
	if check(t.Context()) {
		t.Fatal("delivered after the conversation changed projects")
	}
}
