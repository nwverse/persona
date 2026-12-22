package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type watchWakeNotOwnerErr struct{ s string }

func (e *watchWakeNotOwnerErr) Error() string { return e.s }

// TestWatchWakeFromNonOwnerIsNotOwnerPostgres is the end-to-end proof for #38382 outside the ratchet-counted
// assistant root package, using only the public API and a real Postgres. A Lark /agent (outward, non-owner)
// conversation creates a wake rule through watch_source and approves the card; the inbox worker then wakes a new
// conversation, and a kb_update summary refresh there must be refused as the non-owner (the rewrite cooldown).
func TestWatchWakeFromNonOwnerIsNotOwnerPostgres(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	ctx := t.Context()
	dsn := pooltest.Migrated(t, db.ManagerSet, true)
	database, _, _ := pooltest.OpenObserved(t, dsn)
	store := repositorystore.New(database)

	dir := t.TempDir()
	kbStore, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&kb.Engine{Store: kbStore}).Apply(kb.KindProject, "alpha", kb.Update{Name: "alpha", Kind: "long", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
	var ended atomic.Bool
	logf := func(format string, args ...any) {
		if !ended.Load() {
			t.Logf(format, args...)
		}
	}
	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: logf,
	})

	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	ran := make(chan struct{})
	t.Cleanup(func() {
		ended.Store(true)
		stop()
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
		}
	})

	tool := func(self, name, args string) proto.ToolResult {
		return s.Tool(ctx, assistant.ToolCall{Name: name, Arguments: json.RawMessage(args), MachineID: "server", SessionID: self})
	}
	text := func(r proto.ToolResult) string {
		var b strings.Builder
		for _, c := range r.Content {
			b.WriteString(c.Text)
		}
		return b.String()
	}

	// create runs watch_source from self and approves the permission card it opens.
	create := func(self, title string) {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- tool(self, "watch_source", `{"action":"create","title":"`+title+`","external_ref":{"provider":"github","container":{"kind":"repository","id":"example/repo"}},"keywords":["`+title+`"],"on_match":"wake","new_conversation":true,"instruction":"Summarize it","user_requested":true}`)
		}()
		select {
		case r := <-done:
			if r.IsError {
				t.Fatalf("%s create: %s", self, text(r))
			}
			return
		case card := <-hub.cards:
			yes := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &yes})
			if _, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s create: neither a result nor a card", self)
		}
		if r := <-done; r.IsError {
			t.Fatalf("%s create after the card: %s", self, text(r))
		}
	}

	// fire collects one release event whose title carries the keyword and returns the conversation the wake started.
	fire := func(keyword string) string {
		t.Helper()
		hub.mu.Lock()
		before := len(hub.started)
		hub.mu.Unlock()
		if err := s.InboxCollected(ctx, assistantwire.InboxRound{Sources: []assistantwire.InboxSource{{ID: "github", Things: []connector.InboxThing{{
			Thread: "example/repo#" + keyword, Last: "rel_" + keyword, URL: "https://github.com/example/repo/issues/1",
			Title: "Release " + keyword, Preview: "ready", Sender: "Maintainer", At: time.Now(),
		}}}}}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(40 * time.Second)
		for time.Now().Before(deadline) {
			hub.mu.Lock()
			started := slices.Clone(hub.started[before:])
			hub.mu.Unlock()
			if len(started) > 0 {
				return started[len(started)-1]
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no wake conversation started for %s", keyword)
		return ""
	}

	refresh := func(self string) error {
		if r := tool(self, "kb_update", `{"kind":"projects","id":"alpha","refresh":true}`); r.IsError {
			return &watchWakeNotOwnerErr{text(r)}
		}
		return nil
	}

	// A Lark /agent conversation is outward and therefore not the owner's.
	if _, err := s.Start(ctx, assistant.StartParams{Text: "hello", MachineID: "server", NewSessionID: "outward",
		Origin: assistant.OriginLarkAgent, OriginRef: "lark", OpenedBy: "lark"}); err != nil {
		t.Fatal(err)
	}
	if err := refresh("outward"); err == nil || !strings.Contains(err.Error(), kb.ErrNotOwner.Error()) {
		t.Fatalf("precondition: outward refresh err=%v, want %q", err, kb.ErrNotOwner)
	}

	create("outward", "alphaone")
	go func() { defer close(ran); s.Run(runCtx) }()

	woken := fire("alphaone")
	if err := refresh(woken); err == nil || !strings.Contains(err.Error(), kb.ErrNotOwner.Error()) {
		t.Fatalf("wake %s of a rule the non-owner outward conversation created: kb refresh err=%v, want %q", woken, err, kb.ErrNotOwner)
	}
}
