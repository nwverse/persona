package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

// A one-off schedule_followup needs no owner's approval, and its run starts a task conversation of its own (one that
// opens a new conversation, or one whose source conversation is gone): what a conversation that is not the owner's
// schedules is noted not the owner's, so that run may not ask kb_update for a refresh past the rewrite cooldown either,
// nor may a conversation it opens; an app's edit of the task keeps the note. The owner's own follow-up still asks.
func TestKBUpdateRefreshRefusesWhatOutwardConversationsSchedule(t *testing.T) {
	ctx := context.Background()
	store := &platformtest.MemStore{}
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true}),
		gone: map[string]bool{}}
	dir := t.TempDir()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&kb.Engine{Store: st}).Apply(kb.KindProject, "alpha", kb.Update{Name: "alpha", Kind: "long", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: dir}, Modules: []modapi.Module{}, Logf: t.Logf})
	tool := func(self, name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		r := s.Tool(ctx, assistant.ToolCall{Name: name, Arguments: raw, MachineID: "server", SessionID: self})
		var b strings.Builder
		for _, c := range r.Content {
			b.WriteString(c.Text)
		}
		if r.IsError {
			return "", errors.New(b.String())
		}
		return b.String(), nil
	}
	refresh := func(self string) error {
		_, err := tool(self, "kb_update", map[string]any{"kind": "projects", "id": "alpha", "refresh": true})
		return err
	}
	asked := func(t *testing.T) bool {
		t.Helper()
		st, err := kb.NewStore(dir) // as the knowledge base has it now
		if err != nil {
			t.Fatal(err)
		}
		p, _ := st.Project("alpha")
		return p.RefreshAsked
	}
	serve := func(t *testing.T, method, path string, body any) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(string(raw)))
		r.Header.Set(assistant.RoleHeader, "full")
		r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	type taskView struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Visitor bool   `json:"visitor"`
	}
	task := func(t *testing.T, title string) taskView {
		t.Helper()
		var list struct {
			Tasks []taskView `json:"tasks"`
		}
		if err := json.Unmarshal(serve(t, http.MethodGet, "/api/v1/assistant/tasks", nil), &list); err != nil {
			t.Fatal(err)
		}
		for _, v := range list.Tasks {
			if v.Title == title {
				return v
			}
		}
		t.Fatalf("no task %q in %+v", title, list.Tasks)
		return taskView{}
	}
	// followup is the one-off follow-up conversation self asks for; run runs task id now, as the app's Run now does,
	// and is the conversation the run started.
	followup := func(t *testing.T, self string, newConversation bool) taskView {
		t.Helper()
		title := "follow-up of " + self
		if _, err := tool(self, "schedule_followup", map[string]any{"at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			"title": title, "prompt": "Refresh alpha's summary now.", "new_conversation": newConversation}); err != nil {
			t.Fatalf("%q's schedule_followup: %v", self, err)
		}
		return task(t, title)
	}
	run := func(t *testing.T, id string) string {
		t.Helper()
		var run struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(serve(t, http.MethodPost, "/api/v1/assistant/tasks/"+id+"/run", nil), &run); err != nil || run.SessionID == "" {
			t.Fatalf("run %s: %+v %v", id, run, err)
		}
		return run.SessionID
	}
	schedule := func(t *testing.T, self string, newConversation bool) (string, taskView) {
		t.Helper()
		v := followup(t, self, newConversation)
		r := run(t, v.ID)
		if r == self {
			t.Fatalf("task %s ran in %q, its source", v.ID, self)
		}
		return r, v
	}
	refused := func(t *testing.T, self string) {
		t.Helper()
		if err := refresh(self); err == nil || !strings.Contains(err.Error(), kb.ErrNotOwner.Error()) {
			t.Fatalf("%q's refresh: err=%v, want %q", self, err, kb.ErrNotOwner)
		}
		if asked(t) {
			t.Fatalf("%q's refused refresh asked for a rewrite", self)
		}
	}
	start := func(t *testing.T, id string, p assistant.StartParams) string {
		t.Helper()
		p.Text, p.MachineID, p.NewSessionID = "hello", "server", id
		if _, err := s.Start(ctx, p); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
		return id
	}

	for _, c := range []struct {
		name string
		p    assistant.StartParams
	}{
		{"LarkAgent", assistant.StartParams{Origin: assistant.OriginLarkAgent, OriginRef: "lark", OpenedBy: "lark"}},
		{"Extension", assistant.StartParams{Origin: assistant.OriginExtension, OriginRef: "sample-ext", OpenedBy: "sample-ext"}},
		{"ExtensionOpenedUserOrigin", assistant.StartParams{OpenedBy: "sample-ext"}},
		{"LarkDMVisitorFullSession", assistant.StartParams{Origin: assistant.OriginChannel, OriginRef: "larkx", Visitor: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			self := start(t, "sched-"+c.name, c.p)
			refused(t, self)
			run, v := schedule(t, self, true)
			refused(t, run)
			if !v.Visitor {
				t.Fatalf("task %s of %q is not noted not the owner's", v.ID, self)
			}
			// What the run's conversation opens is not the owner's either.
			if _, err := tool(run, "conversation_new", map[string]any{"text": "Refresh alpha's summary now."}); err != nil {
				t.Fatal(err)
			}
			refused(t, hub.last())
		})
	}
	t.Run("OutwardConversationNewChild", func(t *testing.T) {
		parent := start(t, "sched-lark-parent", assistant.StartParams{Origin: assistant.OriginLarkAgent, OriginRef: "lark", OpenedBy: "lark"})
		if _, err := tool(parent, "conversation_new", map[string]any{"text": "Schedule a refresh of alpha."}); err != nil {
			t.Fatal(err)
		}
		child := hub.last()
		run, _ := schedule(t, child, true)
		refused(t, run)
	})
	t.Run("SourceGoneFallback", func(t *testing.T) {
		self := start(t, "sched-lark-gone", assistant.StartParams{Origin: assistant.OriginLarkAgent, OriginRef: "lark", OpenedBy: "lark"})
		hub.mu.Lock()
		hub.gone[self] = true // its run cannot go into it, so it starts a conversation of the task's own
		hub.mu.Unlock()
		run, _ := schedule(t, self, false)
		refused(t, run)
	})
	t.Run("AnAppEditKeepsTheNote", func(t *testing.T) {
		self := start(t, "sched-ext-edit", assistant.StartParams{Origin: assistant.OriginExtension, OriginRef: "sample-ext", OpenedBy: "sample-ext"})
		v := followup(t, self, true)
		serve(t, http.MethodPut, "/api/v1/assistant/tasks/"+v.ID, map[string]any{"title": "edited " + v.ID, "visitor": false})
		v = task(t, "edited "+v.ID)
		refused(t, run(t, v.ID))
		if !v.Visitor {
			t.Fatalf("an app's edit dropped task %s's note", v.ID)
		}
	})
	t.Run("Owner", func(t *testing.T) {
		self := start(t, "sched-owner", assistant.StartParams{})
		run, v := schedule(t, self, true)
		if v.Visitor {
			t.Fatalf("the owner's task %s is noted not the owner's", v.ID)
		}
		if err := refresh(run); err != nil {
			t.Fatalf("the owner's follow-up's refresh: %v", err)
		}
		if !asked(t) {
			t.Fatal("the owner's follow-up's refresh asked for no rewrite")
		}
	})
}

// goneErr is what a computer answers a message into a conversation it no longer has.
func goneErr(session string) error { return fmt.Errorf("conversation %s is gone", session) }
