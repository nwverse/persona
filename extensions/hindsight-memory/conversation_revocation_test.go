package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type partialRescan struct {
	conversationFixture
	scans int
}

func (h *partialRescan) AssistantConversations(_ context.Context, _ wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error) {
	h.scans++
	rows := []wire.AssistantConversation{{ID: "live", Project: "atlas", Origin: "user"}}
	if h.scans == 1 {
		rows = append(rows, wire.AssistantConversation{ID: "old", Project: "blocked", Origin: "user"})
	}
	return wire.AssistantConversationsResult{Items: rows}, nil
}
func TestConversationExclusionSurvivesPartialRescan(t *testing.T) {
	h := &partialRescan{conversationFixture: conversationFixture{messages: []wire.AssistantMessage{{Role: "user", Text: "visible"}}}}
	in := wildcardInput(t)
	in.Forget = []string{"permanent"}
	in.Root = t.TempDir()
	saveProject(t, in.Root, "old", "atlas")
	saveProject(t, in.Root, "cold", "atlas")
	var sent conversationInput
	c := conversations{input: in, run: func(_ context.Context, v conversationInput) ([]labeledEntry, error) { sent = v; return nil, nil }}
	if err := c.sync(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if h.scans != 2 || len(sent.Rows) != 1 || sent.Rows[0].ID != "live" {
		t.Fatal("did not exercise the second scan")
	}
	if !slices.Contains(sent.Forget, "old") || !slices.Contains(sent.Forget, "permanent") || slices.Contains(sent.Forget, "cold") {
		t.Fatalf("wrong removal set: %v", sent.Forget)
	}
	if !slices.Equal(c.input.Forget, []string{"permanent"}) {
		t.Fatal("mutated static configuration")
	}
}

func TestConversationRevokedConversationCannotReturnOnPageTwo(t *testing.T) {
	f, e := newFake(t)
	e.mu = &sync.RWMutex{}
	seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
	p := entriesV2Params("", []string{"atlas"}, "question")
	p.Scope, p.Visibility, p.Project, p.CallerScene = "owner", "private", "atlas", "owner_leader"
	p.Limit = 1
	in := wildcardInput(t)
	in.Root = t.TempDir()
	saveProject(t, in.Root, "old", "atlas")
	revoked := false
	c := &conversations{input: in}
	c.run = func(_ context.Context, v conversationInput) ([]labeledEntry, error) {
		if v.Query == "" {
			revoked = slices.Contains(v.Forget, "old")
			return nil, nil
		}
		hit := func(id string) labeledEntry {
			return labeledEntry{MemoryEntry: wire.MemoryEntry{ID: "conversation-" + id, Text: id, SourceRef: "conversation:" + id}, entryLabels: entryLabels{"main", "atlas", "private"}}
		}
		rows := []labeledEntry{hit("first")}
		if !revoked {
			rows = append(rows, hit("old"))
		}
		return rows, nil
	}
	e.cfg.conversations = c
	e.cfg.ConversationEnabled = true
	e.cfg.Projects, e.cfg.Excluded = in.Projects, in.Excluded
	// Check the same page while the grant is still live. Start a separate
	// read for revocation in case the provider consumes a cursor on use.
	control, err := e.answerEntries(t.Context(), p)
	if err != nil || control.After == "" {
		t.Fatalf("missing control cursor: %v", err)
	}
	p.After = control.After
	second, err := e.answerEntries(t.Context(), p)
	if err != nil || len(second.Entries) != 1 || second.Entries[0].SourceRef != "conversation:old" {
		t.Fatalf("live second page unavailable: %v", err)
	}
	p.After = ""
	first, err := e.answerEntries(t.Context(), p)
	if err != nil || len(first.Entries) != 1 || first.Entries[0].Text != "first" || first.After == "" {
		t.Fatalf("missing held answer: %v", err)
	}
	h := conversationFixture{rows: []wire.AssistantConversation{{ID: "old", Origin: "user", Project: "blocked"}}}
	if err := c.sync(t.Context(), h); err != nil || !revoked {
		t.Fatalf("revoke failed: %v", err)
	}
	p.After = first.After
	page, err := e.answerEntries(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), "Memory cursor is invalid or stale.") || len(page.Entries) != 0 {
		t.Fatalf("revoked cursor returned %d entries, error %v", len(page.Entries), err)
	}
	p.After = ""
	fresh, err := e.answerEntries(t.Context(), p)
	if err != nil || len(fresh.Entries) != 1 || fresh.Entries[0].Text != "first" {
		t.Fatalf("fresh read lost live entry: %v", err)
	}
}

func TestWorkerMainDuringRead(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		f, e := newFake(t)
		e.mu = &sync.RWMutex{}
		seedReadDocs(t, f, e, []seedReadDoc{{source: "project:atlas", text: "standing"}})
		c := &conversations{input: conversationInput{Projects: []string{"atlas"}}}
		c.run = func(_ context.Context, v conversationInput) ([]labeledEntry, error) {
			if v.Query == "" || !slices.Equal(v.Worker, []string{""}) {
				return nil, nil
			}
			h := conversationFixture{rows: []wire.AssistantConversation{{Origin: "user", ID: "root", Main: true}}}
			if !revoke {
				h.messages = []wire.AssistantMessage{{Role: "user", Text: "first"}, {Role: "user", Text: "second"}}
			}
			if err := c.sync(t.Context(), h); err != nil {
				t.Error(err)
			}
			return []labeledEntry{{MemoryEntry: wire.MemoryEntry{ID: "conversation-root", Text: "blue", SourceRef: "conversation:root"}, entryLabels: entryLabels{"main", "", "shared"}}}, nil
		}
		e.cfg.conversations = c
		e.cfg.ConversationEnabled = true
		p := entriesV2Params("", []string{"atlas"}, "question")
		p.Project, p.Scope, p.Visibility, p.CallerScene = "atlas", "worker", "shared", "work_space"
		p.IncludeOwnerMain = true
		res, err := e.answerEntries(t.Context(), p)
		found := slices.ContainsFunc(res.Entries, func(m wire.MemoryEntry) bool { return m.SourceRef == "conversation:root" })
		if found == revoke || (!revoke && err != nil) {
			t.Fatalf("revoked=%v found=%v err=%v", revoke, found, err)
		}
	}
}
