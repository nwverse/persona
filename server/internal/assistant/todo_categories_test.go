package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const todoCategoryPath = "/api/v1/todos/categories"

func saveCategoryFixture(t *testing.T, e *todoEnv, cfg assistantwire.TodoCategorySettings) assistantwire.TodoCategorySettings {
	t.Helper()
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return decodeTaskReply[assistantwire.TodoCategorySettings](t, e.must(http.MethodPut, todoCategoryPath, string(body)))
}

func TestTodoCategoryRulePrecedence(t *testing.T) {
	settings, err := compileTodoCategorySettings(assistantwire.TodoCategorySettings{Categories: []assistantwire.TodoCategory{
		{ID: "paused", Name: "Paused", Paused: true, Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryRepository, Value: "https://github.com/example/docs"}}},
		{ID: "title", Name: "Title", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryPattern, Value: "review [0-9]+"}}},
		{ID: "inbox", Name: "Inbox", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryOrigin, Value: "inbox"}}},
		{ID: "project", Name: "Project", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryProject, Value: "Roadmap"}}},
		{ID: "repo", Name: "Repo", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryRepository, Value: "https://github.com/example/docs.git"}}},
		{ID: "second", Name: "Second", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryKeyword, Value: "Review"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want assistantwire.TodoCategoryID
		in   todoCategorySignals
	}{
		{"repo", todoCategorySignals{title: "Review 123", project: "roadmap", source: "github", fromInbox: true, repositories: []string{"https://github.com/example/docs"}}},
		{"project", todoCategorySignals{title: "Review 123", project: "ROADMAP", source: "github", fromInbox: true}},
		{"inbox", todoCategorySignals{title: "Review 123", source: "github", fromInbox: true}},
		{"title", todoCategorySignals{title: "REVIEW 123", source: "chat"}},
		{"second", todoCategorySignals{title: "Review the roadmap", source: "manual"}},
		{"", todoCategorySignals{title: "Book an appointment", source: "manual"}},
	} {
		if got := settings.ruleMatch(tc.in); got != tc.want {
			t.Errorf("ruleMatch(%+v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTodoCategoriesSettingsAndLegacyReads(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		initial := decodeTaskReply[assistantwire.TodoCategorySettings](t, e.must(http.MethodGet, todoCategoryPath, ""))
		if initial.Enabled || initial.UseAI || initial.Categories == nil || len(initial.Categories) != 0 {
			t.Fatalf("initial config = %+v", initial)
		}
		old := e.create("Before setup")
		if body := e.must(http.MethodGet, "/api/v1/todos/"+old.ID, "").Body.String(); strings.Contains(body, `"category_`) {
			t.Fatalf("unconfigured read changed: %s", body)
		}
		initial.Enabled, initial.UseAI = true, true
		initial.Categories = []assistantwire.TodoCategory{
			{Name: "Follow-ups"},
			{Name: "Review", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryKeyword, Value: "Review"}}},
		}
		cfg := saveCategoryFixture(t, e, initial)
		if cfg.Revision != 1 || cfg.Categories[1].ID == "" || cfg.Categories[1].Rules[0].Value != "review" {
			t.Fatalf("saved config = %+v", cfg)
		}
		e.s.categories.classify = func(context.Context, todoCategoryJob) assistantwire.TodoCategoryID {
			t.Error("Tier 1 hit should not use a model")
			return ""
		}
		created := e.create("Review changes")
		want := assistantwire.TodoCategoryAssignment{CategoryID: cfg.Categories[1].ID, CategorySource: assistantwire.TodoCategoryByRule}
		if created.TodoCategoryAssignment != want || e.get(created.ID).TodoCategoryAssignment != want {
			t.Fatalf("create/list assignments = %+v / %+v, want %+v", created.TodoCategoryAssignment, e.get(created.ID).TodoCategoryAssignment, want)
		}
		cfg.Categories[0], cfg.Categories[1] = cfg.Categories[1], cfg.Categories[0]
		cfg.Categories[0].Name = "Code review"
		cfg.Categories[0].Paused = true
		cfg.Enabled = false
		cfg = saveCategoryFixture(t, e, cfg)
		if cfg.Revision != 2 || cfg.Categories[0].ID != created.CategoryID || !cfg.Categories[0].Paused || cfg.Enabled {
			t.Fatalf("reordered config = %+v", cfg)
		}
		if res := e.do(http.MethodPut, todoCategoryPath, `{"revision":1,"categories":[]}`); res.Code != http.StatusConflict {
			t.Fatalf("stale config save: %d %s", res.Code, res.Body)
		}
		if res := e.do(http.MethodPut, todoCategoryPath, `{"revision":2,"categories":[{"name":"Same"},{"name":" same "}]}`); res.Code != http.StatusBadRequest {
			t.Fatalf("duplicated category name: %d %s", res.Code, res.Body)
		}
		if res := e.doAs(roleExtension, http.MethodGet, todoCategoryPath, ""); res.Code != http.StatusForbidden {
			t.Fatalf("extension settings read: %d %s", res.Code, res.Body)
		}
		if database != nil {
			recovered := newTodoEnv(t, database)
			got := decodeTaskReply[assistantwire.TodoCategorySettings](t, recovered.must(http.MethodGet, todoCategoryPath, ""))
			if got.Revision != cfg.Revision || recovered.get(created.ID).TodoCategoryAssignment != want {
				t.Fatalf("category state at restart: %+v, row %+v", got, recovered.get(created.ID))
			}
		}
	})
}

func TestTodoCategoryManualCorrectionLearnsAndLocks(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		cfg := saveCategoryFixture(t, e, assistantwire.TodoCategorySettings{Enabled: true, Categories: []assistantwire.TodoCategory{
			{Name: "Old category", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryKeyword, Value: "release checklist"}}},
			{Name: "Delivery"},
		}})
		item := e.create("Release checklist")
		base := "/api/v1/todos/" + item.ID
		before := e.s.trevision.listRevision()
		body := `{"category_id":"` + string(cfg.Categories[1].ID) + `"}`
		corrected := decodeTaskReply[assistantwire.TodoCategoryCorrection](t, e.must(http.MethodPut, base+"/category", body))
		if corrected.CategoryID != cfg.Categories[1].ID || corrected.CategorySource != assistantwire.TodoCategoryManual || corrected.Rule == nil {
			t.Fatalf("correction = %+v", corrected)
		}
		if after := e.s.trevision.listRevision(); before.categories == after.categories || before.rows != after.rows {
			t.Fatalf("manual write changed wrong revision: before=%+v after=%+v", before, after)
		}
		raw, _ := json.Marshal(corrected)
		learned := decodeTaskReply[assistantwire.TodoCategorySettings](t, e.must(http.MethodPut, base+"/category/rule", string(raw)))
		if len(learned.Categories[0].Rules) != 0 || len(learned.Categories[1].Rules) != 1 {
			t.Fatalf("learned settings = %+v", learned)
		}
		retry := decodeTaskReply[assistantwire.TodoCategorySettings](t, e.must(http.MethodPut, base+"/category/rule", string(raw)))
		if retry.Revision != learned.Revision {
			t.Fatal("repeated learning wrote another revision")
		}
		if follow := e.create("Prepare the release checklist"); follow.CategoryID != corrected.CategoryID || follow.CategorySource != assistantwire.TodoCategoryByRule {
			t.Fatalf("new matching to-do = %+v", follow.TodoCategoryAssignment)
		}
		e.must(http.MethodPut, base+"/category", `{"category_id":""}`)
		e.must(http.MethodPatch, base, `{"title":"Another release checklist"}`)
		if got := e.get(item.ID); got.CategorySource != assistantwire.TodoCategoryManual || got.CategoryID != "" {
			t.Fatalf("manual clear lost on edit: %+v", got)
		}
		if res := e.do(http.MethodPut, base+"/category/rule", string(raw)); res.Code != http.StatusConflict {
			t.Fatalf("stale suggestion: %d %s", res.Code, res.Body)
		}
		if database != nil {
			changed, err := database.SetTodoCategory(t.Context(), item.ID, assistantwire.TodoCategoryAssignment{
				CategoryID: corrected.CategoryID, CategorySource: assistantwire.TodoCategoryByAI,
			})
			if err != nil || changed {
				t.Fatalf("independent SQL writer replaced manual: changed=%v err=%v", changed, err)
			}
			e.must(http.MethodDelete, base, "")
			if rows, err := database.TodoCategoryAssignments(t.Context(), []string{item.ID}); err != nil || len(rows) != 0 {
				t.Fatalf("deleted to-do left an assignment: %+v %v", rows, err)
			}
		}
	})
}

func TestTodoCategoryAsyncRechecksManualAndInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*todoEnv, Todo, assistantwire.TodoCategorySettings)
		want   assistantwire.TodoCategorySource
	}{
		{name: "unmatched", want: assistantwire.TodoCategoryByAI},
		{name: "manual clear wins", want: assistantwire.TodoCategoryManual, change: func(e *todoEnv, item Todo, _ assistantwire.TodoCategorySettings) {
			e.must(http.MethodPut, "/api/v1/todos/"+item.ID+"/category", `{"category_id":""}`)
		}},
		{name: "new title matches rule", want: assistantwire.TodoCategoryByRule, change: func(e *todoEnv, item Todo, _ assistantwire.TodoCategorySettings) {
			e.must(http.MethodPatch, "/api/v1/todos/"+item.ID, `{"title":"Review the release"}`)
		}},
		{name: "settings changed", change: func(e *todoEnv, _ Todo, cfg assistantwire.TodoCategorySettings) {
			cfg.UseAI = false
			saveCategoryFixture(e.t, e, cfg)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			called, release := make(chan struct{}), make(chan struct{})
			e.s.categories.classify = func(ctx context.Context, job todoCategoryJob) assistantwire.TodoCategoryID {
				close(called)
				select {
				case <-release:
					return job.cfg.wire.Categories[0].ID
				case <-ctx.Done():
					return ""
				}
			}
			cfg := saveCategoryFixture(t, e, assistantwire.TodoCategorySettings{Enabled: true, UseAI: true, Categories: []assistantwire.TodoCategory{
				{Name: "AI selected"}, {Name: "Review", Rules: []assistantwire.TodoCategoryRule{{Kind: assistantwire.TodoCategoryKeyword, Value: "review"}}},
			}})
			item := e.create("Prepare the catalog")
			if item.CategorySource != "" {
				t.Fatal("creating an unmatched to-do returned a classification before the model finished")
			}
			waitFor(t, "category model was called after creation", func() bool {
				select {
				case <-called:
					return true
				default:
					return false
				}
			})
			if tc.change != nil {
				tc.change(e, item, cfg)
			}
			close(release)
			waitFor(t, "category queue drained", func() bool {
				e.s.categories.mu.Lock()
				defer e.s.categories.mu.Unlock()
				return e.s.categories.running == nil
			})
			if got := e.get(item.ID); got.CategorySource != tc.want {
				t.Fatalf("category after model = %+v, want %q", got.TodoCategoryAssignment, tc.want)
			}
		})
	}
}

func TestTodoCategoryModelUsesConfiguredTriageOrKB(t *testing.T) {
	for _, purpose := range []string{"sorting", "knowledge"} {
		t.Run(purpose, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model     string          `json:"model"`
					MaxTokens int             `json:"max_tokens"`
					Messages  json.RawMessage `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("model request: %v", err)
				}
				if request.Model != purpose || request.MaxTokens != 80 || !strings.Contains(string(request.Messages), "Read the guide") ||
					strings.Contains(string(request.Messages), "example/other") || strings.Contains(string(request.Messages), "Hidden") {
					t.Errorf("unexpected category model input: %+v", request)
				}
				namingReply(w, `{"category_id":"cat_read"}`)
			}))
			defer server.Close()
			f := newFakeHub().withMachine()
			f.ownModels = true
			model := &ai.Config{BaseURL: server.URL, APIKey: "fixture", Model: purpose, ReasoningEffort: "off"}
			if purpose == "sorting" {
				f.hello.Models.TriageAI = model
			} else {
				f.hello.Models.KBAI = model
			}
			s := newStorelessService(t, f)
			cfg, err := compileTodoCategorySettings(assistantwire.TodoCategorySettings{Categories: []assistantwire.TodoCategory{
				{ID: "cat_read", Name: "Reading", Hint: "Guides and references"},
				{ID: "cat_hid", Name: "Hidden", Paused: true},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.askTodoCategoryModel(t.Context(), todoCategoryJob{cfg: &cfg,
				signals: todoCategorySignals{title: "Read the guide", repositories: []string{"https://github.com/example/other"}}}); got != "cat_read" {
				t.Fatalf("category model returned %q", got)
			}
		})
	}
}
