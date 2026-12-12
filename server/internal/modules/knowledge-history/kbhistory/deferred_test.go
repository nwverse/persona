package kbhistory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// A deferred page keeps the cursor, leaves the conversation unfinished and removes it from the active queue until
// the read mode changes or a person requeues it.
func TestHistoryDeferredKeepsCursorAndWaits(t *testing.T) {
	start := recentStart(60, time.Hour)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, start, time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 2 {
			// A different cursor in the answer must not replace the preserved one: nothing past the gap is committed.
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap", Older: "must-not-stick"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()

	st := ht.state("a")
	if st.State != kb.HistoryDeferred || st.Finished() {
		t.Fatalf("state %+v", st)
	}
	if st.Cursor != "45" || st.Deferred != 1 || st.DeferredReason != "local_gap" || st.DeferredFill != "local" {
		t.Fatalf("deferred state %+v", st)
	}
	if st.Read != 15 || st.Written != 15 {
		t.Fatalf("the page before the gap was not counted: %+v", st)
	}
	if got := src.count("page"); got != 2 {
		t.Fatalf("pages %d, want 2: %v", got, src.calls)
	}
	status := ReadStatus(ht.data)[testSource]
	id := kb.ChatID(testSource, "a")
	chat, ok := status.Chats[id]
	if !ok || chat.Read != st.Read || chat.Written != st.Written || chat.Deferred != 1 || chat.State != kb.HistoryDeferred {
		t.Fatalf("status chat %q: %+v (all %+v)", id, chat, status.Chats)
	}
	if status.Read != st.Read || status.Written != st.Written || status.Deferred != 1 || status.DeferredChats != 1 || status.HistoryFill != "local" {
		t.Fatalf("status totals %+v", status)
	}

	// Another scheduler round only refreshes the source list; it must not read the deferred chat again.
	ht.run()
	if got := src.count("page"); got != 2 {
		t.Fatalf("deferred chat was retried: %d pages: %v", got, src.calls)
	}
	if got := ReadStatus(ht.data)[testSource].State; got != "deferred" {
		t.Fatalf("source state %q, want deferred", got)
	}
}

// A different reported read mode releases every deferred conversation at its preserved cursor.
func TestHistoryDeferredRequeuedOnFillChange(t *testing.T) {
	ht, src := deferredHistory(t)
	before := ht.state("a").Cursor

	src.mu.Lock()
	src.info.HistoryFill = "ephemeral"
	src.mu.Unlock()
	ht.run()

	st := ht.state("a")
	if st.State != kb.HistoryDone || st.Cursor != "" {
		t.Fatalf("state after the mode change %+v", st)
	}
	if st.Deferred != 1 || st.DeferredReason != "" || st.DeferredFill != "" {
		t.Fatalf("the deferral count must stay while the waiting marker clears: %+v", st)
	}
	src.mu.Lock()
	firstAfter := src.queries[2].Before
	src.mu.Unlock()
	if firstAfter != before {
		t.Fatalf("resume query before %q, want preserved cursor %q", firstAfter, before)
	}
	status := ReadStatus(ht.data)[testSource]
	if status.DeferredChats != 0 || status.Deferred != 1 || status.HistoryFill != "ephemeral" {
		t.Fatalf("status after requeue %+v", status)
	}
}

// kb_history_resume with requeue_deferred does the same without a mode change, through the tool argument.
func TestHistoryDeferredRequeueArgument(t *testing.T) {
	ht, _ := deferredHistory(t)
	before := ht.state("a").Cursor
	running := ht.d.running
	tools := NewTools(Host{
		Lang:     func(context.Context) i18n.Lang { return i18n.En },
		Engine:   func(context.Context) (*kb.Engine, error) { return ht.e, nil },
		Settings: func(context.Context) *assistantwire.KBSettings { return &assistantwire.KBSettings{History: ht.cfg} },
		Location: func(context.Context) *time.Location { return time.UTC },
		Deps:     func(string) Deps { return Deps{Data: ht.data} },
		Running:  running,
		Wake:     func() {},
	})
	out, err := tools.Call(context.Background(), "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, i18n.T(i18n.En, "assistant-kb_history.resume_requeued", i18n.Args{"count": 1})) {
		t.Fatalf("resume answer %q", out)
	}
	if st := ht.state("a"); st.State != kb.HistoryRunning || st.Cursor != before {
		t.Fatalf("requeued state %+v", st)
	}
	ht.run()
	if st := ht.state("a"); st.State != kb.HistoryDone {
		t.Fatalf("did not finish from the preserved cursor: %+v", st)
	}
}

// STOP still wins when a page also says deferred: source and disk stop gates are not weakened by deferral.
func TestHistoryStopWinsOverDeferred(t *testing.T) {
	src := &fakeHistory{
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 1 {
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap",
				Pace: &connectorwire.Pace{Stop: true, Reason: "disk guard"}}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if _, stopped := ReadStop(ht.data); !stopped {
		t.Fatal("the source's stop did not write STOP")
	}
	if st := ht.state("a"); st.State != kb.HistoryPaused {
		t.Fatalf("state %+v, want paused by the stop", st)
	}
}

// media: false skips attachment fetches for that source without changing the connector's media capability.
func TestHistoryMediaDisabledPerSource(t *testing.T) {
	msgs := historyConv("a", 20, recentStart(20, time.Hour), time.Hour)
	msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-5"}
	src := &fakeHistory{info: assistantwire.ArchiveSource{ID: testSource, History: true, Media: true},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}}, convs: map[string][]kb.SourceMessage{"a": msgs}}
	ht := newHistoryTest(t, src)
	off := false
	ht.cfg.Sources[0].Media = &off
	ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
	ht.plan(true, nil)
	ht.run()
	if got := src.count("media"); got != 0 {
		t.Fatalf("media calls %d: %v", got, src.calls)
	}
	if st := ht.state("a"); st.State != kb.HistoryDone {
		t.Fatalf("import did not finish: %+v", st)
	}
}

func TestHistoryLocalPaceProfile(t *testing.T) {
	p := historyPaceForSource(assistantwire.KBHistorySource{}, "local")
	if p.Profile != historyProfileLocal || p.Interval[1] > 2 || p.Batch[0] < 50 || p.LongRestEvery[1] != 0 || p.QuietPerDay[1] != 0 {
		t.Fatalf("local pace %+v", p)
	}
	if got := historyPaceForSource(assistantwire.KBHistorySource{Profile: "careful"}, "local").Profile; got != "careful" {
		t.Fatalf("explicit profile overrides the read mode: %q", got)
	}
	if got := historyPaceForSource(assistantwire.KBHistorySource{}, "ephemeral").Profile; got != "careful" {
		t.Fatalf("non-local mode chose %q", got)
	}
}

// deferredHistory is one chat whose second page defers in local mode.
func deferredHistory(t *testing.T) (*historyTest, *fakeHistory) {
	t.Helper()
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 2 {
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if st := ht.state("a"); st.State != kb.HistoryDeferred {
		t.Fatalf("setup state %+v", st)
	}
	return ht, src
}
