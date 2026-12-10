package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The main chat's picker says what it can't run here and why; hidden launchers stay out, and so does what runs.
func TestMainChatPickerListsWhatItCantRun(t *testing.T) {
	s, _ := pickFixture(t)
	stored := s.models().StoredLaunchers(context.Background())
	putLaunchers(t, s, append(stored,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "resp", Kind: "api", API: "responses", BaseURL: "https://r.example", Model: "x"}, DisplayName: "Resp API"},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "chat", Kind: "api", API: "chat", BaseURL: "https://c.example", Model: "x"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "msgs", Kind: "api", API: "messages", BaseURL: "https://m.example", Model: "x"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "far-resp", Kind: "api", API: "responses", BaseURL: "https://f.example", Model: "x"}, Share: models.ShareNone})...)
	if err := s.models().PutSetting(context.Background(), models.LaunchersHiddenKey, []string{"traex"}); err != nil {
		t.Fatal(err)
	}
	r := appRequest(t, s, "GET", "/api/v1/machines/server/launchers?purpose=assistant", "", "en")
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct {
		Launchers   []ConfiguredLauncher         `json:"launchers"`
		Unavailable []models.UnavailableLauncher `json:"unavailable"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range out.Unavailable {
		got = append(got, u.Name+":"+u.Kind+":"+u.Agent+":"+u.API+":"+u.Code)
		if u.Reason == "" {
			t.Errorf("%s has no reason", u.Name)
		}
	}
	want := []string{
		"cc-relay:launcher:claude::not_main_chat",
		"far:launcher:::launcher_out_of_scope",
		"own:launcher:::launcher_own_service",
		"resp:api::responses:api_protocol",
		"chat:api::chat:api_protocol",
		"far-resp:api::responses:api_protocol",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unavailable:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, u := range out.Unavailable {
		switch u.Name {
		case "resp":
			if u.DisplayName != "Resp API" || !strings.Contains(u.Reason, "Responses API") {
				t.Errorf("resp: %+v", u)
			}
		case "chat":
			if !strings.Contains(u.Reason, "Chat Completions API") {
				t.Errorf("chat: %+v", u)
			}
		case "far":
			if !strings.Contains(u.Reason, "Settings › Model providers") {
				t.Errorf("far: %+v", u)
			}
		}
	}
	for _, l := range out.Launchers {
		if slices.ContainsFunc(out.Unavailable, func(u models.UnavailableLauncher) bool { return u.Name == l.Name }) {
			t.Errorf("%s is both listed and unavailable", l.Name)
		}
	}
	if !slices.ContainsFunc(out.Launchers, func(l ConfiguredLauncher) bool { return l.Name == "msgs" }) {
		t.Error("a Messages API provider is not listed")
	}
	// In the request's language. New Agent's picker lists only what its own-service rule leaves out here (#8109): the
	// rest are the main chat's reasons, or a scope the user chose.
	if w := appRequest(t, s, "GET", "/api/v1/machines/server/launchers?purpose=assistant", "", "zh-Hans"); !strings.Contains(w.Body.String(), "跑不了助手对话") {
		t.Fatalf("zh-Hans: %s", w.Body.String())
	}
	r = request(s, "GET", "/api/v1/machines/server/launchers?purpose=agent.new", "")
	out.Unavailable = nil
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Unavailable) != 1 || out.Unavailable[0].Name != "own" || out.Unavailable[0].Code != proto.CodeLauncherOwnService {
		t.Fatalf("agent.new: %s", r.Body.String())
	}
}

// The book keeps at most maxModelPicks picks, dropping the oldest.
func TestModelPicksAreBounded(t *testing.T) {
	s, _ := pickFixture(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	for i := range models.MaxModelPicks + 2 {
		id := "c" + strconv.Itoa(i)
		if err := s.models().SetModelPick(ctx, id, &models.ModelPick{MachineID: "server", Launcher: "claude", At: start.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	picks, _ := s.models().ModelPicksSet()
	if len(picks) != models.MaxModelPicks {
		t.Fatalf("%d picks", len(picks))
	}
	for _, p := range picks {
		if p.At.Before(start.Add(2 * time.Second)) {
			t.Fatalf("an oldest pick stayed: %v", p.At)
		}
	}
}

// Past maxModelPicks the oldest go, but never the main conversation's, however old.
func TestModelPicksKeepTheMainConversations(t *testing.T) {
	s, _ := pickFixture(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	if err := s.models().SetModelPick(ctx, "main", &models.ModelPick{MachineID: "server", Launcher: "cx", At: start}); err != nil {
		t.Fatal(err)
	}
	for i := range models.MaxModelPicks + 1 {
		if err := s.models().SetModelPick(ctx, "c"+strconv.Itoa(i), &models.ModelPick{MachineID: "server", Launcher: "claude", At: start.Add(time.Duration(i+1) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	picks, _ := s.models().ModelPicksSet()
	if _, ok := picks["main"]; !ok || len(picks) != models.MaxModelPicks {
		t.Fatalf("main kept: %v, %d picks", ok, len(picks))
	}
	if _, ok := picks["c0"]; ok {
		t.Fatal("the oldest other pick stayed")
	}
}

// The refusals that reach people are in their language.
func TestModelPickErrorsAreTranslated(t *testing.T) {
	s, _ := pickFixture(t)
	if r := appRequest(t, s, "PUT", "/api/v1/assistant/conversations/bad%20id/model", `{"launcher":"claude"}`, "zh-Hans"); r.Code != 400 || !strings.Contains(r.Body.String(), "对话") {
		t.Fatalf("bad id: %d %s", r.Code, r.Body.String())
	}
	if r := appRequest(t, s, "DELETE", "/api/v1/assistant/conversations/bad%20id/model", "", "zh-Hans"); r.Code != 400 || !strings.Contains(r.Body.String(), "对话") {
		t.Fatalf("bad id (DELETE): %d %s", r.Code, r.Body.String())
	}
	st := s.store().(*memStore)
	st.FailKey(models.ModelPicksKey, errors.New("database down"))
	*s.models().ModelPickState() = models.ModelPickBook{}
	if r := appRequest(t, s, "PUT", "/api/v1/assistant/conversations/main/model", `{"launcher":"claude"}`, "zh-Hans"); r.Code != http.StatusInternalServerError || !strings.Contains(r.Body.String(), "模型") {
		t.Fatalf("unreadable book: %d %s", r.Code, r.Body.String())
	}
}

// gatedStore holds writes of the picks until open is closed, telling entered when one comes.
type gatedStore struct {
	*memStore
	entered, open chan struct{}
}

func (g *gatedStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == models.ModelPicksKey {
		g.entered <- struct{}{}
		<-g.open
	}
	return g.memStore.PutSetting(ctx, key, v)
}

// Reading the picks (every snapshot, every message) does not wait on a pick being written to the database.
func TestPicksReadWhileOneIsWritten(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &gatedStore{memStore: &memStore{}, entered: make(chan struct{}, 1), open: make(chan struct{})}
	s := newServiceOn(t, f, st)
	if _, ok := s.models().ModelPicksSet(); !ok {
		t.Fatal("book unreadable")
	}
	done := make(chan error, 1)
	go func() {
		done <- s.models().SetModelPick(context.Background(), "main", &models.ModelPick{MachineID: "server", Launcher: "claude", At: time.Now()})
	}()
	<-st.entered
	read := make(chan struct{})
	go func() {
		s.models().ModelPicksSet()
		s.models().ModelPickOf(context.Background(), "server", "main")
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		close(st.open)
		t.Fatal("reading the picks waited on the database write")
	}
	close(st.open)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p, ok := s.models().ModelPickOf(context.Background(), "server", "main"); !ok || p.Launcher != "claude" {
		t.Fatalf("after the write: %+v %v", p, ok)
	}
}

// writeWatch is a hub that, as each snapshot is published, records whether a pick change still held the book's write
// lock (a publish under it holds up every other change, and anything the publish waits on).
type writeWatch struct {
	*fakeHub
	s    *Service
	held []bool
}

func (h *writeWatch) Snapshot(ctx context.Context, snap Snapshot) (SnapshotResult, error) {
	if h.s != nil {
		free := h.s.models().ModelPickState().Write.TryLock()
		if free {
			h.s.models().ModelPickState().Write.Unlock()
		}
		h.fakeHub.mu.Lock()
		h.held = append(h.held, !free)
		h.fakeHub.mu.Unlock()
	}
	return h.fakeHub.Snapshot(ctx, snap)
}

// A pick change tells the apps after it let go of the book.
func TestModelPickPublishesOutsideTheWriteLock(t *testing.T) {
	f := newFakeHub().withMachine()
	h := &writeWatch{fakeHub: f}
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
	h.s = s
	if err := s.models().SetModelPick(context.Background(), "side", &models.ModelPick{MachineID: "server", Launcher: "claude", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(h.held) == 0 {
		t.Fatal("nothing published")
	}
	for _, held := range h.held {
		if held {
			t.Fatal("published while still holding the book's write lock")
		}
	}
}
