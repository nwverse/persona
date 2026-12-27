package curate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pagedKBServer struct {
	pages         int
	pageDelay     time.Duration
	hangPage      int // 1-based page index that blocks until release; 0 = none
	peopleHang    bool
	peopleEntries []wire.KBEntry
	recentEntries []wire.KBEntry
	details       map[string]wire.KBDetail
	dayMsgs       map[string][]wire.KBDayMessage
	recentCalls   atomic.Int32
	listPeopleCnt atomic.Int32
	mu            sync.Mutex
	release       chan struct{}
}

func startPagedKBHub(t *testing.T, srv *pagedKBServer) *ext.Hub {
	t.Helper()
	if srv.release == nil {
		srv.release = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(context.Background())
	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	t.Cleanup(func() {
		select {
		case <-srv.release:
		default:
			close(srv.release)
		}
		cancel()
		_ = fromHub.Close()
		_ = toHub.Close()
		_ = toExt.Close()
		_ = fromExt.Close()
	})
	got := make(chan *ext.Hub, 1)
	prog := ext.Program{ID: "enkeep-memory", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		got <- h
		return nil, nil
	}}
	go func() { _ = ext.Serve(ctx, toExt, toHub, prog) }()

	var wmu sync.Mutex
	send := func(fr aggPipeFrame) {
		b, _ := json.Marshal(fr)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = fromHub.Write(append(b, '\n'))
	}
	go func() {
		sc := bufio.NewScanner(fromExt)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f aggPipeFrame
			if json.Unmarshal(sc.Bytes(), &f) != nil || f.Method == "" {
				continue
			}
			go func(f aggPipeFrame) {
				out := aggPipeFrame{ID: f.ID}
				switch f.Method {
				case "kb.owner":
					out.Result, _ = json.Marshal(wire.KBOwner{Name: "Alex"})
				case "kb.recent":
					srv.recentCalls.Add(1)
					var p wire.KBRecentParams
					_ = json.Unmarshal(f.Params, &p)
					if p.ByObserved {
						out.Result, _ = json.Marshal(wire.KBRecentResult{})
					} else if srv.pages > 1 {
						page := p.Offset + 1
						if srv.hangPage == page {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						if srv.pageDelay > 0 {
							time.Sleep(srv.pageDelay)
						}
						var next *int
						if page < srv.pages {
							n := page
							next = &n
						}
						var items []wire.KBEntry
						if page == 1 {
							items = srv.recentEntries
						}
						out.Result, _ = json.Marshal(wire.KBRecentResult{Items: items, NextOffset: next})
					} else {
						out.Result, _ = json.Marshal(wire.KBRecentResult{Items: srv.recentEntries})
					}
				case "kb.list":
					var p wire.KBListParams
					_ = json.Unmarshal(f.Params, &p)
					if p.Kind == "people" {
						srv.listPeopleCnt.Add(1)
						if srv.peopleHang {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						if srv.pages > 1 {
							page := p.Offset + 1
							if srv.hangPage == page {
								select {
								case <-srv.release:
									return
								case <-ctx.Done():
									return
								}
							}
							if srv.pageDelay > 0 {
								time.Sleep(srv.pageDelay)
							}
							var next *int
							if page < srv.pages {
								n := page
								next = &n
							}
							var items []wire.KBEntry
							if page == 1 {
								items = srv.peopleEntries
							}
							out.Result, _ = json.Marshal(wire.KBListResult{Items: items, NextOffset: next})
						} else {
							out.Result, _ = json.Marshal(wire.KBListResult{Items: srv.peopleEntries})
						}
					} else {
						out.Result, _ = json.Marshal(wire.KBListResult{})
					}
				case "kb.get":
					var p wire.KBGetParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					d, ok := srv.details[p.Kind+"/"+p.ID]
					srv.mu.Unlock()
					if !ok {
						out.Error = &ext.Error{Code: wire.KBErrorCodeNotFound, Message: "missing"}
					} else {
						out.Result, _ = json.Marshal(wire.KBGetResult{Detail: d})
					}
				case "kb.day":
					var p wire.KBDayParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					ms := srv.dayMsgs[p.ID]
					srv.mu.Unlock()
					out.Result, _ = json.Marshal(wire.KBDayResult{Day: p.Day, Messages: ms})
				default:
					out.Result = json.RawMessage(`{}`)
				}
				send(out)
			}(f)
		}
	}()
	send(aggPipeFrame{ID: "init-1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	select {
	case h := <-got:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("fake paged kb hub did not initialize")
		return nil
	}
}

func TestStage1PerPageTimeoutAllowsTenSlowPagesAndFailsHungPage(t *testing.T) {
	day := "2026-12-23"
	dayStart, _ := time.ParseInLocation("2006-01-02", day, time.UTC)

	t.Run("ten slow pages succeed over per-page budget", func(t *testing.T) {
		srv := &pagedKBServer{
			pages:     10,
			pageDelay: 25 * time.Millisecond,
			recentEntries: []wire.KBEntry{
				{Kind: "chats", ID: "chat-1", Name: "Team Chat", Updated: dayStart.Add(time.Hour)},
			},
			peopleEntries: []wire.KBEntry{
				{Kind: "people", ID: "p1", Name: "Jordan"},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{
			St:                          st,
			Src:                         kbsrc.Hub{H: hub},
			Loc:                         time.UTC,
			Stage1ReadTimeout:           120 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
			Stage1AggregateReadTimeout:  4 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		entries, err := c.src(ctx).Recent(ctx, dayStart, time.Time{})
		if err != nil || len(entries) != 1 {
			t.Fatalf("expected 10 slow recent pages to succeed, got len=%d err=%v", len(entries), err)
		}
		people, err := c.src(ctx).List(ctx, "people")
		if err != nil || len(people) != 1 {
			t.Fatalf("expected 10 slow people pages to succeed, got len=%d err=%v", len(people), err)
		}
	})

	t.Run("single hung page times out on schedule", func(t *testing.T) {
		srv := &pagedKBServer{pages: 4, hangPage: 2}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{
			St:                          st,
			Src:                         kbsrc.Hub{H: hub},
			Loc:                         time.UTC,
			Stage1ReadTimeout:           100 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
			Stage1AggregateReadTimeout:  4 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		t0 := time.Now()
		_, err = c.src(ctx).Recent(ctx, dayStart, time.Time{})
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("expected ErrDailyStage1ReadTimeout on hung page, got %v", err)
		}
		if time.Since(t0) > time.Second {
			t.Fatalf("hung page timed out too slowly: %v", time.Since(t0))
		}
	})
}

type errListSource struct {
	kbsrc.Source
	listErr error
}

func (e errListSource) List(context.Context, string) ([]wire.KBEntry, error) {
	return nil, e.listErr
}

func TestPeopleListTimeoutDegradesButPauseAndSuspendPropagate(t *testing.T) {
	day := "2026-12-23"
	dayStart, _ := time.ParseInLocation("2006-01-02", day, time.UTC)

	runOnce := func(hangPeople bool) ([]Unit, *known, string) {
		srv := &pagedKBServer{
			peopleHang: hangPeople,
			peopleEntries: []wire.KBEntry{
				{Kind: "people", ID: "p1", Name: "Jordan"},
				{Kind: "people", ID: "p2", Name: "Taylor"},
			},
			recentEntries: []wire.KBEntry{
				{Kind: "chats", ID: "chat-1", Name: "Design Sync", Updated: dayStart.Add(2 * time.Hour)},
			},
			details: map[string]wire.KBDetail{
				"chats/chat-1": {Kind: "chats", ID: "chat-1", Meta: json.RawMessage(`{"id":"chat-1","name":"Design Sync","kind":"group","members":["p1"]}`)},
				"people/p1":    {Kind: "people", ID: "p1", Meta: json.RawMessage(`{"id":"p1","name":"Jordan","aliases":["JD"]}`)},
			},
			dayMsgs: map[string][]wire.KBDayMessage{
				"chat-1": {{N: 1, Text: "09:00 p1: Let us ship the patch today."}},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var logs []string
		c := &Curator{
			St:                          st,
			Src:                         kbsrc.Hub{H: hub},
			Loc:                         time.UTC,
			Stage1ReadTimeout:           100 * time.Millisecond,
			Stage1OptionalSourceTimeout: 500 * time.Millisecond,
			Stage1AggregateReadTimeout:  2 * time.Second,
			Logf:                        func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		units, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx, day, nil)
		if err != nil {
			t.Fatalf("units read failed (hangPeople=%v): %v", hangPeople, err)
		}
		k, err := c.fetchKnownEntitiesWithBudget(ctx, false, false, nil)
		if err != nil {
			t.Fatalf("fetchKnownEntitiesWithBudget failed (hangPeople=%v): %v", hangPeople, err)
		}
		_ = c.resolveAttendeePeople(ctx, []string{"Jordan"}, nil)
		return units, k, strings.Join(logs, "\n")
	}

	normalUnits, normalKnown, _ := runOnce(false)
	degradedUnits, degradedKnown, degradedLogs := runOnce(true)
	if len(normalUnits) != len(degradedUnits) || len(normalUnits) != 1 || normalUnits[0].Ref != degradedUnits[0].Ref || len(normalUnits[0].Lines) != len(degradedUnits[0].Lines) {
		t.Fatalf("units differ on people timeout: normal=%+v degraded=%+v", normalUnits, degradedUnits)
	}
	if normalKnown.people["p2"] != "Taylor" || degradedKnown.people["p2"] != "" {
		t.Fatalf("expected p2 name mapping to differ on degradation: normal=%q degraded=%q", normalKnown.people["p2"], degradedKnown.people["p2"])
	}
	if !strings.Contains(degradedLogs, "people list degraded") {
		t.Fatalf("expected degradation log line, got:\n%s", degradedLogs)
	}

	// Pause and host-pressure suspend must NOT be treated as people list degradation.
	for _, wantErr := range []error{ErrBackgroundPaused, pressure.ErrSuspended} {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{St: st, Src: errListSource{listErr: wantErr}, Loc: time.UTC}
		_, gotErr := c.fetchKnownEntitiesWithBudget(context.Background(), false, false, nil)
		if !errors.Is(gotErr, wantErr) {
			t.Fatalf("expected %v propagated from fetchKnownEntitiesWithBudget, got %v", wantErr, gotErr)
		}
		if ms := c.members(context.Background(), []string{"p1"}, false); ms != nil {
			t.Fatalf("expected nil members when %v occurred, got %+v", wantErr, ms)
		}
	}
}

type fakeConvReader struct {
	mu      sync.Mutex
	calls   atomic.Int32
	convs   []convsrc.Conversation
	turns   map[string][]convsrc.Turn
	deleted map[string]bool
}

func (f *fakeConvReader) Conversations(context.Context, time.Time, time.Time) ([]convsrc.Conversation, error) {
	f.calls.Add(1)
	return f.convs, nil
}

func (f *fakeConvReader) Messages(_ context.Context, id string, _, _ time.Time) ([]convsrc.Turn, error) {
	f.mu.Lock()
	del := f.deleted[id]
	ts := f.turns[id]
	f.mu.Unlock()
	if del {
		return nil, kbsrc.ErrNotFound
	}
	return ts, nil
}

func TestStage1SourceCheckpointReuseDeletionPrivateRefilterAndInvalidation(t *testing.T) {
	day := "2026-12-23"
	dayStart, _ := time.ParseInLocation("2006-01-02", day, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	var (
		todoMu      sync.Mutex
		deletedTodo string
		todoListCnt atomic.Int32
		todoDetCnt  atomic.Int32
	)
	todoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks":
			todoListCnt.Add(1)
			w.Header().Set(ext.TaskOwnerRowsHeader, "1")
			todoMu.Lock()
			del := deletedTodo
			todoMu.Unlock()
			rows := []map[string]any{
				{"id": "td1", "title": "Verify build", "created_at": dayStart.Add(3 * time.Hour), "updated_at": dayStart.Add(3 * time.Hour)},
				{"id": "td2", "title": "Clean temp", "created_at": dayStart.Add(4 * time.Hour), "updated_at": dayStart.Add(4 * time.Hour)},
			}
			var out []map[string]any
			for _, row := range rows {
				if row["id"] == del {
					continue
				}
				out = append(out, row)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": out})
		case r.URL.Path == "/api/v1/modules/personal-todos/items":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
			todoDetCnt.Add(1)
			ts := dayStart.Add(3 * time.Hour)
			if id == "td2" {
				ts = dayStart.Add(4 * time.Hour)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"task": map[string]any{
					"id":         id,
					"title":      "Task " + id,
					"created_at": ts,
					"updated_at": ts,
				},
			})
		case r.URL.Path == "/api/v1/sessions" || r.URL.Path == "/api/v1/interactions/history" || r.URL.Path == "/api/v1/assistant":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasPrefix(r.URL.Path, "/api/v1/todos/") && strings.HasSuffix(r.URL.Path, "/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"decisions": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer todoSrv.Close()

	makeStack := func(dir string, srv *pagedKBServer, convR *fakeConvReader) (*Curator, *dailyCheckpoint, *[]string) {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		var logs []string
		hub := startPagedKBHub(t, srv)
		cs := convsrc.With(kbsrc.Hub{H: hub}, convR, time.UTC)
		hh := &hubapi.HTTP{Base: todoSrv.URL, Token: "tok", Client: todoSrv.Client()}
		ss := srcs.With(cs, hh, time.UTC)
		c := &Curator{
			St:                          st,
			Src:                         ss,
			Loc:                         time.UTC,
			Stage1ReadTimeout:           2 * time.Second,
			Stage1OptionalSourceTimeout: 5 * time.Second,
			Stage1AggregateReadTimeout:  10 * time.Second,
			Logf:                        func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		cp, err := openDailyCheckpoint(dir, day, false, c.now, c.logf)
		if err != nil {
			t.Fatal(err)
		}
		return c, cp, &logs
	}

	dir := t.TempDir()
	srv := &pagedKBServer{
		recentEntries: []wire.KBEntry{
			{Kind: "recordings", ID: "rec-1", Name: "Morning Note", Updated: dayStart.Add(time.Hour)},
		},
		details: map[string]wire.KBDetail{
			"recordings/rec-1": {Kind: "recordings", ID: "rec-1", Meta: json.RawMessage(`{"id":"rec-1","name":"Morning Note","recorded_at":"2026-12-23T01:00:00Z"}`), Summary: "01:00 Alex: Draft plan."},
		},
	}
	convR := &fakeConvReader{
		convs: []convsrc.Conversation{
			{ID: "c1", Title: "Planning", Updated: dayStart.Add(2 * time.Hour), Origin: "user"},
			{ID: "c2", Title: "Temporary", Updated: dayStart.Add(2*time.Hour + time.Minute), Origin: "user"},
		},
		turns: map[string][]convsrc.Turn{
			"c1": {{At: dayStart.Add(2 * time.Hour), User: true, Text: "Ship phase one."}},
			"c2": {{At: dayStart.Add(2*time.Hour + time.Minute), User: true, Text: "Temporary note."}},
		},
		deleted: map[string]bool{},
	}

	// Attempt 1: populate checkpoint on disk and assert 0600 permissions.
	c1, cp1, _ := makeStack(dir, srv, convR)
	ctx1 := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c1.Stage1ReadTimeout),
		cp1.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset))
	units1, _, _, err := c1.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx1, day, nil)
	if err != nil {
		t.Fatalf("attempt 1 failed: %v", err)
	}
	ckptPath := filepath.Join(cp1.dir, dailyStage1Sources)
	fi, err := os.Stat(ckptPath)
	if err != nil {
		t.Fatalf("expected stage1-sources.json written: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", fi.Mode().Perm())
	}

	// Attempt 2: retry must make 0 conversation list calls, 0 todo detail calls (1 list call allowed),
	// and produce identical units.
	convR.calls.Store(0)
	todoListCnt.Store(0)
	todoDetCnt.Store(0)
	c2, cp2, logs2 := makeStack(dir, srv, convR)
	ctx2 := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c2.Stage1ReadTimeout),
		cp2.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset))
	units2, _, _, err := c2.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx2, day, nil)
	if err != nil {
		t.Fatalf("attempt 2 failed: %v", err)
	}
	if convR.calls.Load() != 0 || todoDetCnt.Load() != 0 || todoListCnt.Load() != 1 {
		t.Fatalf("unexpected retry calls: conv=%d todoList=%d todoDetail=%d", convR.calls.Load(), todoListCnt.Load(), todoDetCnt.Load())
	}
	refsOf := func(us []Unit) []string {
		out := make([]string, len(us))
		for i, u := range us {
			out[i] = u.Ref
		}
		return out
	}
	if !slices.Equal(refsOf(units1), refsOf(units2)) {
		t.Fatalf("retry units mismatch: %v vs %v", refsOf(units1), refsOf(units2))
	}
	if !strings.Contains(strings.Join(*logs2, "\n"), "reused=") {
		t.Fatalf("expected reused= log on retry, got %v", *logs2)
	}

	// Attempt 3: before retry, mark rec-1 private, delete todo td2, and delete conversation c2.
	// None of the three may appear in retry units.
	srv.mu.Lock()
	srv.details["recordings/rec-1"] = wire.KBDetail{
		Kind: "recordings", ID: "rec-1",
		Meta:    json.RawMessage(`{"id":"rec-1","name":"Morning Note","private":true,"recorded_at":"2026-12-23T01:00:00Z"}`),
		Summary: "01:00 Alex: Secret content.",
	}
	srv.mu.Unlock()
	todoMu.Lock()
	deletedTodo = "td2"
	todoMu.Unlock()
	convR.mu.Lock()
	convR.deleted["c2"] = true
	convR.mu.Unlock()

	c3, cp3, _ := makeStack(dir, srv, convR)
	ctx3 := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c3.Stage1ReadTimeout),
		cp3.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset))
	units3, _, _, err := c3.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx3, day, nil)
	if err != nil {
		t.Fatalf("attempt 3 failed: %v", err)
	}
	for _, u := range units3 {
		if u.Ref == "recordings/rec-1" || u.Ref == "todos/td2" || u.Ref == "chats/"+convsrc.Prefix+"c2" {
			t.Fatalf("deleted/private unit %s leaked through checkpoint retry", u.Ref)
		}
	}

	// Attempt 4: mismatched version invalidates checkpoint and re-reads without error.
	convR.calls.Store(0)
	todoDetCnt.Store(0)
	c4, cp4, _ := makeStack(dir, srv, convR)
	ctx4 := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c4.Stage1ReadTimeout),
		cp4.openStage1Sources(dayStart, dayEnd, "different-prompt-version", schema.Ruleset))
	if _, _, _, err := c4.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx4, day, nil); err != nil {
		t.Fatalf("version mismatch retry failed: %v", err)
	}
	if convR.calls.Load() == 0 || todoDetCnt.Load() == 0 {
		t.Fatalf("expected re-read on version mismatch, got conv=%d todoDetail=%d", convR.calls.Load(), todoDetCnt.Load())
	}

	// Attempt 5: corrupted checkpoint file invalidates and re-reads without error.
	if err := os.WriteFile(ckptPath, []byte("{corrupted-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	convR.calls.Store(0)
	todoDetCnt.Store(0)
	c5, cp5, _ := makeStack(dir, srv, convR)
	ctx5 := withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c5.Stage1ReadTimeout),
		cp5.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset))
	if _, _, _, err := c5.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx5, day, nil); err != nil {
		t.Fatalf("corrupted checkpoint retry failed: %v", err)
	}
	if convR.calls.Load() == 0 || todoDetCnt.Load() == 0 {
		t.Fatalf("expected re-read on corrupted checkpoint, got conv=%d todoDetail=%d", convR.calls.Load(), todoDetCnt.Load())
	}

	// Dry-run must not write stage1-sources.json.
	_ = os.Remove(ckptPath)
	ctxDry := withDryRunContext(withStage1SourceCache(withStage1ReadBudget(context.Background(), day, c5.Stage1ReadTimeout),
		cp5.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset)))
	if _, _, _, err := c5.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctxDry, day, nil); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if _, err := os.Stat(ckptPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not write stage1-sources.json")
	}
}
