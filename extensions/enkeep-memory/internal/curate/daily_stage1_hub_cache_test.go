package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type emptyHubSource struct{}

func (emptyHubSource) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (emptyHubSource) Get(context.Context, string, string) (wire.KBDetail, error) {
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (emptyHubSource) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}
func (emptyHubSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (emptyHubSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (emptyHubSource) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Owner"}, nil
}

type bodyCacheHighPressure struct{}

func (bodyCacheHighPressure) Read(context.Context) pressure.Reading {
	return pressure.Reading{Tier: pressure.L2, Reasons: []string{"synthetic_pressure"}}
}

func hubSourceContext(t *testing.T, dir, day string) (context.Context, *stage1SourceCache) {
	t.Helper()
	start, err := time.ParseInLocation("2006-01-02", day, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	sc := cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", "sources-a")
	c := &Curator{Stage1ReadTimeout: 2 * time.Second}
	ctx := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, 2*time.Second), sc)
	budget, _ := stage1ReadBudgetOf(ctx)
	return kbsrc.WithReadHooks(ctx, c.stage1Hooks(ctx, budget)), sc
}

func stage1SourceFilesRemoved(dir string) bool {
	for _, name := range []string{dailyStage1Sources, dailyStage1SourceLog} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func hubDayCalls(srv *pagedKBServer, chat string) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.dayCalls[chat]
}

func TestHubPeopleListCachesOnlyCompleteNonemptyTotal(t *testing.T) {
	const day = "2026-12-23"
	cases := []struct {
		name   string
		entry  bool
		total  int
		cached bool
	}{
		{name: "complete nonempty", entry: true, total: 1, cached: true},
		{name: "empty", entry: false, total: 0, cached: false},
		{name: "total mismatch", entry: true, total: 99, cached: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &pagedKBServer{peopleTotal: tc.total}
			if tc.entry {
				srv.peopleEntries = []wire.KBEntry{{Kind: "people", ID: "person-a", Name: "Person A"}}
			}
			hub := kbsrc.Hub{H: startPagedKBHub(t, srv)}
			dir := t.TempDir()
			ctx, sc := hubSourceContext(t, dir, day)
			if _, err := hub.List(ctx, "people"); err != nil {
				t.Fatal(err)
			}
			sc.flush()
			ctx, sc = hubSourceContext(t, dir, day)
			defer sc.flush()
			if _, err := hub.List(ctx, "people"); err != nil {
				t.Fatal(err)
			}
			want := int32(2)
			if tc.cached {
				want = 1
			}
			if got := srv.listPeopleCnt.Load(); got != want {
				t.Fatalf("people Hub calls=%d, want %d (cached=%v)", got, want, tc.cached)
			}
		})
	}
}

func TestHubPeopleGetAndDayDoNotCacheEmptyResults(t *testing.T) {
	const day = "2026-12-23"
	srv := &pagedKBServer{
		sentOrigin: "available",
		details:    map[string]wire.KBDetail{"people/person-a": {Kind: "people", ID: "person-a"}},
		dayMsgs:    map[string][]wire.KBDayMessage{"chat-a": nil},
	}
	hub := kbsrc.Hub{H: startPagedKBHub(t, srv)}
	dir := t.TempDir()
	ctx, _ := hubSourceContext(t, dir, day)
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if got := srv.peopleGetCnt.Load(); got != 2 {
		t.Fatalf("empty person detail was cached: calls=%d", got)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	if got := hubDayCalls(srv, "chat-a"); got != 2 {
		t.Fatalf("empty chat day was cached: calls=%d", got)
	}

	srv.mu.Lock()
	srv.details["people/person-a"] = wire.KBDetail{Kind: "people", ID: "person-a", Meta: []byte(`{"id":"person-a"}`)}
	srv.dayMsgs["chat-a"] = []wire.KBDayMessage{{N: 1, Text: "09:00 me: synthetic"}}
	srv.mu.Unlock()
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if got := srv.peopleGetCnt.Load(); got != 3 {
		t.Fatalf("nonempty person detail calls=%d, want 3", got)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	if got := hubDayCalls(srv, "chat-a"); got != 3 {
		t.Fatalf("nonempty chat day calls=%d, want 3", got)
	}
}

func TestCachedHubDayKeepsSentCursorAndCounts(t *testing.T) {
	const day = "2026-12-23"
	srv := &pagedKBServer{
		sentOrigin: "available",
		dayMsgs: map[string][]wire.KBDayMessage{
			"chat-a": {
				{N: 1, Text: "09:00 me: synthetic", SentBy: "assistant", SentLedgerID: 105},
			},
		},
	}
	hub := kbsrc.Hub{H: startPagedKBHub(t, srv)}
	newSource := func() *srcs.Source {
		return srcs.With(hub, hubapi.None{}, time.UTC)
	}
	readAndEnd := func(ctx context.Context) (*store.State, string, *entrySourceCounts) {
		st := &store.State{}
		s := newSource()
		s.Begin(st, day)
		if _, err := s.Day(ctx, "chat-a", day); err != nil {
			t.Fatal(err)
		}
		s.End(st, day, 1)
		sent := st.Sources["S13/sent"]
		chat := st.Sources["S8/chats"]
		counts := &entrySourceCounts{}
		if sent != nil {
			counts.sentUnits, counts.sentLines, counts.sentBytes = sent.Units, sent.Lines, sent.Bytes
		}
		if chat != nil {
			counts.chatUnits, counts.chatLines, counts.chatBytes = chat.Units, chat.Lines, chat.Bytes
		}
		return st, st.Cursors["S13/last_id"], counts
	}

	_, cursor, counts := readAndEnd(context.Background())
	if cursor != "105|"+day {
		t.Fatalf("uncached sent cursor=%q", cursor)
	}
	srv.mu.Lock()
	srv.dayCalls = map[string]int{}
	srv.mu.Unlock()

	dir := t.TempDir()
	ctx, sc := hubSourceContext(t, dir, day)
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	st2, cursor2, counts2 := readAndEnd(ctx)
	sc.flush()
	if cursor2 != cursor || !reflect.DeepEqual(counts2, counts) {
		t.Fatalf("cached side effects differ: cursor=%q/%q counts=%+v/%+v", cursor, cursor2, counts, counts2)
	}
	if got := hubDayCalls(srv, "chat-a"); got != 1 {
		t.Fatalf("cached source made %d Hub day calls, want 1", got)
	}
	if st2.Sources["S13/sent"] == nil || st2.Sources["S8/chats"] == nil {
		t.Fatalf("missing source status after cached Day: %+v", st2.Sources)
	}
}

func TestHubDayCacheRequiresSentOriginAvailable(t *testing.T) {
	const day = "2026-12-23"
	for _, origin := range []string{"missing_scope", "unavailable", ""} {
		t.Run(originOrEmpty(origin), func(t *testing.T) {
			srv := &pagedKBServer{
				sentOrigin: origin,
				dayMsgs: map[string][]wire.KBDayMessage{
					"chat-a": {{N: 1, Text: "09:00 me: synthetic", SentBy: "assistant", SentLedgerID: 105}},
				},
			}
			hub := kbsrc.Hub{H: startPagedKBHub(t, srv)}
			dir := t.TempDir()
			ctx, sc := hubSourceContext(t, dir, day)
			defer sc.flush()
			for i := 0; i < 2; i++ {
				if _, err := hub.Day(ctx, "chat-a", day); err != nil {
					t.Fatal(err)
				}
			}
			if got := hubDayCalls(srv, "chat-a"); got != 2 {
				t.Fatalf("non-available origin was cached: calls=%d", got)
			}
			srv.mu.Lock()
			srv.sentOrigin = "available"
			srv.mu.Unlock()
			read := func() (*store.State, string, *entrySourceCounts) {
				st := &store.State{}
				s := srcs.With(hub, hubapi.None{}, time.UTC)
				s.Begin(st, day)
				if _, err := s.Day(ctx, "chat-a", day); err != nil {
					t.Fatal(err)
				}
				s.End(st, day, 1)
				counts := &entrySourceCounts{}
				if sent := st.Sources["S13/sent"]; sent != nil {
					counts.sentUnits, counts.sentLines, counts.sentBytes = sent.Units, sent.Lines, sent.Bytes
				}
				return st, st.Cursors["S13/last_id"], counts
			}
			st1, cursor1, counts1 := read()
			st2, cursor2, counts2 := read()
			if cursor1 != "105|"+day || cursor2 != cursor1 || !reflect.DeepEqual(counts1, counts2) {
				t.Fatalf("sent state differs: cursor=%q/%q counts=%+v/%+v", cursor1, cursor2, counts1, counts2)
			}
			if st1.Sources["S13/sent"] == nil || st2.Sources["S13/sent"] == nil || counts1.sentLines != 1 {
				t.Fatalf("missing verified sent count: %+v / %+v", st1.Sources, st2.Sources)
			}
			if got := hubDayCalls(srv, "chat-a"); got != 3 {
				t.Fatalf("available-origin reread/cache calls=%d, want 3", got)
			}
		})
	}
}

func originOrEmpty(origin string) string {
	if origin == "" {
		return "empty"
	}
	return origin
}

type entrySourceCounts struct {
	sentUnits, sentLines, sentBytes int
	chatUnits, chatLines, chatBytes int
}

func TestHubCachePressureRestartDoesNotReread(t *testing.T) {
	const day = "2026-12-23"
	srv := &pagedKBServer{
		peopleEntries: []wire.KBEntry{{Kind: "people", ID: "person-a", Name: "Person A"}},
		details:       map[string]wire.KBDetail{"people/person-a": {Kind: "people", ID: "person-a", Meta: []byte(`{"id":"person-a"}`)}},
		dayMsgs:       map[string][]wire.KBDayMessage{"chat-a": {{N: 1, Text: "synthetic"}}},
		sentOrigin:    "available",
	}
	hub := kbsrc.Hub{H: startPagedKBHub(t, srv)}
	dir := t.TempDir()
	ctx, sc := hubSourceContext(t, dir, day)
	if _, err := hub.List(ctx, "people"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	gov := pressure.NewGovernor(bodyCacheHighPressure{}, 1, nil)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	gov.Now = func() time.Time { return now }
	gov.Sleep = func(context.Context, time.Duration) error {
		now = now.Add(3 * time.Minute)
		return nil
	}
	if err := kbsrc.CheckYield(pressure.With(ctx, gov)); err == nil {
		t.Fatal("expected pressure suspension at the next yield point")
	}
	sc.flush()

	ctx, sc = hubSourceContext(t, dir, day)
	defer sc.flush()
	if _, err := hub.List(ctx, "people"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Get(ctx, "people", "person-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Day(ctx, "chat-a", day); err != nil {
		t.Fatal(err)
	}
	if srv.listPeopleCnt.Load() != 1 || srv.peopleGetCnt.Load() != 1 || hubDayCalls(srv, "chat-a") != 1 {
		t.Fatalf("restart reread Hub data: list=%d get=%d day=%d", srv.listPeopleCnt.Load(), srv.peopleGetCnt.Load(), hubDayCalls(srv, "chat-a"))
	}
}

func TestCachedAgentItemsKeepCursorDiagnosticsAndCounts(t *testing.T) {
	const day = "2026-12-23"
	var calls atomic.Int32
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/items") {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{
					"seq": 1, "kind": "text", "role": "user", "text": "Synthetic agent message", "ts": "2026-12-23T09:00:00Z",
				},
				{
					"seq": 2, "kind": "fold", "ts": "2026-12-23T09:01:00Z",
					"fold": map[string]any{"through_seq": 5, "tools": 2, "tool_names": []string{"synthetic_tool"}, "errors": 0},
				},
			},
			"more_after": false,
		})
	}))
	defer httpSrv.Close()
	hh := &hubapi.HTTP{Base: httpSrv.URL, Token: "synthetic", Client: httpSrv.Client()}
	dir := t.TempDir()
	ctx, sc := hubSourceContext(t, dir, day)
	readPass := func() ([]byte, *store.State, *entrySourceCounts, wire.KBDayResult) {
		st := &store.State{}
		s := srcs.With(emptyHubSource{}, hh, time.UTC)
		s.Begin(st, day)
		result, err := s.Day(ctx, "agents/m1/s1", day)
		if err != nil {
			t.Fatalf("agent Day: %v", err)
		}
		raw, err := s.ExportDailyReadState()
		if err != nil {
			t.Fatal(err)
		}
		s.End(st, day, 1)
		counts := &entrySourceCounts{}
		if a := st.Sources["S3/agents"]; a != nil {
			counts.sentUnits, counts.sentLines, counts.sentBytes = a.Units, a.Lines, a.Bytes
		}
		return raw, st, counts, result
	}

	raw1, st1, counts1, result1 := readPass()
	raw2, st2, counts2, result2 := readPass()
	sc.flush()
	var state1, state2 any
	if json.Unmarshal(raw1, &state1) != nil || json.Unmarshal(raw2, &state2) != nil || !reflect.DeepEqual(state1, state2) {
		t.Fatalf("agent read state differs after cached ItemsPaged:\n%s\n%s", raw1, raw2)
	}
	if !reflect.DeepEqual(counts1, counts2) || !reflect.DeepEqual(result1, result2) {
		t.Fatalf("agent counts or body differ: counts=%+v/%+v result=%+v/%+v", counts1, counts2, result1, result2)
	}
	if calls.Load() != 1 {
		t.Fatalf("agent items HTTP calls=%d, want 1 across restart", calls.Load())
	}
	if st1.Sources["S3/agents"] == nil || st2.Sources["S3/agents"] == nil {
		t.Fatalf("missing agent source counts: %+v / %+v", st1.Sources, st2.Sources)
	}
}

func TestStage1SourceCacheIOPublishesStoreLockGap(t *testing.T) {
	const day = "2026-12-23"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	sio := newStoreIO(st)
	st.Lock()
	defer st.Unlock()

	acquired := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				if st.TryLock() {
					st.Unlock()
					close(acquired)
					return
				}
				runtime.Gosched()
			}
		}
	}()

	sio.do(func() {
		sc := cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", "sources-a")
		for i := 0; i < 20; i++ {
			sc.save("kb.get:people:person-a", wire.KBDetail{Meta: json.RawMessage(`{"id":"person-a"}`)})
		}
		var got wire.KBDetail
		if !sc.load("kb.get:people:person-a", &got) {
			t.Error("cached person detail did not load")
		}
		time.Sleep(20 * time.Millisecond)
		sc.flush()
	})
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("store lock stayed held during checkpoint scan/read/write")
	}
}

func TestSourceLogEncodedKeysTornTailAndConfigInvalidation(t *testing.T) {
	const day = "2026-12-23"
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	openCache := func(config string, build ...string) *stage1SourceCache {
		cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		return cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", config, build...)
	}
	keys := []string{"kb.day:chat 房间/α:" + day, "kb.day:after-record:" + day}
	sc := openCache("sources-a")
	for _, key := range keys {
		sc.save(key, wire.KBDayResult{Messages: []wire.KBDayMessage{{Text: "synthetic"}}})
	}
	sc.flush()
	path := filepath.Join(sc.cp.dir, dailyStage1SourceLog)
	fi, _ := os.Stat(path)
	written := fi.Size()
	t.Logf("two_record_log_bytes=%d", written)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	_, _ = f.Write([]byte(`{"torn":`))
	_ = f.Close()

	sc = openCache("sources-a")
	fi, _ = os.Stat(path)
	if fi.Size() != written {
		t.Fatalf("torn tail size=%d, want %d", fi.Size(), written)
	}
	for _, key := range keys {
		var got wire.KBDayResult
		if !sc.load(key, &got) || len(got.Messages) != 1 {
			t.Fatalf("encoded key %q did not survive restart", key)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(sc.cp.dir, dailyStage1Sources))
	var meta map[string]string
	_ = json.Unmarshal(raw, &meta)
	if meta["since"] == "" || meta["until"] == "" {
		t.Fatalf("plaintext window missing: %s", raw)
	}
	changed := openCache("sources-b")
	var got wire.KBDayResult
	if changed.load(keys[0], &got) {
		t.Fatal("source-setting change must invalidate the log")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalidated log was not removed: %v", err)
	}
}

func TestSourceLogHubBuildChangeInvalidates(t *testing.T) {
	const day = "2026-12-23"
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	open := func(build string) *stage1SourceCache {
		cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		return cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", "sources-a", build)
	}
	sc := open("build-a")
	sc.save("kb.day:chat-a:"+day, wire.KBDayResult{Messages: []wire.KBDayMessage{{Text: "synthetic"}}})
	sc.flush()
	changed := open("build-b")
	var got wire.KBDayResult
	if changed.load("kb.day:chat-a:"+day, &got) {
		t.Fatal("Hub build change must invalidate raw-read cache")
	}
}

func TestSourceLogEmptyHubBuildUsesUnknownBinding(t *testing.T) {
	const day = "2026-12-23"
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	open := func(build string) *stage1SourceCache {
		return cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", "sources-a", build)
	}
	sc := open("")
	key := "kb.day:chat-a:" + day
	sc.save(key, wire.KBDayResult{Messages: []wire.KBDayMessage{{Text: "synthetic"}}})
	sc.flush()

	var got wire.KBDayResult
	if reopened := open(""); !reopened.load(key, &got) || len(got.Messages) != 1 {
		t.Fatalf("empty Hub build must reuse the unknown-bound cache: %+v", got)
	}
	changed := open("build-a")
	if changed.load(key, &got) {
		t.Fatal("a real Hub build must invalidate the empty-build cache")
	}
}

func TestAssistantMessagesEmptyOriginIsNotCached(t *testing.T) {
	const day = "2026-12-23"
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	srv := &pagedKBServer{convMsgs: map[string][]wire.AssistantMessage{
		"session-a": {{Seq: 1, At: start.Add(time.Hour), Role: wire.AssistantRoleUser, Text: "Synthetic unverified message"}},
	}}
	hub := startPagedKBHub(t, srv)
	dir := t.TempDir()
	ctx, sc := hubSourceContext(t, dir, day)
	reader := convsrc.Hub{H: hub}
	for i := 0; i < 2; i++ {
		if turns, err := reader.Messages(ctx, "session-a", start, end); err != nil || len(turns) != 1 {
			t.Fatalf("messages read %d: turns=%d err=%v", i, len(turns), err)
		}
	}
	srv.mu.Lock()
	calls := srv.convMsgCalls["session-a"]
	srv.convMsgs["session-a"][0].Origin = "human_direct"
	srv.mu.Unlock()
	if calls != 2 {
		t.Fatalf("empty-origin window was cached: calls=%d", calls)
	}
	if _, err := reader.Messages(ctx, "session-a", start, end); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Messages(ctx, "session-a", start, end); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	calls = srv.convMsgCalls["session-a"]
	srv.mu.Unlock()
	if calls != 3 {
		t.Fatalf("verified-origin window was not cached: calls=%d", calls)
	}
	sc.flush()
}

func TestSourceLogPartialWriteRollsBack(t *testing.T) {
	const day = "2026-12-23"
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	sc := cp.openStage1Sources(start, start.AddDate(0, 0, 1), "prompt-a", "rules-a", "sources-a")
	sc.write = func(f *os.File, p []byte) (int, error) {
		n, _ := f.Write(p[:len(p)/2])
		return n, io.ErrShortWrite
	}
	sc.save("kb.get:people:person-a", wire.KBDetail{Meta: json.RawMessage(`{"id":"person-a"}`)})
	if sc.size != 0 {
		t.Fatalf("size after rollback=%d, want 0", sc.size)
	}
	fi, err := os.Stat(filepath.Join(cp.dir, dailyStage1SourceLog))
	if err != nil || fi.Size() != 0 {
		t.Fatalf("partial record was not truncated: size=%d err=%v", fi.Size(), err)
	}
	sc.write = nil
	sc.save("kb.get:people:person-a", wire.KBDetail{Meta: json.RawMessage(`{"id":"person-a"}`)})
	var got wire.KBDetail
	if !sc.load("kb.get:people:person-a", &got) {
		t.Fatal("cache did not recover after a rolled-back partial write")
	}
	sc.flush()
}

func TestSourceLogIndexMemoryBound(t *testing.T) {
	sc := &stage1SourceCache{idx: map[string]int64{}}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 12000; i++ {
		key := fmt.Sprintf("kb.day:chat-%05d:2026-12-23", i)
		sc.idx[fmt.Sprintf("%x", []byte(key))] = int64(i)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	used := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	runtime.KeepAlive(sc)
	t.Logf("index_entries=12000 index_heap_delta_bytes=%d", used)
	if used > 5<<20 {
		t.Fatalf("index heap delta %d exceeds 5 MiB", used)
	}
}
