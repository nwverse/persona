package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// slowSource answers a page only when let go.
type slowSource struct {
	*fakeHubSource
	gate chan struct{}
}

func (s *slowSource) SessionItems(ctx context.Context, mid, sid string, after int) (itemsPage, error) {
	<-s.gate
	return s.fakeHubSource.SessionItems(ctx, mid, sid, after)
}

// A conversation is read to its end, past the first page; then only what is new is read, what is known shows at once,
// and the page is told when there is more.
func TestConversationIsReadToItsEndThenOnlyOn(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	src := &slowSource{fakeHubSource: &fakeHubSource{pageSize: 20, wroteAll: "hub", msgs: map[string][]wire.AssistantMessage{}}, gate: make(chan struct{}, 99)}
	add := func(n int) {
		for range n {
			i := len(src.msgs["conv"]) + 1
			src.msgs["conv"] = append(src.msgs["conv"], wire.AssistantMessage{Seq: i, At: now, Role: "assistant", Text: fmt.Sprintf("file: /work/trip/%02d.md", i)})
		}
	}
	add(35)
	changed := make(chan struct{}, 9)
	c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
	c.firstWait, c.changed = 20*time.Millisecond, func() { changed <- struct{}{} }
	app := &App{Collector: c, Now: func() time.Time { return now }}
	show := func() (int, bool) {
		raw, _ := json.Marshal(panel(t, app, tripChat, pageState{}, "", nil))
		return strings.Count(string(raw), `"type":"row"`), strings.Contains(string(raw), enTexts.reading)
	}

	if n, reading := show(); n != 0 || !reading {
		t.Fatalf("before the hub answers: %d files, reading=%v; want it to say it is looking", n, reading)
	}
	for range 4 {
		src.gate <- struct{}{}
	}
	<-changed
	if n, reading := show(); n != 35 || reading {
		t.Fatalf("read to the end: %d files, reading=%v, want 35", n, reading)
	}
	src.calls.Store(0)
	add(1)
	now = now.Add(time.Minute)
	if n, reading := show(); n != 35 || reading {
		t.Fatalf("while reading on: %d files, reading=%v, want the 35 known", n, reading)
	}
	src.gate <- struct{}{}
	<-changed
	if n, _ := show(); n != 36 || src.calls.Load() != 2 {
		t.Fatalf("read on: %d files in %d requests, want 36 in 2 (may it be read, its lines)", n, src.calls.Load())
	}
	show()
	if src.calls.Load() != 2 {
		t.Errorf("a conversation just read is read again")
	}

	// a refresh reads anew, so what was taken back goes
	src.msgs["conv"] = src.msgs["conv"][:5]
	close(src.gate)
	if got := strings.Fields(rowTitles(panel(t, app, tripChat, pageState{}, "refresh", nil))); len(got) != 5 {
		t.Errorf("after a refresh: %v", got)
	}
}

// An unreachable computer is an error, not an empty conversation; an ended session is read again; another history of
// the same session starts over.
func TestAgentSessionErrorsEventsAndNewHistory(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	item := func(seq int, name string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "text", Role: "assistant", Text: "file: /work/trip/" + name}
	}
	src := &fakeHubSource{failure: errors.New("offline"), history: "a", machines: []hubMachine{{ID: "m2", Name: "Studio Laptop"}},
		items: map[string][]hubSessionItem{"m2/s": {item(1, "one.md")}}}
	clock := func() time.Time { return now }
	app := &App{Collector: NewCollector(src, "/home/alex-example", clock), Now: clock}
	session := &wire.UIConversation{Kind: wire.UIConversationKindAgent, ID: "s", MachineID: "m2"}
	show := func() string {
		raw, _ := json.Marshal(panel(t, app, session, pageState{}, "", nil))
		return string(raw)
	}
	if got := show(); !strings.Contains(got, enTexts.errorTitle) {
		t.Errorf("offline: %s", got)
	}
	ended := func(id string) {
		if _, err := app.HandleEvent(context.Background(), "agent.finished", json.RawMessage(`{"machine_id":"m2","session_id":"`+id+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	src.failure = nil
	ended("s")
	if got := show(); !strings.Contains(got, "one.md") || !strings.Contains(got, "Studio Laptop") {
		t.Errorf("after it ended: %s", got)
	}
	src.calls.Store(0)
	ended("another")
	show()
	if src.calls.Load() != 0 {
		t.Error("another session's end reads this one again")
	}
	src.history, src.items["m2/s"] = "b", []hubSessionItem{item(1, "two.md")}
	ended("s")
	show()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if got := show(); strings.Contains(got, "two.md") && !strings.Contains(got, "one.md") {
			return
		}
	}
	t.Errorf("another history: %s", show())
}

// The hub keeps a conversation back for a moment after a turn, until it knows what the turn was about: the panel hides
// what it had, and shows it again by itself.
func TestConversationKeptBackForAMoment(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	src := messagesNaming(now, "/work/trip/plan.md")
	clock := func() time.Time { return now }
	app := &App{Collector: NewCollector(src, "/home/alex-example", clock), Now: clock}
	show := func(action string) *wire.View { return panel(t, app, tripChat, pageState{}, action, nil) }
	if got := rowTitles(show("")); got != "plan.md" {
		t.Fatalf("lists %q", got)
	}
	src.failure = errGone
	if v := show("refresh"); rowTitles(v) != "" || v.RefreshAfter == 0 || v.RefreshAfter > 60 {
		t.Errorf("kept back: lists %q, looks again after %d s", rowTitles(v), v.RefreshAfter)
	}
	src.failure = nil
	now = now.Add(15 * time.Second)
	show("")
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && rowTitles(show("")) != "plan.md"; time.Sleep(5 * time.Millisecond) {
	}
	if got := rowTitles(show("")); got != "plan.md" {
		t.Errorf("given again: lists %q", got)
	}
}

type filteredPagesSource struct {
	*fakeHubSource
	mu        sync.Mutex
	pages     map[int]itemsPage
	requested []int
}

func (s *filteredPagesSource) SessionItems(_ context.Context, _, _ string, after int) (itemsPage, error) {
	s.mu.Lock()
	s.requested = append(s.requested, after)
	page, ok := s.pages[after]
	s.mu.Unlock()
	if !ok {
		return itemsPage{}, fmt.Errorf("unexpected after_seq=%d", after)
	}
	return page, nil
}

func (s *filteredPagesSource) SessionEnd(_ context.Context, _, _ string) (int, error) {
	return 100, nil
}

// An empty filtered page that still advances to_seq with more_after=true must advance the cursor instead of stopping
// early and dropping later pages' artifacts.
func TestEmptyFilteredPageAdvancesWithToSeq(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	wrote := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "tool_use", ToolName: "Write", ToolInput: json.RawMessage(`{"file_path":"` + path + `"}`)}
	}
	said := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "text", Role: "assistant", Text: "file: " + path}
	}

	t.Run("realHubSource decodes to_seq on items and session end", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("limit") == "1" {
				_, _ = w.Write([]byte(`{"items":[],"to_seq":85,"more_after":false,"history":"h1"}`))
				return
			}
			switch r.URL.Query().Get("after_seq") {
			case "0":
				_, _ = w.Write([]byte(`{"items":[],"to_seq":40,"more_after":true,"history":"h1"}`))
			case "40":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items":      []hubSessionItem{wrote(50, "/work/trip/plan.md"), said(55, "/work/trip/plan.md")},
					"to_seq":     85,
					"more_after": false,
					"history":    "h1",
				})
			default:
				http.Error(w, "unexpected after_seq", http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		src := newRealHubSource(nil, srv.URL, "token")
		end, err := src.SessionEnd(context.Background(), "m1", "s1")
		if err != nil || end != 85 {
			t.Fatalf("SessionEnd = (%d, %v), want (85, nil)", end, err)
		}
		page, err := src.SessionItems(context.Background(), "m1", "s1", 0)
		if err != nil {
			t.Fatalf("SessionItems(0): %v", err)
		}
		if page.ToSeq != 40 || !page.MoreAfter {
			t.Fatalf("SessionItems(0) = %+v, want ToSeq=40 MoreAfter=true", page)
		}
	})

	t.Run("collector reads past empty filtered pages and saves to_seq cursor", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0:  {Items: nil, ToSeq: 40, MoreAfter: true, History: "h1"},
				40: {Items: []hubSessionItem{wrote(50, "/work/trip/later.md"), said(55, "/work/trip/later.md")}, ToSeq: 80, MoreAfter: true, History: "h1"},
				80: {Items: nil, ToSeq: 100, MoreAfter: false, History: "h1"},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done {
			t.Fatalf("Show = (%v, done=%v, err=%v), want 1 artifact", files, done, err)
		}
		if len(files) != 1 || files[0].Title != "later.md" {
			t.Fatalf("files = %+v, want [later.md]", files)
		}
		saved := c.saved.load(focus)
		if saved == nil || saved.After != 100 {
			t.Fatalf("saved cursor = %+v, want After=100", saved)
		}
	})

	t.Run("legacy hub without to_seq still advances by item seq and terminates on empty page", func(t *testing.T) {
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0:  {Items: []hubSessionItem{wrote(10, "/work/trip/legacy.md"), said(12, "/work/trip/legacy.md")}, MoreAfter: true, History: "h1"},
				12: {Items: nil, MoreAfter: true, History: "h1"},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.firstWait = 5 * time.Second
		files, done, err := c.Show(context.Background(), Focus{MachineID: "m1", ID: "s1"}, false)
		if err != nil || !done {
			t.Fatalf("Show = (%v, done=%v, err=%v)", files, done, err)
		}
		if len(files) != 1 || files[0].Title != "legacy.md" {
			t.Fatalf("files = %+v, want [legacy.md]", files)
		}
	})
}

type lookupSource struct {
	*fakeHubSource
	mu       sync.Mutex
	endErr   map[string]error
	itemsErr map[string]error
}

func (s *lookupSource) SessionEnd(ctx context.Context, mid, sid string) (int, error) {
	s.mu.Lock()
	err, custom := s.endErr[mid]
	s.mu.Unlock()
	if custom {
		if err != nil {
			return 0, err
		}
		return s.fakeHubSource.SessionEnd(ctx, mid, sid)
	}
	return s.fakeHubSource.SessionEnd(ctx, mid, sid)
}

func (s *lookupSource) SessionItems(ctx context.Context, mid, sid string, after int) (itemsPage, error) {
	s.mu.Lock()
	err, custom := s.itemsErr[mid]
	s.mu.Unlock()
	if custom && err != nil {
		return itemsPage{}, err
	}
	return s.fakeHubSource.SessionItems(ctx, mid, sid, after)
}

// Transient machine lookup errors must surface as retryable errors instead of latching blind, and once a previously
// blind conversation becomes readable again, a subsequent non-forced read must clear blind and restore its artifacts.
func TestBlindClearsOnRecoveryAndTransientLookupErrorsAreRetained(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	chat := Focus{ID: "chat"}
	wrote := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "tool_use", ToolName: "Write", ToolInput: json.RawMessage(`{"file_path":"` + path + `"}`)}
	}
	said := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "text", Role: "assistant", Text: "file: " + path}
	}

	t.Run("non-gone lookup failure returns retryable error instead of marking blind", func(t *testing.T) {
		origRetry := readAgainAfter
		readAgainAfter = []time.Duration{time.Millisecond}
		defer func() { readAgainAfter = origRetry }()

		transient := errors.New("GET /items: HTTP 503")
		src := &lookupSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}, {ID: "m2", Kind: "remote", Name: "Work Mac"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 1, At: now, Role: "assistant", Text: "file: /work/trip/plan.md"}}},
				items:    map[string][]hubSessionItem{"m2/chat": {wrote(1, "/work/trip/plan.md"), said(2, "/work/trip/plan.md")}},
				cwd:      "/work",
			},
			endErr: map[string]error{"m1": errGone, "m2": transient},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.firstWait = 5 * time.Second

		files, done, err := c.Show(context.Background(), chat, false)
		if !errors.Is(err, transient) || !done || len(files) != 0 {
			t.Fatalf("transient failure: files=%v done=%v err=%v, want %v", files, done, err, transient)
		}
		if c.Blind(chat) {
			t.Fatalf("conversation marked blind on transient lookup failure")
		}

		// When the transient failure clears, the next read recovers without needing force.
		src.mu.Lock()
		delete(src.endErr, "m2")
		src.mu.Unlock()
		now = now.Add(time.Minute)
		files, done, err = c.Show(context.Background(), chat, false)
		if err != nil || !done || len(files) != 1 || files[0].Title != "plan.md" {
			t.Fatalf("after recovery: files=%+v done=%v err=%v, want [plan.md]", files, done, err)
		}
		if c.Blind(chat) {
			t.Fatalf("conversation remained blind after successful lookup")
		}
	})

	t.Run("blind clears on next read once session becomes available again", func(t *testing.T) {
		src := &lookupSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 1, At: now, Role: "assistant", Text: "file: /work/trip/plan.md"}}},
				items:    map[string][]hubSessionItem{},
				cwd:      "/work",
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.firstWait = 5 * time.Second

		// First read: every machine confirms errGone -> blind.
		files, done, err := c.Show(context.Background(), chat, false)
		if err != nil || !done || len(files) != 0 || !c.Blind(chat) {
			t.Fatalf("initial blind read: files=%v done=%v err=%v blind=%v", files, done, err, c.Blind(chat))
		}

		// Session becomes available on m1; after cacheTTL, a normal (non-forced) read should recover and clear blind.
		src.items["m1/chat"] = []hubSessionItem{wrote(1, "/work/trip/plan.md"), said(2, "/work/trip/plan.md")}
		now = now.Add(time.Minute)
		c.Show(context.Background(), chat, false)
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			files, _, err = c.Show(context.Background(), chat, false)
			if err == nil && !c.Blind(chat) && len(files) == 1 && files[0].Title == "plan.md" {
				return
			}
		}
		t.Fatalf("after session returned: files=%+v err=%v blind=%v, want [plan.md] and blind=false", files, err, c.Blind(chat))
	})

	t.Run("blind set on known host clears once SessionItems succeeds again", func(t *testing.T) {
		src := &lookupSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 1, At: now, Role: "assistant", Text: "file: /work/trip/plan.md"}}},
				items:    map[string][]hubSessionItem{"m1/chat": {wrote(1, "/work/trip/plan.md"), said(2, "/work/trip/plan.md")}},
				cwd:      "/work",
			},
			itemsErr: map[string]error{"m1": errGone},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.firstWait = 5 * time.Second

		// SessionEnd finds m1 (cv.host="m1"), then SessionItems returns errGone -> cv.blind=true while cv.host="m1".
		_, done, err := c.Show(context.Background(), chat, false)
		if err != nil || !done || !c.Blind(chat) {
			t.Fatalf("initial read: done=%v err=%v blind=%v", done, err, c.Blind(chat))
		}

		// Once SessionItems works again, a normal read after cacheTTL must not stay stuck in blind.
		src.mu.Lock()
		delete(src.itemsErr, "m1")
		src.mu.Unlock()
		now = now.Add(time.Minute)
		c.Show(context.Background(), chat, false)
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			files, _, err := c.Show(context.Background(), chat, false)
			if err == nil && !c.Blind(chat) && len(files) == 1 && files[0].Title == "plan.md" {
				return
			}
		}
		files, _, err := c.Show(context.Background(), chat, false)
		t.Fatalf("after SessionItems recovered on known host: files=%+v err=%v blind=%v", files, err, c.Blind(chat))
	})
}

// Partial or non-contiguous history pages must never advance the durable/in-memory cursor past missing ranges or mark
// the conversation whole; once complete coverage returns, the next normal read rereads the missing range and finds its
// artifacts.
func TestPartialOrGappedPagesDoNotAdvanceOrPersistCursor(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	wrote := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "tool_use", ToolName: "Write", ToolInput: json.RawMessage(`{"file_path":"` + path + `"}`)}
	}
	said := func(seq int, path string) hubSessionItem {
		return hubSessionItem{Seq: seq, TS: now, Kind: "text", Role: "assistant", Text: "file: " + path}
	}
	intPtr := func(v int) *int { return &v }

	t.Run("partial page does not advance cursor, mark whole, or persist cache, and recovers when full history returns", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     []hubSessionItem{wrote(10, "/work/trip/early.md"), said(12, "/work/trip/early.md")},
					FromSeq:   intPtr(0),
					ToSeq:     20,
					MoreAfter: true,
					History:   "h1",
				},
				20: {
					// Partial durable fallback skips [21..79] and reports to_seq=100 for a later segment.
					Items:     []hubSessionItem{wrote(90, "/work/trip/late.md"), said(95, "/work/trip/late.md")},
					FromSeq:   intPtr(80),
					ToSeq:     100,
					MoreAfter: false,
					Partial:   true,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done {
			t.Fatalf("partial read: files=%+v done=%v err=%v", files, done, err)
		}
		if len(files) != 2 {
			t.Fatalf("partial read files = %+v, want 2 visible artifacts", files)
		}
		if saved := c.saved.load(focus); saved != nil {
			t.Fatalf("partial read persisted cache cursor: %+v, want nil", saved)
		}
		c.mu.Lock()
		cv := c.conversations[focus]
		afterAfterPartial, wholeAfterPartial := cv.after, cv.whole
		c.mu.Unlock()
		if afterAfterPartial != 20 || wholeAfterPartial {
			t.Fatalf("after partial read: after=%d whole=%v, want after=20 whole=false", afterAfterPartial, wholeAfterPartial)
		}

		// Full history becomes available with the missing artifact in [21..79].
		src.mu.Lock()
		src.requested = nil
		src.pages[20] = itemsPage{
			Items:     []hubSessionItem{wrote(50, "/work/trip/missed.md"), said(55, "/work/trip/missed.md")},
			FromSeq:   intPtr(20),
			ToSeq:     80,
			MoreAfter: true,
			Partial:   false,
			History:   "h1",
		}
		src.pages[80] = itemsPage{
			Items:     []hubSessionItem{wrote(90, "/work/trip/late.md"), said(95, "/work/trip/late.md")},
			FromSeq:   intPtr(80),
			ToSeq:     100,
			MoreAfter: false,
			Partial:   false,
			History:   "h1",
		}
		src.mu.Unlock()

		now = now.Add(time.Minute)
		files, done, err = c.Show(context.Background(), focus, false)
		if err != nil || !done {
			t.Fatalf("recovery read: files=%+v done=%v err=%v", files, done, err)
		}
		if len(files) != 3 {
			t.Fatalf("recovery read files = %+v, want 3 artifacts including missed.md", files)
		}
		var names []string
		for _, f := range files {
			names = append(names, f.Title)
		}
		if got := strings.Join(names, " "); !strings.Contains(got, "missed.md") {
			t.Fatalf("recovery read missing missed.md: %q", got)
		}
		saved := c.saved.load(focus)
		if saved == nil || saved.After != 100 {
			t.Fatalf("after full recovery: saved=%+v, want After=100", saved)
		}
	})

	t.Run("partial empty page with more_after does not skip past missing range", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     nil,
					FromSeq:   intPtr(0),
					ToSeq:     60,
					MoreAfter: true,
					Partial:   true,
					History:   "h1",
				},
				60: {
					Items:     []hubSessionItem{wrote(70, "/work/trip/tail.md"), said(75, "/work/trip/tail.md")},
					FromSeq:   intPtr(60),
					ToSeq:     100,
					MoreAfter: false,
					Partial:   false,
					History:   "h1",
				},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		if _, done, err := c.Show(context.Background(), focus, false); err != nil || !done {
			t.Fatalf("Show: done=%v err=%v", done, err)
		}
		if saved := c.saved.load(focus); saved != nil {
			t.Fatalf("partial empty page persisted cache: %+v, want nil", saved)
		}
		c.mu.Lock()
		cv := c.conversations[focus]
		afterVal, wholeVal := cv.after, cv.whole
		c.mu.Unlock()
		if afterVal != 0 || wholeVal {
			t.Fatalf("partial empty page advanced cursor: after=%d whole=%v, want after=0 whole=false", afterVal, wholeVal)
		}
	})

	t.Run("disjoint from_seq greater than cursor does not advance cursor or persist gap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     []hubSessionItem{wrote(10, "/work/trip/a.md"), said(11, "/work/trip/a.md")},
					FromSeq:   intPtr(0),
					ToSeq:     20,
					MoreAfter: true,
					History:   "h1",
				},
				20: {
					// Disjoint continuation: from_seq=50 > requested after=20, leaving [21..50] unread.
					Items:     []hubSessionItem{wrote(60, "/work/trip/b.md"), said(61, "/work/trip/b.md")},
					FromSeq:   intPtr(50),
					ToSeq:     100,
					MoreAfter: false,
					History:   "h1",
				},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		if _, done, err := c.Show(context.Background(), focus, false); err != nil || !done {
			t.Fatalf("Show: done=%v err=%v", done, err)
		}
		if saved := c.saved.load(focus); saved != nil {
			t.Fatalf("gapped page persisted cache: %+v, want nil", saved)
		}
		c.mu.Lock()
		cv := c.conversations[focus]
		afterVal, wholeVal := cv.after, cv.whole
		c.mu.Unlock()
		if afterVal != 20 || wholeVal {
			t.Fatalf("gapped page advanced cursor: after=%d whole=%v, want after=20 whole=false", afterVal, wholeVal)
		}
	})

	t.Run("partial tail after a previously complete read keeps earlier artifacts and rereads on recovery", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     []hubSessionItem{wrote(10, "/work/trip/first.md"), said(11, "/work/trip/first.md")},
					FromSeq:   intPtr(0),
					ToSeq:     20,
					MoreAfter: false,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		// First complete read persists After=20.
		if files, done, err := c.Show(context.Background(), focus, false); err != nil || !done || len(files) != 1 {
			t.Fatalf("first read: files=%+v done=%v err=%v", files, done, err)
		}
		if saved := c.saved.load(focus); saved == nil || saved.After != 20 {
			t.Fatalf("first saved = %+v, want After=20", saved)
		}

		// Second read gets a partial page for after=20: must not advance saved After or cv.after past 20.
		src.mu.Lock()
		src.pages[20] = itemsPage{
			Items:     []hubSessionItem{wrote(90, "/work/trip/tail.md"), said(91, "/work/trip/tail.md")},
			FromSeq:   intPtr(80),
			ToSeq:     100,
			MoreAfter: false,
			Partial:   true,
			History:   "h1",
		}
		src.mu.Unlock()
		now = now.Add(time.Minute)
		c.Show(context.Background(), focus, false)
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			c.mu.Lock()
			busy := c.conversations[focus].busy
			c.mu.Unlock()
			if busy == nil {
				break
			}
		}
		if saved := c.saved.load(focus); saved == nil || saved.After != 20 {
			t.Fatalf("saved after partial tail = %+v, want After=20 preserved", saved)
		}
		c.mu.Lock()
		afterVal, wholeVal := c.conversations[focus].after, c.conversations[focus].whole
		c.mu.Unlock()
		if afterVal != 20 || wholeVal {
			t.Fatalf("after partial tail: after=%d whole=%v, want after=20 whole=false", afterVal, wholeVal)
		}

		// Third read when full history returns discovers [21..80] and persists After=100.
		src.mu.Lock()
		src.pages[20] = itemsPage{
			Items:     []hubSessionItem{wrote(50, "/work/trip/middle.md"), said(51, "/work/trip/middle.md")},
			FromSeq:   intPtr(20),
			ToSeq:     80,
			MoreAfter: true,
			History:   "h1",
		}
		src.pages[80] = itemsPage{
			Items:     []hubSessionItem{wrote(90, "/work/trip/tail.md"), said(91, "/work/trip/tail.md")},
			FromSeq:   intPtr(80),
			ToSeq:     100,
			MoreAfter: false,
			History:   "h1",
		}
		src.mu.Unlock()
		now = now.Add(time.Minute)
		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done || len(files) != 3 {
			t.Fatalf("recovery read: files=%+v done=%v err=%v, want 3 artifacts", files, done, err)
		}
		if saved := c.saved.load(focus); saved == nil || saved.After != 100 {
			t.Fatalf("saved after recovery = %+v, want After=100", saved)
		}
	})

	t.Run("cleared conversation with clear_floor_seq reads past first page and persists cursor", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 50, At: now, Role: "assistant", Text: "ok"}}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					// Hub clamps after_seq=0 to clear_floor_seq=30 and returns from_seq=30 with more_after=true.
					Items:         []hubSessionItem{wrote(35, "/work/trip/post-clear-1.md"), said(36, "/work/trip/post-clear-1.md")},
					ClearFloorSeq: 30,
					FromSeq:       intPtr(30),
					ToSeq:         50,
					MoreAfter:     true,
					History:       "h2",
				},
				50: {
					Items:         []hubSessionItem{wrote(60, "/work/trip/post-clear-2.md"), said(61, "/work/trip/post-clear-2.md")},
					ClearFloorSeq: 30,
					FromSeq:       intPtr(50),
					ToSeq:         80,
					MoreAfter:     false,
					History:       "h2",
				},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{ID: "chat"}

		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done {
			t.Fatalf("Show = (%+v, done=%v, err=%v)", files, done, err)
		}
		if len(files) != 2 {
			t.Fatalf("files = %+v, want 2 post-clear artifacts across both pages", files)
		}
		saved := c.saved.load(focus)
		if saved == nil || saved.After != 80 {
			t.Fatalf("saved = %+v, want After=80", saved)
		}
		c.mu.Lock()
		afterVal, wholeVal := c.conversations[focus].after, c.conversations[focus].whole
		c.mu.Unlock()
		if afterVal != 80 || !wholeVal {
			t.Fatalf("after cleared read: after=%d whole=%v, want after=80 whole=true", afterVal, wholeVal)
		}
	})

	t.Run("cleared conversation with clear_floor_seq and a real gap still rejects gap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					// Clear floor is 30, but from_seq=45 leaves [31..45] missing.
					Items:         []hubSessionItem{wrote(50, "/work/trip/after-gap.md"), said(51, "/work/trip/after-gap.md")},
					ClearFloorSeq: 30,
					FromSeq:       intPtr(45),
					ToSeq:         60,
					MoreAfter:     false,
					History:       "h2",
				},
			},
		}
		c := NewCollector(src, "/home/alex-example", func() time.Time { return now })
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{MachineID: "m1", ID: "s1"}

		if _, done, err := c.Show(context.Background(), focus, false); err != nil || !done {
			t.Fatalf("Show: done=%v err=%v", done, err)
		}
		if saved := c.saved.load(focus); saved != nil {
			t.Fatalf("gapped clear-floor page persisted cache: %+v, want nil", saved)
		}
		c.mu.Lock()
		afterVal, wholeVal := c.conversations[focus].after, c.conversations[focus].whole
		c.mu.Unlock()
		if afterVal != 0 || wholeVal {
			t.Fatalf("gapped clear-floor page advanced cursor: after=%d whole=%v, want after=0 whole=false", afterVal, wholeVal)
		}
	})

	t.Run("repeated refreshes while partial do not duplicate cited or runs", func(t *testing.T) {
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 95, At: now, Role: "assistant", Text: "ok"}}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items: []hubSessionItem{
						{Seq: 85, TS: now, Kind: "tool_use", ToolUseID: "run-1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"python3 draw.py --out /work/trip/chart.png"}`)},
						{Seq: 86, TS: now.Add(time.Second), Kind: "tool_result", ToolUseID: "run-1"},
						said(90, "/work/trip/chart.png"),
					},
					FromSeq:   intPtr(80),
					ToSeq:     100,
					MoreAfter: false,
					Partial:   true,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.firstWait = 5 * time.Second
		focus := Focus{ID: "chat"}

		for range 5 {
			files, done, err := c.Show(context.Background(), focus, false)
			if err != nil || !done || len(files) != 1 {
				t.Fatalf("Show: files=%+v done=%v err=%v", files, done, err)
			}
			now = now.Add(time.Minute)
		}
		c.mu.Lock()
		cv := c.conversations[focus]
		citedCount, runsCount := len(cv.cited), len(cv.runs)
		c.mu.Unlock()
		if citedCount != 1 || runsCount != 1 {
			t.Fatalf("repeated partial refreshes duplicated state: cited=%d runs=%d, want 1 and 1", citedCount, runsCount)
		}
	})

	t.Run("rising clear_floor_seq without history change discards pre-clear artifacts", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 50, At: now, Role: "assistant", Text: "ok"}}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     []hubSessionItem{wrote(10, "/work/trip/pre-clear.md"), said(11, "/work/trip/pre-clear.md")},
					FromSeq:   intPtr(0),
					ToSeq:     20,
					MoreAfter: false,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{ID: "chat"}

		if files, done, err := c.Show(context.Background(), focus, false); err != nil || !done || len(files) != 1 || files[0].Title != "pre-clear.md" {
			t.Fatalf("initial read: files=%+v done=%v err=%v", files, done, err)
		}

		// Conversation is cleared at seq 30 (even if history stays the same).
		src.mu.Lock()
		src.pages[20] = itemsPage{
			Items:         []hubSessionItem{wrote(35, "/work/trip/fresh.md"), said(36, "/work/trip/fresh.md")},
			ClearFloorSeq: 30,
			FromSeq:       intPtr(30),
			ToSeq:         40,
			MoreAfter:     false,
			History:       "h1",
		}
		src.pages[0] = itemsPage{
			Items:         []hubSessionItem{wrote(35, "/work/trip/fresh.md"), said(36, "/work/trip/fresh.md")},
			ClearFloorSeq: 30,
			FromSeq:       intPtr(30),
			ToSeq:         40,
			MoreAfter:     false,
			History:       "h1",
		}
		src.mu.Unlock()
		now = now.Add(time.Minute)
		c.Show(context.Background(), focus, false)
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
			files, _, err := c.Show(context.Background(), focus, false)
			if err == nil && len(files) == 1 && files[0].Title == "fresh.md" {
				saved := c.saved.load(focus)
				if saved == nil || saved.After != 40 || saved.ClearFloor != 30 {
					t.Fatalf("saved after clear = %+v, want After=40 ClearFloor=30", saved)
				}
				return
			}
		}
		files, _, err := c.Show(context.Background(), focus, false)
		t.Fatalf("after clear_floor_seq rose: files=%+v err=%v, want [fresh.md] only", files, err)
	})

	t.Run("rising clear_floor_seq after partial read at cursor zero discards pre-clear artifacts", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "cache", savedFolder)
		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 50, At: now, Role: "assistant", Text: "ok"}}},
				cwd:      "/work",
			},
			pages: map[int]itemsPage{
				0: {
					Items:     []hubSessionItem{wrote(10, "/work/trip/pre-clear-partial.md"), said(11, "/work/trip/pre-clear-partial.md")},
					FromSeq:   intPtr(5),
					ToSeq:     20,
					MoreAfter: false,
					Partial:   true,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.saved.dir = dir
		c.firstWait = 5 * time.Second
		focus := Focus{ID: "chat"}

		// First read is partial: folds pre-clear-partial.md while cv.after remains 0.
		if files, done, err := c.Show(context.Background(), focus, false); err != nil || !done || len(files) != 1 || files[0].Title != "pre-clear-partial.md" {
			t.Fatalf("initial partial read: files=%+v done=%v err=%v", files, done, err)
		}
		c.mu.Lock()
		if gotAfter := c.conversations[focus].after; gotAfter != 0 {
			c.mu.Unlock()
			t.Fatalf("after initial partial read: after=%d, want 0", gotAfter)
		}
		c.mu.Unlock()

		// Conversation is cleared at seq 30 with the same history token.
		src.mu.Lock()
		src.pages[0] = itemsPage{
			Items:         []hubSessionItem{wrote(35, "/work/trip/post-clear.md"), said(36, "/work/trip/post-clear.md")},
			ClearFloorSeq: 30,
			FromSeq:       intPtr(30),
			ToSeq:         40,
			MoreAfter:     false,
			History:       "h1",
		}
		src.mu.Unlock()
		now = now.Add(time.Minute)
		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done || len(files) != 1 || files[0].Title != "post-clear.md" {
			t.Fatalf("after clear_floor_seq rose from partial cursor 0: files=%+v done=%v err=%v, want [post-clear.md]", files, done, err)
		}
	})

	t.Run("unmatched tool_result on partial page replays once its tool_use gap heals", func(t *testing.T) {
		workDir := t.TempDir()
		outFile := filepath.Join(workDir, "report.pdf")
		if err := os.WriteFile(outFile, []byte("%PDF-1.4"), 0o600); err != nil {
			t.Fatal(err)
		}
		runStart := now
		runEnd := now.Add(2 * time.Minute)
		writtenAt := now.Add(time.Minute)
		if err := os.Chtimes(outFile, writtenAt, writtenAt); err != nil {
			t.Fatal(err)
		}

		src := &filteredPagesSource{
			fakeHubSource: &fakeHubSource{
				machines: []hubMachine{{ID: "m1", Kind: "local"}},
				msgs:     map[string][]wire.AssistantMessage{"chat": {{Seq: 95, At: runEnd, Role: "assistant", Text: "ok"}}},
				cwd:      workDir,
			},
			pages: map[int]itemsPage{
				0: {
					// Partial read has the tool_result and assistant reply at seq 90, while the matching tool_use
					// (seq 50) is still missing in the gap.
					Items: []hubSessionItem{
						{Seq: 90, TS: runEnd, Kind: "tool_result", ToolUseID: "long-cmd"},
						{Seq: 90, TS: runEnd, Kind: "text", Role: "assistant", Text: "file: " + outFile},
					},
					FromSeq:   intPtr(80),
					ToSeq:     100,
					MoreAfter: false,
					Partial:   true,
					History:   "h1",
				},
			},
		}
		clock := func() time.Time { return now }
		c := NewCollector(src, "/home/alex-example", clock)
		c.firstWait = 5 * time.Second
		focus := Focus{ID: "chat"}

		// Partial read cannot confirm ownership yet because the tool_use is missing.
		if files, done, err := c.Show(context.Background(), focus, false); err != nil || !done || len(files) != 0 {
			t.Fatalf("partial read before gap heals: files=%+v done=%v err=%v, want empty", files, done, err)
		}

		// Gap heals: page 0 now includes the relative-output command (named "report.pdf", not full path),
		// and page 80 replays the same seq 90 tool_result + reply.
		src.mu.Lock()
		src.pages[0] = itemsPage{
			Items: []hubSessionItem{
				{Seq: 50, TS: runStart, Kind: "tool_use", ToolUseID: "long-cmd", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"python3 make_report.py report.pdf"}`)},
			},
			FromSeq:   intPtr(0),
			ToSeq:     80,
			MoreAfter: true,
			Partial:   false,
			History:   "h1",
		}
		src.pages[80] = itemsPage{
			Items: []hubSessionItem{
				{Seq: 90, TS: runEnd, Kind: "tool_result", ToolUseID: "long-cmd"},
				{Seq: 90, TS: runEnd, Kind: "text", Role: "assistant", Text: "file: " + outFile},
			},
			FromSeq:   intPtr(80),
			ToSeq:     100,
			MoreAfter: false,
			Partial:   false,
			History:   "h1",
		}
		src.mu.Unlock()

		now = now.Add(time.Minute)
		files, done, err := c.Show(context.Background(), focus, false)
		if err != nil || !done {
			t.Fatalf("healed read: files=%+v done=%v err=%v", files, done, err)
		}
		if len(files) != 1 || files[0].Title != "report.pdf" {
			t.Fatalf("healed read files = %+v, want [report.pdf]", files)
		}
		c.mu.Lock()
		cv := c.conversations[focus]
		citedCount, runsCount, runTo := len(cv.cited), len(cv.runs), cv.runs[0].to
		c.mu.Unlock()
		if !runTo.Equal(runEnd) {
			t.Fatalf("recovered run.to = %v, want %v", runTo, runEnd)
		}
		if citedCount != 1 || runsCount != 1 {
			t.Fatalf("healed read duplicated state: cited=%d runs=%d, want 1 and 1", citedCount, runsCount)
		}
	})
}
