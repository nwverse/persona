package kbhistory

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Use one unfinished period even at a calendar boundary. The direct chat
// takes three pages and the group's only mention needs one positional read.
func interleavedHistory(t *testing.T) *historyTest {
	t.Helper()
	src := directChat(45)
	src.info.ID, src.info.History, src.info.HistoryAnchors = testSource, true, true
	src.chats = append(src.chats, connectorwire.HistoryChat{ID: "g", Kind: "group"})
	src.convs["g"] = historyConv("g", 11, recentStart(11, time.Minute), time.Minute)
	src.convs["g"][5].Mentioned = true
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days}}
	})
	ht.plan(true, nil)
	start, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource, Since: start,
		Years: []historyAnchorYear{{Year: end.Year(), Since: start, Until: end,
			Periods: []historyAnchorPeriod{{Since: start, Until: end}}}},
	})
	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		switch q.Cursor {
		case "":
			hit := connectorwire.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
			return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}, More: true, Next: "second"}, nil, true
		case "second":
			return connectorwire.HistoryAnchors{More: true, Next: "last"}, nil, true
		case "last":
			return connectorwire.HistoryAnchors{}, nil, true
		default:
			t.Fatalf("unexpected anchor cursor %q", q.Cursor)
			return connectorwire.HistoryAnchors{}, nil, true
		}
	}
	return ht
}

func TestWholeWritesBeforeAnchorsFinish(t *testing.T) {
	ht := interleavedHistory(t)
	src := ht.src
	// A newly discovered excluded chat can be merged without widening consent.
	src.chats = append(src.chats, connectorwire.HistoryChat{ID: "prior", Kind: Unlisted})
	src.convs["prior"] = src.convs["g"]
	ht.plan(true, map[string]string{"excluded": "off"})
	var calls []string
	var pacer *historyPacer
	var lock *historyLock
	previous := ht.clock.Now()
	record := func(call string) {
		t.Helper()
		if len(calls) == 0 {
			pacer, lock = ht.d.pacer, ht.d.lock
		}
		if lock == nil || pacer == nil || ht.d.pacer != pacer || ht.d.lock != lock || ht.clock.Now().Sub(previous) < 3*time.Second {
			t.Fatalf("lease or pacing changed on %s after %v", call, calls)
		}
		previous = ht.clock.Now()
		calls = append(calls, call)
	}
	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		record(q.Chat)
		if q.Chat != "a" {
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil || !cache.covers(ht.e.CutoffFor(3)) || q.Around != "5" || ht.state(q.Chat).Positions == nil {
				t.Fatalf("personal read without a completed search and window: %+v, %v", q, err)
			}
			p, ok, err := LoadPlan(ht.data, testSource)
			if err != nil || !ok || p.ApprovedAt == nil || chatOf(p, "excluded") == nil || chatOf(p, "excluded").Kind != Unlisted {
				t.Fatalf("missing plan update before personal read: %+v, %v", p, err)
			}
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	answer := src.anchorHook
	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		record("search")
		st := ht.d.status(testSource)
		if st.State != "running" || st.Written != ht.state("a").Written || ht.state("g").Positions != nil {
			t.Fatalf("progress during search: %+v", st)
		}
		if q.Cursor == "" {
			if ht.state("a").Cursor != "30" || st.Written != 15 || !slices.Equal(ht.kept("a"), span(30, 44)) {
				t.Fatal("first whole page and cursor were not committed before search")
			}
		}
		page, err, ok := answer(q)
		if q.Cursor == "last" {
			page.Anchors = append(page.Anchors,
				connectorwire.HistoryAnchor{Chat: "excluded", Position: "1", Mine: true},
				connectorwire.HistoryAnchor{Chat: "prior", Position: "5", Mention: true})
		}
		return page, err, ok
	}
	ht.run()
	if len(calls) != 8 || !slices.Equal(calls[:6], []string{"a", "search", "a", "search", "a", "search"}) ||
		!slices.Contains(calls[6:], "g") || !slices.Contains(calls[6:], "prior") || src.most.Load() != 1 {
		t.Fatalf("unexpected call order or concurrency: %v", calls)
	}
	if st := ht.d.status(testSource); st.State != "done" || st.Calls != len(calls) || st.Written != 47 ||
		len(st.Chats) != 3 || !slices.Equal(ht.kept("prior"), []int{5}) || !slices.Equal(ht.kept("a"), span(0, 44)) || !slices.Equal(ht.kept("g"), []int{5}) {
		t.Fatalf("incomplete import: %+v", st)
	}
}

func TestAnchorDiscoveryStillRequiresApproval(t *testing.T) {
	ht := interleavedHistory(t)
	answer := ht.src.anchorHook
	ht.src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		page, err, ok := answer(q)
		if q.Cursor == "last" {
			page.Anchors = append(page.Anchors, connectorwire.HistoryAnchor{Chat: "new", Position: "5", Mention: true})
		}
		return page, err, ok
	}
	ht.run()
	p, ok, err := LoadPlan(ht.data, testSource)
	if err != nil || !ok || p.ApprovedAt != nil || chatOf(p, "new") == nil || chatOf(p, "new").Kind != Unlisted ||
		ht.src.pages != 3 || ht.state("a").State != kb.HistoryDone {
		t.Fatalf("new chat must wait for approval: %+v, %v, %v", p, err, ht.src.calls)
	}
	ht.src.convs["new"] = ht.src.convs["g"]
	ht.approve(p)
	if err := SavePlan(ht.data, p); err != nil {
		t.Fatal(err)
	}
	ht.run()
	for _, id := range []string{"g", "new"} {
		if st := ht.state(id); st.State != kb.HistoryDone || st.Positions == nil || !slices.Equal(ht.kept(id), []int{5}) {
			t.Fatalf("missing approved window for %s: %+v", id, st)
		}
	}
	if ht.src.count("anchors") != 3 || ht.src.count("page a") != 3 || ht.d.status(testSource).State != "done" {
		t.Fatalf("unexpected work after approval: %v", ht.src.calls)
	}
}

func TestAnchorSearchContinuesWhileWholeWaits(t *testing.T) {
	for _, mode := range []string{"deferred", "retry"} {
		t.Run(mode, func(t *testing.T) {
			ht := interleavedHistory(t)
			ht.d.setStatus(testSource, func(st *SourceStatus) { st.RequeueDeferred = true })
			ht.src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if n == 1 {
					if mode == "retry" {
						return retryPage(7), nil, true
					}
					return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
				}
				if q.Chat == "a" && (mode != "retry" || ht.clock.Now().Before(ht.state("a").RetryAt)) {
					t.Fatalf("premature retry: %+v", q)
				}
				return connectorwire.HistoryPage{}, nil, false
			}
			answer := ht.src.anchorHook
			ht.src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
				st := ht.d.status(testSource)
				if st.State != "running" || st.RequeueDeferred || st.Deferred != 1 || ht.src.pages != 1 ||
					mode == "deferred" && st.DeferredChats != 1 ||
					mode == "retry" && (st.RetryChats != 1 || !ht.clock.Now().Before(ht.state("a").RetryAt)) {
					t.Fatalf("search blocked behind %s: %+v", mode, st)
				}
				return answer(q)
			}
			ht.run()
			st := ht.d.status(testSource)
			if ht.src.count("anchors") != 3 || ht.state("g").State != kb.HistoryDone || st.Deferred != 1 || st.RetryChats != 0 {
				t.Fatalf("search or retry incomplete: %+v, %v", st, ht.src.calls)
			}
			if mode == "deferred" {
				if st.State != "deferred" || st.DeferredChats != 1 || ht.state("a").Finished() {
					t.Fatalf("lost deferral: %+v", st)
				}
				ht.d.setStatus(testSource, func(st *SourceStatus) { st.RequeueDeferred = true })
				ht.src.hook = nil
				ht.run()
				st = ht.d.status(testSource)
			}
			if st.State != "done" || st.DeferredChats != 0 || st.Deferred != 1 || st.RequeueDeferred || st.Written != 46 {
				t.Fatalf("unexpected final progress: %+v", st)
			}
		})
	}
}

func TestWholeAndAnchorCheckpointsResumeTogether(t *testing.T) {
	for _, interrupt := range []string{"stop", "cancel"} {
		t.Run(interrupt, func(t *testing.T) {
			ht := interleavedHistory(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var cursors []string
			answer := ht.src.anchorHook
			ht.src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
				cursors = append(cursors, q.Cursor)
				if len(cursors) == 1 {
					if interrupt == "cancel" {
						cancel()
					} else if err := WriteStop(ht.data, Stop{At: ht.clock.Now(), By: "tool", historyReason: NewReason("stop_file")}); err != nil {
						t.Fatal(err)
					}
				}
				return answer(q)
			}
			err := ht.d.runOnce(ctx)
			if interrupt == "cancel" {
				endedWithoutStop(t, ht, err)
			} else {
				if err != nil || ht.d.status(testSource).State != "stopped" {
					t.Fatalf("STOP missed: %v, %v", err, ht.src.calls)
				}
				ht.run()
				if err := RemoveStop(ht.data); err != nil {
					t.Fatal(err)
				}
			}
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil || cache.Done || len(cache.Anchors) != 1 || cache.Years[0].Periods[0].Cursor != "second" ||
				ht.src.pages != 1 || ht.state("a").Cursor != "30" || !slices.Equal(ht.kept("a"), span(30, 44)) {
				t.Fatalf("missing checkpoints: %+v, %v, %v", cache, err, ht.src.calls)
			}
			if files, err := os.ReadDir(historyBackupDir(ht.data)); err != nil || len(files) != 1 {
				t.Fatalf("expected one backup before resume: %d, %v", len(files), err)
			}
			ht.d.pacer = nil
			resumesAt(t, ht, "30", 45)
			ht.run()
			if !slices.Equal(cursors, []string{"", "second", "last"}) || ht.src.pages != 4 || ht.d.status(testSource).State != "done" ||
				!slices.Equal(ht.kept("g"), []int{5}) {
				t.Fatalf("replayed or skipped progress: %v, %v", cursors, ht.src.calls)
			}
			// Each new writer run still requires its own backup. Switching work
			// within a run and polling a finished source must not add backups.
			if files, err := os.ReadDir(historyBackupDir(ht.data)); err != nil || len(files) != 2 {
				t.Fatalf("expected one backup per writer run: %d, %v", len(files), err)
			}
		})
	}
}

func TestPersonalHistoryWithAndWithoutSearch(t *testing.T) {
	for _, mode := range []string{"positional", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			ht := interleavedHistory(t)
			ht.item("a", "off")
			ht.src.info.HistoryAnchors = mode == "positional"
			ht.run()
			if ht.d.status(testSource).State != "done" || ht.src.pages != 1 || !slices.Equal(ht.kept("g"), []int{5}) {
				t.Fatalf("personal import: %v", ht.src.calls)
			}
			q := ht.src.queries[0]
			if mode == "positional" {
				if ht.src.count("anchors") != 3 || q.Around != "5" || ht.src.calls[len(ht.src.calls)-1] != "page g" {
					t.Fatalf("unexpected positional read: %v, %+v", ht.src.calls, q)
				}
			} else if ht.src.count("anchors") != 0 || q.Around != "" || ht.state("g").Filter == nil {
				t.Fatalf("legacy read changed: %v, %+v", ht.src.calls, q)
			}
		})
	}
}

// The saved context of a whole read must not select backward paging if the
// chat becomes personal between two search pages.
func TestWholeNarrowedDuringAnchorSearch(t *testing.T) {
	ht := interleavedHistory(t)
	answer := ht.src.anchorHook
	ht.src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		page, err, ok := answer(q)
		if q.Cursor == "" {
			ht.item("a", "anchor")
		}
		if q.Cursor == "last" {
			page.Anchors = append(page.Anchors, connectorwire.HistoryAnchor{Chat: "a", Position: "5", Mention: true})
		}
		return page, err, ok
	}
	ht.src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n > 1 && (ht.src.count("anchors") != 3 || q.Around != "5") {
			t.Fatalf("personal read escaped the search window: %+v", q)
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht.run()
	if st := ht.state("a"); st.State != kb.HistoryDone || st.Positions == nil || st.Written != 16 ||
		!slices.Equal(ht.kept("a"), append([]int{5}, span(30, 44)...)) {
		t.Fatalf("narrowed chat: %+v, %v", st, ht.src.calls)
	}
}
