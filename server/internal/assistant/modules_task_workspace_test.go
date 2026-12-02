package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const taskWorkspaceID = "task-workspace"
const taskWorkspacePrefix = "/api/v1/modules/task-workspace"

func taskWorkspaceEnv(t *testing.T, st Store) *todoEnv {
	t.Helper()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{
		Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		ModulesOff: ReadModuleSwitch(t.Context(), st, t.Logf),
	}))
	return &todoEnv{t: t, s: s, f: f}
}

func taskWorkspaceCompiled() bool {
	return slices.ContainsFunc(kernel.Builtin(), func(m modapi.Module) bool { return m.Info().ID == taskWorkspaceID })
}

func TestTaskWorkspaceModuleSwitch(t *testing.T) {
	st := &memStore{}
	compiled := taskWorkspaceCompiled()
	assert := func(e *todoEnv, enabled bool) {
		t.Helper()
		if got := slices.Contains(e.s.moduleFeatures(), "module."+taskWorkspaceID); got != enabled {
			t.Errorf("published module flag = %v, want %v", got, enabled)
		}
		for _, route := range []struct {
			path   string
			status int
		}{
			{taskWorkspacePrefix + "/health", http.StatusNoContent},
			{taskWorkspacePrefix + "/capabilities", http.StatusOK},
			{taskWorkspacePrefix + "/board", http.StatusOK},
		} {
			if got := slices.Contains(e.s.Routes(), "GET "+route.path); got != enabled {
				t.Errorf("%s registered = %v, want %v", route.path, got, enabled)
			}
			want := http.StatusNotFound
			if enabled {
				want = route.status
			}
			if w := e.do(http.MethodGet, route.path, ""); w.Code != want {
				t.Errorf("GET %s = %d %s, want %d", route.path, w.Code, w.Body, want)
			}
		}
		if w := e.do(http.MethodGet, taskWorkspacePrefix+"/unknown", ""); w.Code != http.StatusNotFound {
			t.Errorf("unknown module route = %d %s, want 404", w.Code, w.Body)
		}
	}
	put := func(key string, value any) {
		t.Helper()
		if err := st.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	assert(taskWorkspaceEnv(t, st), false)
	put(settingsKey, map[string]bool{"tasks_kernel": true})
	assert(taskWorkspaceEnv(t, st), false)
	put(modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}})
	put(settingsKey, map[string]bool{"tasks_kernel": false})
	off := taskWorkspaceEnv(t, st)
	assert(off, false)
	put(settingsKey, map[string]bool{"tasks_kernel": true})
	assert(off, false)
	on := taskWorkspaceEnv(t, st)
	if err := on.s.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	assert(on, compiled)
	st.failKey(settingsKey, errors.New("cannot read settings"))
	assert(taskWorkspaceEnv(t, st), false)
	st.failKey(settingsKey, nil)
	put(modulesKey, ModuleSwitch{Disabled: []string{taskWorkspaceID}})
	assert(on, compiled)
	assert(taskWorkspaceEnv(t, st), false)
}

func TestTaskWorkspaceBoardPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("Task Workspace is not compiled into this build")
	}
	ctx := t.Context()
	database := todoTestDB(t)
	st := repositorystore.New(database)
	mustDo(t, st.PutSetting(ctx, settingsKey, map[string]bool{"tasks_kernel": true}))
	mustDo(t, st.PutSetting(ctx, modulesKey, ModuleSwitch{Enabled: []string{taskWorkspaceID}}))
	const webRepo, apiRepo = "repo_web", "repo_api"
	catalog := repository.Catalog{Revision: 1}
	for id, raw := range map[string]string{webRepo: "https://github.com/example/web", apiRepo: "https://github.com/example/api"} {
		identity, err := repository.Parse(raw, "")
		if err != nil {
			t.Fatal(err)
		}
		catalog.Repositories = append(catalog.Repositories, repository.CatalogEntry{ID: id, Identity: identity})
	}
	mustDo(t, st.PutSetting(ctx, repository.CatalogKey, catalog))

	const root, child, recent, closed, personal = "todo_release", "todo_check", "todo_new", "todo_closed", "todo_errand"
	const direction = "dir_release"
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-96 * time.Hour)
	for _, seed := range []struct {
		row  db.TodoRow
		repo string
	}{
		{db.TodoRow{ID: root, Title: "Prepare release", Project: "release", DirectionID: direction, CreatedAt: old, ItemType: db.ItemTypeTask}, webRepo},
		{db.TodoRow{ID: child, Title: "Verify release", PartOf: root, CreatedAt: old, ItemType: db.ItemTypePersonal}, apiRepo},
		{db.TodoRow{ID: recent, Title: "Other work", DirectionID: "dir_docs", CreatedAt: now.Add(-12 * time.Hour), ItemType: db.ItemTypeTask}, ""},
		{db.TodoRow{ID: closed, Title: "Shipped change", DirectionID: direction, CreatedAt: old, DoneAt: &now, ItemType: db.ItemTypeTask}, webRepo},
		{db.TodoRow{ID: personal, Title: "Pick up supplies", DirectionID: direction, CreatedAt: old, DueAt: &now, ItemType: db.ItemTypePersonal}, ""},
	} {
		seed.row.UpdatedAt = now
		if seed.repo == "" {
			mustDo(t, st.CreateTodo(ctx, seed.row))
			continue
		}
		mustDo(t, st.CreateTodoWithRepositories(ctx, seed.row, repository.CreateBindings{
			CatalogRevision: &catalog.Revision, Repositories: []repository.TaskInput{{RepoID: seed.repo}},
		}))
	}
	// Pre-migration rows inherit direction through their parent.
	var migrated string
	mustDo(t, database.QueryRow(ctx, `UPDATE todos SET direction_stored = false WHERE id = $1 RETURNING id`, child).Scan(&migrated))
	activity := now.Add(-2 * time.Hour)
	_, err := database.LinkTodoAgent(ctx, child, "server", "agent-1", "Release Agent", "/code/app", "claude", "", old)
	mustDo(t, err)
	e := taskWorkspaceEnv(t, st)
	e.f.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "agent-1", Status: proto.StatusWorking, Activity: "Running tests", ActivityAt: &activity, UpdatedAt: now,
	})
	e.s.tview.now = func() time.Time { return now }
	const boardPath = taskWorkspacePrefix + "/board"
	read := func(t *testing.T, params string) assistantwire.TodoBoardProjection {
		t.Helper()
		w := e.must(http.MethodGet, boardPath+params, "")
		var board assistantwire.TodoBoardProjection
		if err := json.Unmarshal(w.Body.Bytes(), &board); err != nil {
			t.Fatalf("decode board: %v", err)
		}
		return board
	}
	const legacyPath = "/api/v1/todos?closed_limit=1"
	legacy := e.must(http.MethodGet, legacyPath, "")
	var oldList todosList
	if err := json.Unmarshal(legacy.Body.Bytes(), &oldList); err != nil || oldList.Board == nil {
		t.Fatalf("legacy board: %s (%v)", legacy.Body, err)
	}
	board := read(t, "")
	if len(board.StatusGroups) != len(oldList.Board.StatusGroups) {
		t.Fatalf("buckets differ: %v vs %v", board.StatusGroups, oldList.Board.StatusGroups)
	}
	for i, group := range board.StatusGroups {
		oldGroup := oldList.Board.StatusGroups[i]
		oldEntries := slices.DeleteFunc(slices.Clone(oldGroup.Entries), func(entry assistantwire.TodoBoardEntry) bool {
			return entry.TodoID == personal
		})
		got, _ := json.Marshal(group.Entries)
		want, _ := json.Marshal(oldEntries)
		if group.Key != oldGroup.Key || !bytes.Equal(got, want) {
			t.Errorf("bucket %q = %s, legacy bucket %q = %s", group.Key, got, oldGroup.Key, want)
		}
	}
	if board.Counts.OpenTotal != 2 || board.Counts.Done != 1 {
		t.Fatalf("unfiltered board counts = %+v", board.Counts)
	}
	for _, test := range []struct {
		params string
		ids    []wireids.TodoID
		open   int
	}{
		{"?direction=dir_release", []wireids.TodoID{child, closed, root}, 1},
		{"?repository=repo_web", []wireids.TodoID{closed, root}, 1},
		{"?direction=dir_release&repository=repo_api", []wireids.TodoID{child}, 1},
		{"?stale=true", []wireids.TodoID{root}, 1},
		{"?stale_hours=1", []wireids.TodoID{child, recent, root}, 2},
		{"?stale_hours=96", nil, 0},
		{"?direction=dir_release&repository=repo_api&stale=true", nil, 0},
	} {
		t.Run(test.params, func(t *testing.T) {
			board := read(t, test.params)
			var ids []wireids.TodoID
			for _, group := range board.DirectionGroups {
				ids = append(ids, group.TodoIds...)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, test.ids) || board.Counts.OpenTotal != test.open {
				t.Fatalf("matches = %v, open = %d, want %v, %d", ids, board.Counts.OpenTotal, test.ids, test.open)
			}
		})
	}
	if got := e.must(http.MethodGet, legacyPath, ""); !bytes.Equal(legacy.Body.Bytes(), got.Body.Bytes()) ||
		legacy.Header().Get(assistantwire.TodoRevisionHeader) != got.Header().Get(assistantwire.TodoRevisionHeader) {
		t.Fatal("board reads changed the legacy list or its revision")
	}
	stale := read(t, "?stale=true")
	setSettings(t, e.s, func(v *Settings) { v.TodosV2 = new(false) })
	if got := read(t, "?stale=true"); !reflect.DeepEqual(got, stale) {
		t.Fatalf("module board changed with the legacy v2 switch: got %+v, want %+v", got, stale)
	}
	legacyOff := e.must(http.MethodGet, "/api/v1/todos", "")
	if bytes.Contains(legacyOff.Body.Bytes(), []byte(`"board":`)) {
		t.Fatalf("module board enabled the legacy board: %s", legacyOff.Body)
	}
}

func TestTaskWorkspaceOffPreservesLegacyTodos(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	e := taskWorkspaceEnv(t, st)
	item := e.create("A legacy to-do")
	path := "/api/v1/todos/" + item.ID
	e.must(http.MethodPatch, path, `{"notes":"From a legacy client"}`)
	restarted := taskWorkspaceEnv(t, st)
	if got := restarted.get(item.ID); got == nil || got.Notes != "From a legacy client" {
		t.Fatalf("legacy to-do after restart = %+v", got)
	}
	restarted.must(http.MethodDelete, path, "")
	if w := restarted.do(http.MethodGet, path, ""); w.Code != http.StatusNotFound {
		t.Fatalf("legacy to-do after deletion = %d %s, want 404", w.Code, w.Body)
	}
}
