package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The knowledge base's root wiring tests (internal/assistant/knowledge owns behavior tests).

type kbStore struct {
	*memStore
	mu    sync.Mutex
	rows  map[string]string
	down  bool
	reads int
}

func newKBStore() *kbStore { return &kbStore{memStore: &memStore{}, rows: map[string]string{}} }
func (k *kbStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	k.mu.Lock()
	if key == settingsKey {
		k.reads++
	}
	down := k.down
	k.mu.Unlock()
	if down {
		return false, errors.New("database down")
	}
	return k.memStore.Setting(ctx, key, out)
}
func (k *kbStore) PutKBEntity(_ context.Context, kind, id, name, _ string, _ int, _ []string, _ string, _ time.Time) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.rows[kind+"/"+id] = name
	return nil
}
func (k *kbStore) DeleteKBEntities(_ context.Context, kind string, ids []string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range ids {
		delete(k.rows, kind+"/"+id)
	}
	return nil
}
func kbServiceOn(t *testing.T, f *fakeHub, st Store, dir string, logf func(string, ...any)) *Service {
	t.Helper()
	return kbServiceOnOpts(t, f, st, dir, logf, Options{})
}
func kbServiceOnOpts(t *testing.T, f *fakeHub, st Store, dir string, logf func(string, ...any), opts Options) *Service {
	t.Helper()
	if logf == nil {
		logf = t.Logf
	}
	f.mu.Lock()
	if f.hello.KB == nil {
		f.hello.KB = &KBSettings{}
	}
	f.mu.Unlock()
	if opts.Hub == nil {
		opts.Hub = f
	}
	if opts.Store == nil {
		opts.Store = func() Store { return st }
	}
	if opts.Logf == nil {
		opts.Logf = logf
	}
	if opts.KB == nil {
		opts.KB = &knowledge.Options{Dir: dir}
	}
	s := New(opts)
	t.Cleanup(s.knowledge.End)
	return s
}

// TestKBRouteProjectAgents checks KB routes through Service and 503 kb_disabled when absent.
func TestKBRouteProjectAgents(t *testing.T) {
	f := newFakeHub()
	f.sessions["server"] = []proto.Session{{SessionID: "a1", Cwd: "/code/persona/ios", Status: proto.StatusIdle}}
	s := newKBService(t, f)
	if _, err := kbEng(t, s).Apply(kb.KindProject, "Persona", kb.Update{Dirs: []string{"server:/code/persona"}}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/kb/projects/persona", nil))
	var out struct {
		Agents []proto.Session `json:"agents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Agents) != 1 || out.Agents[0].SessionID != "a1" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	off := New(Options{Hub: f, Logf: testLogf(t)})
	rec = httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/kb/projects", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), assistantwire.CodeKBDisabled) {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
}

// TestKBZoneFromTheSettings verifies SavedProfile propagates saved zone and blocks open when unreadable.
func TestKBZoneFromTheSettings(t *testing.T) {
	st := newKBStore()
	s := kbServiceOn(t, newFakeHub(), st, t.TempDir(), nil)
	setSettings(t, s, func(v *Settings) { v.Zone = timezone.Named("Asia/Shanghai") })
	st.mu.Lock()
	st.down = true
	st.mu.Unlock()
	s.prefs.profile.Expire()
	if _, err := s.knowledge.Get(context.Background()); !errors.Is(err, knowledge.ErrKBNotOpen) {
		t.Fatalf("opened without the user's zone: %v", err)
	}
	st.mu.Lock()
	st.down = false
	st.mu.Unlock()
	if zone := kbEng(t, s).Store.Zone().String(); zone != "Asia/Shanghai" {
		t.Fatalf("opened in %s", zone)
	}
}

// TestKBOwnerAliasesFromTheSettings checks saved owner aliases reach kb.owner without leaking raw identities.
func TestKBOwnerAliasesFromTheSettings(t *testing.T) {
	f := newFakeHub().withMachine()
	f.answerApp(AppConnectors, assistantwire.ConnectorsOwner, func(json.RawMessage) (any, error) {
		return assistantwire.KBOwnerSources{Sources: []assistantwire.KBOwnerSource{{Source: "mail", Handles: []kb.Handle{{Kind: kb.HandleEmail, Value: "MAIL@EXAMPLE.COM"}}}}}, nil
	})
	s := newKBService(t, f)
	put := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
		}
	}
	owner := func() assistantwire.KBOwner {
		t.Helper()
		out, _, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBOwner, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return out.(assistantwire.KBOwner)
	}
	put(`{"owner_aliases":[" Alias ","Alias",""]}`)
	put(`{"notes":"updated"}`)
	if got := owner(); !slices.Equal(got.Aliases, []string{"Alias"}) || !slices.Equal(got.Handles, []kb.Handle{{Kind: kb.HandleEmail, Value: "mail@example.com"}}) {
		t.Fatalf("live owner: %+v", got)
	}
	put(`{"owner_aliases":[]}`)
	if got := owner(); len(got.Aliases) != 0 {
		t.Fatalf("aliases not cleared: %+v", got)
	}
	p, _ := json.Marshal(s.profile(context.Background(), []TaskView{}, &TodoReport{}))
	if bytes.Contains(p, []byte("mail@example.com")) {
		t.Fatal("profile exposes raw identity")
	}
}

// TestKBProjectBusyFollowsOpenTodos checks open to-dos hold a project busy (#9427).
func TestKBProjectBusyFollowsOpenTodos(t *testing.T) {
	s := withKnowledge(&Service{})
	done := time.Now()
	seedTodoMap(s, map[string]*todobook.Todo{
		"t1": {ID: "t1", Project: "open-work"},
		"t2": {ID: "t2", Project: "finished-work", DoneAt: &done},
		"t3": {ID: "t3"},
	})
	busy := s.knowledge.ProjectBusy(context.Background(), nil)
	if !busy("open-work") || busy("finished-work") || busy("other") || busy("") {
		t.Fatalf("busy: open-work %v, finished-work %v, other %v", busy("open-work"), busy("finished-work"), busy("other"))
	}
}

// TestKBProjectPolicyAndSourceClosureLeaveCancelledTaskClosed checks reference-only projects skip maintenance.
func TestKBProjectPolicyAndSourceClosureLeaveCancelledTaskClosed(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	chat := &kb.Chat{ID: "example-pr", Kind: "pr", State: "merged", StateAt: now.Add(-7 * 24 * time.Hour),
		SourceURL: "https://github.com/sample/garden/pull/4"}
	if err := e.Store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUser(kb.KindProject, "garden", kb.UserUpdate{ProjectMode: new("reference-only"), Update: kb.Update{Chats: []string{chat.ID}}}); err != nil {
		t.Fatal(err)
	}
	before, err := s.insertTodo(ctx, db.TodoRow{ID: "example-task", Title: "Cancelled verification", Project: "garden",
		CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := s.reviewDoneTodo(ctx, before.ID, "No verification requested", false); err != nil || !done {
		t.Fatalf("cancel the fixture: done=%v err=%v", done, err)
	}
	before, _, err = s.todo(ctx, before.ID)
	if err != nil || !before.Cancelled() || before.DoneAt == nil {
		t.Fatalf("cancelled fixture: %+v (%v)", before, err)
	}
	if n := e.RefreshProjects(ctx, 1); n != 0 || len(e.FinishProjects(now, s.knowledge.ProjectBusy(ctx, e))) != 0 {
		t.Fatal("the reference-only project started maintenance")
	}
	after, ok, err := s.todo(ctx, before.ID)
	if err != nil || !ok || !after.Cancelled() || after.DoneAt == nil || !after.DoneAt.Equal(*before.DoneAt) || len(e.Store.Log("garden", 10)) != 0 {
		t.Fatalf("cancelled task or project timeline changed: %+v (%v)", after, err)
	}
}

// TestKBLarkMinutesFollowTheModuleSwitch checks Service.moduleSwitch reaches knowledge and RecordingRetention reads settingsLastGood once.
func TestKBLarkMinutesFollowTheModuleSwitch(t *testing.T) {
	if off := New(Options{Hub: newFakeHub(), Logf: testLogf(t), ModulesOff: []string{"lark"}}); cliport.Available(off.moduleSwitch) {
		t.Error("lark-cli is available with the lark module switched off")
	}
	if on := New(Options{Hub: newFakeHub(), Logf: testLogf(t)}); cliport.Available(on.moduleSwitch) != cliport.InBuild() {
		t.Errorf("lark-cli available %v with the module on, this build has the adapter %v", cliport.Available(on.moduleSwitch), cliport.InBuild())
	}
	st := newKBStore()
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t)})
	check := func(down bool, want knowledge.RecordingRetentionView) {
		t.Helper()
		s.prefs.profile.Expire()
		st.mu.Lock()
		st.down, st.reads = down, 0
		st.mu.Unlock()
		if got := (knowledgeHost{s, s}).RecordingRetention(); got != want || st.reads != 1 {
			t.Fatalf("down=%v: got=%+v want=%+v reads=%d", down, got, want, st.reads)
		}
	}
	check(true, knowledge.NewRecordingRetentionView(0, kb.DefaultRecordingDays, 0))
	d90, d180, d365 := 90, 180, 365
	_ = st.PutSetting(context.Background(), settingsKey, Settings{RecordingDays: &d90, RecordingTextDays: &d180, MinutesDays: &d365})
	for _, down := range []bool{false, true} {
		check(down, knowledge.NewRecordingRetentionView(180, 90, 365))
	}
}

// manager.json's read_only reaches the hello (ownconfig), and the Service's knowledge base serves read-only from it,
// creating nothing.
func TestKBReadOnlyManagerConfiguration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(file, []byte(`{"kb":{"enabled":true,"read_only":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ownconfig.Read(file, maxSupervisionBatchMinutes)
	if err != nil {
		t.Fatal(err)
	}
	h := c.Over(Hello{})
	if h.KB == nil || h.KB.Off || !h.KB.ReadOnly {
		t.Fatalf("effective settings: %+v", h.KB)
	}
	f := newFakeHub()
	f.hello = h
	dir := filepath.Join(t.TempDir(), "absent")
	s := kbServiceOn(t, f, newKBStore(), dir, nil)
	r := httptest.NewRecorder()
	s.ServeHTTP(r, httptest.NewRequest("GET", "/api/v1/kb/projects", nil))
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("created data: %v", err)
	}
}

// Read-only, the recording module's routes over the knowledge base read and refuse every write with kb_read_only.
// The knowledge base's own routes are the component's (TestKBReadOnly* there).
func TestKBReadOnlyRecordingRoutes(t *testing.T) {
	f := newFakeHub()
	f.hello.KB = &KBSettings{ReadOnly: true}
	dir := filepath.Join(t.TempDir(), "absent")
	s := kbServiceOn(t, f, newKBStore(), dir, nil)
	if !s.recordingOn() {
		t.Skip("the recording module's routes are absent without it")
	}
	r := httptest.NewRecorder()
	s.ServeHTTP(r, httptest.NewRequest("GET", "/api/v1/recordings", nil))
	if r.Code != 200 || strings.Contains(r.Body.String(), "recording_deleted") {
		t.Fatalf("GET: %d %s", r.Code, r.Body)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		r := httptest.NewRecorder()
		s.ServeHTTP(r, httptest.NewRequest(method, "/api/v1/recordings/example", strings.NewReader(`{}`)))
		if r.Code != 403 || !strings.Contains(r.Body.String(), "kb_read_only") {
			t.Fatalf("%s: %d %s", method, r.Code, r.Body)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("created absent archive: %v", err)
	}
}

// requireKBProviderRPCError fails the test unless a call answered no result and the RPC error code: message.
func requireKBProviderRPCError(t *testing.T, result any, err error, code, message string) {
	t.Helper()
	var re *rpc.Error
	if result != nil || !errors.As(err, &re) || re.Code != code || re.Message != message {
		t.Fatalf("got (%+v, %v), want nil result and %s: %s", result, err, code, message)
	}
}
