package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func wildcardInput(t *testing.T) (in conversationInput) {
	t.Helper()
	if err := json.Unmarshal([]byte(`{"projects":["*"],"excluded_projects":["blocked"]}`), &in); err != nil {
		t.Fatal(err)
	}
	return
}

func TestWildcardCleanupPartialInventory(t *testing.T) {
	in := wildcardInput(t)
	in.Root = t.TempDir()
	in.Rows = []conversationRow{}
	in.Bank = "example"
	for _, project := range []string{"cold", "blocked"} {
		d := filepath.Join(in.Root, project)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "config.json"), []byte(`{"retainMetadata":{"project":"`+project+`"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || filepath.Base(r.URL.Path) != "conversation:blocked" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(204)
	}))
	defer s.Close()
	in.Endpoint = s.URL
	if _, err := nodeRunner(projectScript(t))(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(in.Root, "cold")); err != nil {
		t.Fatal("unlisted conversation removed")
	}
	if _, err := os.Stat(filepath.Join(in.Root, "blocked")); !os.IsNotExist(err) {
		t.Fatal("excluded project retained")
	}
}

func projectScript(t *testing.T) string {
	if p := os.Getenv("CONVERSATION_SCRIPT"); p != "" {
		return p
	}
	if _, err := os.Stat("assets/conversations/node_modules/@vectorize-io/hindsight-client"); err != nil {
		t.Skip("install the optional conversation dependencies first")
	}
	return "assets/conversations/run.mjs"
}

func TestWildcardProjectSnapshot(t *testing.T) {
	p := entriesV2Params("", nil, "query")
	p.Scope, p.Visibility, p.CallerScene, p.AllSharedProjects = "worker", "shared", "work_space", true
	sent := make(chan []string, 1)
	c := &conversations{input: wildcardInput(t), run: func(_ context.Context, in conversationInput) ([]labeledEntry, error) {
		if in.Query != "" {
			sent <- in.Worker
		}
		return nil, nil
	}}
	if c.lookup(t.Context(), p) != nil {
		t.Fatal("worker lookup without local tags")
	}
	c.input.Root = t.TempDir()
	saveProject(t, c.input.Root, "cold", "atlas")
	h := conversationFixture{rows: []wire.AssistantConversation{
		{ID: "root", Main: true, Origin: "user"}, {ID: "cold", Project: "atlas", Origin: "user"},
		{ID: "private", Project: "blocked", Origin: "user"}, {ID: "task", Project: "agent", Origin: "task"},
		{ID: "group", Project: "shared", Origin: "user", Space: "group"},
	}}
	if err := c.sync(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if len(c.seen) != 2 || c.seen["root"].ID == "" || c.seen["cold"].ID == "" {
		t.Fatal("unexpected inventory")
	}
	h.rows = []wire.AssistantConversation{{ID: "new", Origin: "user", Project: "reef"}}
	saveProject(t, c.input.Root, "new", "reef")
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 20 {
			if err := c.sync(t.Context(), h); err != nil {
				t.Error(err)
			}
		}
	})
	for range 20 {
		ch := c.lookup(t.Context(), p)
		if ch == nil {
			t.Fatal("lost worker tags")
		}
		<-ch
		tags := <-sent
		if !slices.Contains(tags, "atlas") || slices.Contains(tags, "*") || slices.Contains(tags, "") {
			t.Error(tags)
		}
	}
	wg.Wait()
	<-c.lookup(t.Context(), p)
	got := slices.Clone(<-sent)
	slices.Sort(got)
	if !reflect.DeepEqual(got, []string{"atlas", "reef"}) {
		t.Fatal(got)
	}
	p.AllSharedProjects = false
	p.Project = "blocked"
	if c.lookup(t.Context(), p) != nil {
		t.Fatal("excluded project allowed")
	}
	p.Project = "reef"
	if c.lookup(t.Context(), p) == nil {
		t.Fatal("new project not allowed")
	}
}

func TestConversationRejectRedirect(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect received query") }))
	defer dst.Close()
	for _, code := range []int{307, 308} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dst.URL, code) }))
		_, err := nodeRunner(projectScript(t))(t.Context(), conversationInput{Endpoint: s.URL, Bank: "example", Query: "probe"})
		s.Close()
		if err == nil {
			t.Error("accepted redirect")
		}
	}
}

func saveProject(t *testing.T, root, id, project string) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"serverMode":"self-hosted","retainMetadata":{"project":"`+project+`","conversation":"`+id+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWildcardColdLookup(t *testing.T) {
	in := wildcardInput(t)
	in.Root = filepath.Join(t.TempDir(), "missing")
	c := conversations{input: in, run: func(_ context.Context, req conversationInput) ([]labeledEntry, error) {
		if req.Query == "" {
			return nil, errors.New("retain unavailable")
		}
		if req.Leader != "atlas" && !slices.Equal(req.Worker, []string{"atlas"}) {
			t.Errorf("unexpected tags %q %q", req.Leader, req.Worker)
		}
		return []labeledEntry{{}}, nil
	}}
	p := entriesV2Params("", nil, "query")
	p.Scope, p.Visibility, p.CallerScene, p.AllSharedProjects = "worker", "shared", "work_space", true
	if c.lookup(t.Context(), p) != nil {
		t.Fatal("unscoped request without local data")
	}
	c.input.Root = t.TempDir()
	for id, project := range map[string]string{"main": "", "one": "atlas", "two": "atlas", "excluded": "blocked", "invalid": "*"} {
		saveProject(t, c.input.Root, id, project)
	}
	for _, stage := range []string{"startup", "failed"} {
		if stage == "failed" && c.sync(t.Context(), conversationFixture{}) == nil {
			t.Fatal("expected sync failure")
		}
		for _, scene := range []string{"owner_leader", "dev_agent_handoff", "work_space"} {
			t.Run(stage+"/"+scene, func(t *testing.T) {
				q := p
				q.CallerScene = wire.MemoryCallerScene(scene)
				if scene != "work_space" {
					q.Project, q.AllSharedProjects = "atlas", false
				}
				if scene == "owner_leader" {
					q.Scope, q.Visibility = "owner", "private"
				}
				if ch := c.lookup(t.Context(), q); ch == nil || len(<-ch) != 1 {
					t.Fatal("missing cold lookup")
				}
				if !q.AllSharedProjects {
					for _, id := range []string{"blocked", "*", ""} {
						q.Project = id
						if c.lookup(t.Context(), q) != nil {
							t.Fatal("unsafe project")
						}
					}
				}
			})
		}
	}
}
