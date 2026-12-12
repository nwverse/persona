package kbhistory

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// While account-wide anchor search is still in progress (!anchors.Done) under fill="local" and profile="careful",
// an approved personal chat with pre-cached numeric anchors runs immediately on localPacer (never degrading to a
// whole read), leaves history_anchors strictly on remotePacer, stays HistoryRunning (never HistoryDone) after
// finishing its currently known window, and does not busy-spin while waiting for the search to complete.
func TestIncrementalPersonalDualTrackLocalPacerAndCarefulAnchors(t *testing.T) {
	const total = 300
	msgs := historyConv("g", total, recentStart(total, time.Minute), time.Minute, 240)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "g", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}

	var pageTimes []time.Time
	var pageLimits []int
	var pageQueries []connectorwire.HistoryQuery
	var anchorTimes []time.Time
	var anchorLimits []int

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.cfg.Sources[0].PageLimit = 0 // track defaults: 100 local, 50 remote
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(5), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	// Pre-populate an unfinished anchor cache carrying one known numeric anchor at position 240.
	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    1,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "resume-1", Hits: 1}},
		}},
		Anchors: []connectorwire.HistoryAnchor{
			{Chat: "g", Position: "240", Mine: true, At: msgs[240].At},
		},
	})

	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if q.Chat == "g" {
			pageTimes = append(pageTimes, src.clock.Now())
			pageLimits = append(pageLimits, q.Limit)
			pageQueries = append(pageQueries, q)
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		anchorTimes = append(anchorTimes, src.clock.Now())
		anchorLimits = append(anchorLimits, q.Limit)
		// By the time the first careful remote anchor call runs (>= 2 s), chat g must already have read its
		// pre-cached window on localPacer, yet stay HistoryRunning (never HistoryDone) with WindowsDone=false.
		st := ht.state("g")
		if st.State != kb.HistoryRunning || st.Positions == nil || st.Positions.WindowsDone || len(st.Positions.Fallback) != 0 {
			t.Fatalf("chat g state during unfinished anchor search: %+v pos=%+v", st, st.Positions)
		}
		if q.Cursor == "resume-1" {
			return connectorwire.HistoryAnchors{More: true, Next: "resume-2"}, nil, true
		}
		return connectorwire.HistoryAnchors{}, nil, true
	}

	runStart := ht.clock.Now()
	ht.run()

	if len(pageTimes) != 1 {
		t.Fatalf("expected exactly 1 local positional page for chat g (no busy-spin, no reread), got %d: %+v", len(pageTimes), pageQueries)
	}
	if pageQueries[0].Around != "240" || pageQueries[0].Before != "" || pageQueries[0].After != "" {
		t.Fatalf("expected strictly positional Around=240 query, got %+v", pageQueries[0])
	}
	if pageLimits[0] != historyLocalPageLimit {
		t.Fatalf("local page limit = %d, want %d", pageLimits[0], historyLocalPageLimit)
	}
	if elapsed := pageTimes[0].Sub(runStart); elapsed > 2*time.Second {
		t.Fatalf("pre-cached personal chat took %v, expected < 2s on localPacer", elapsed)
	}
	if len(anchorTimes) != 2 {
		t.Fatalf("expected 2 anchor calls, got %d", len(anchorTimes))
	}
	if firstAnchor := anchorTimes[0].Sub(runStart); firstAnchor < 2*time.Second {
		t.Fatalf("first anchor call ran after %v, want careful >= 2s", firstAnchor)
	}
	if gap := anchorTimes[1].Sub(anchorTimes[0]); gap < 2*time.Second {
		t.Fatalf("anchor gap = %v, want careful >= 2s", gap)
	}
	for i, lim := range anchorLimits {
		if lim != historyPageLimit {
			t.Fatalf("anchor call %d limit = %d, want remote default %d", i, lim, historyPageLimit)
		}
	}
	if src.most.Load() != 1 {
		t.Fatalf("max in-flight calls = %d, want 1", src.most.Load())
	}
	// Never degraded to whole: only [235, 245] kept.
	if got := ht.kept("g"); !slices.Equal(got, span(235, 245)) {
		t.Fatalf("kept = %v, want only anchor window %v", got, span(235, 245))
	}
	if st := ht.state("g"); st.State != kb.HistoryDone || st.Positions == nil || !st.Positions.WindowsDone {
		t.Fatalf("final state of chat g = %+v pos=%+v, want done with WindowsDone", st, st.Positions)
	}
	if st := ReadStatus(ht.data)[testSource]; st.State != "done" || st.Pace == nil || st.LocalPace == nil {
		t.Fatalf("final source status = %+v", st)
	}
}

// Discovering an older anchor for a personal chat whose newer window was already read merges the new anchor
// idempotently without re-reading the already covered window — both live within the same run and across a restart.
func TestIncrementalPersonalLiveFeedAndRestartNoReread(t *testing.T) {
	for _, mode := range []string{"same_run_live_feed", "restart_recovery_no_reread"} {
		t.Run(mode, func(t *testing.T) {
			const total = 320
			msgs := historyConv("g", total, recentStart(total, time.Minute), time.Minute, 50, 250)
			src := &fakeHistory{
				info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
				chats: []connectorwire.HistoryChat{{ID: "g", Kind: "group"}},
				convs: map[string][]kb.SourceMessage{"g": msgs},
			}

			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			ht.cfg.Sources[0].PageLimit = 0
			noQuiet := assistantwire.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.selection(func(s *kb.Selection) {
				days := 3
				s.History = map[string]kb.HistorySelection{
					testSource: {
						BackDays: &days,
						Messages: historyMessages(t, intPtr(5), intPtr(0), false),
					},
				}
			})
			ht.plan(true, nil)

			cut, end := ht.e.CutoffFor(3), ht.clock.Now()
			writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
				Source: testSource,
				Since:  cut,
				Done:   false,
				Years: []historyAnchorYear{{
					Year:    end.Year(),
					Since:   cut,
					Until:   end,
					Hits:    1,
					Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 1}},
				}},
				Anchors: []connectorwire.HistoryAnchor{
					{Chat: "g", Position: "250", Mine: true, At: msgs[250].At},
				},
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var arounds []string
			src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Chat == "g" {
					arounds = append(arounds, q.Around)
				}
				return connectorwire.HistoryPage{}, nil, false
			}
			src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
				switch q.Cursor {
				case "p1":
					if st := ht.state("g"); st.State != kb.HistoryRunning || st.Positions == nil || st.Positions.WindowsDone {
						t.Fatalf("before p1: chat g state=%+v pos=%+v", st, st.Positions)
					}
					older := connectorwire.HistoryAnchor{Chat: "g", Position: "50", Mine: true, At: msgs[50].At}
					if mode == "restart_recovery_no_reread" {
						// Cancel right after this anchor page is persisted so the next run resumes with both
						// anchors in cache and [245, 255] already covered in chat g's checkpoint.
						cancel()
					}
					return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{older}, More: true, Next: "p2"}, nil, true
				case "p2":
					// In same_run_live_feed, localPacer must already have consumed the live-fed anchor 50
					// before remote careful p2 arrives, while still keeping chat g in HistoryRunning.
					if mode == "same_run_live_feed" {
						st := ht.state("g")
						if st.State != kb.HistoryRunning || st.Positions == nil || st.Positions.WindowsDone {
							t.Fatalf("at p2: chat g state=%+v pos=%+v", st, st.Positions)
						}
						if !slices.Equal(arounds, []string{"250", "50"}) {
							t.Fatalf("expected live feed to read 250 then 50 before p2, got %v", arounds)
						}
					}
					return connectorwire.HistoryAnchors{}, nil, true
				default:
					t.Fatalf("unexpected anchor cursor %q", q.Cursor)
					return connectorwire.HistoryAnchors{}, nil, true
				}
			}

			if mode == "restart_recovery_no_reread" {
				if err := ht.d.runOnce(ctx); !errors.Is(err, context.Canceled) {
					t.Fatalf("first run: got %v, want context.Canceled", err)
				}
				st := ht.state("g")
				if (st.State != kb.HistoryRunning && st.State != kb.HistoryPaused) || st.Finished() ||
					st.Positions == nil || st.Positions.WindowsDone ||
					!historyCovered(st.Positions.Have, 250) || historyCovered(st.Positions.Have, 50) {
					t.Fatalf("checkpoint before restart: state=%+v pos=%+v", st, st.Positions)
				}
				cache, err := loadHistoryAnchors(ht.data, testSource)
				if err != nil || cache.Done || len(cache.Anchors) != 2 {
					t.Fatalf("anchor cache before restart: %+v err=%v", cache, err)
				}
				// Fresh process restart.
				ht.d.instance = "test-2"
				ht.d.remotePacer, ht.d.localPacer = nil, nil
				ht.run()
			} else {
				ht.run()
			}

			// Anchor 250 must never be re-read after anchor 50 is merged.
			if !slices.Equal(arounds, []string{"250", "50"}) {
				t.Fatalf("around queries = %v, want [250 50] with zero rereads", arounds)
			}
			wantKept := append(span(45, 55), span(245, 255)...)
			if got := ht.kept("g"); !slices.Equal(got, wantKept) {
				t.Fatalf("kept = %v, want %v", got, wantKept)
			}
			if st := ht.state("g"); st.State != kb.HistoryDone || st.Positions == nil || !st.Positions.WindowsDone {
				t.Fatalf("final state = %+v pos=%+v", st, st.Positions)
			}
		})
	}
}

// A personal chat with zero anchors so far must not be queried or prematurely marked HistoryDone while
// !anchors.Done; once anchors.Done becomes true it converges cleanly to HistoryDone with zero page calls.
func TestIncrementalPersonalAnchorlessChatStaysRunningUntilSearchDone(t *testing.T) {
	msgs1 := historyConv("g1", 80, recentStart(80, time.Minute), time.Minute, 40)
	msgs2 := historyConv("g2", 80, recentStart(80, time.Minute), time.Minute)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "g1", Kind: "group"}, {ID: "g2", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{"g1": msgs1, "g2": msgs2},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(3), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    1,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 1}},
		}},
		Anchors: []connectorwire.HistoryAnchor{
			{Chat: "g1", Position: "40", Mine: true, At: msgs1[40].At},
		},
	})

	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		if st2 := ht.state("g2"); st2.State == kb.HistoryDone {
			t.Fatalf("anchorless chat g2 was marked done before search completed: %+v", st2)
		}
		if st1 := ht.state("g1"); st1.State != kb.HistoryRunning {
			t.Fatalf("chat g1 state during search = %+v, want running", st1)
		}
		if q.Cursor == "p1" {
			return connectorwire.HistoryAnchors{More: true, Next: "p2"}, nil, true
		}
		return connectorwire.HistoryAnchors{}, nil, true
	}

	ht.run()

	if src.count("page g1") != 1 || src.count("page g2") != 0 {
		t.Fatalf("unexpected page counts: calls=%v", src.calls)
	}
	if st1 := ht.state("g1"); st1.State != kb.HistoryDone || !slices.Equal(ht.kept("g1"), span(37, 43)) {
		t.Fatalf("chat g1 final state=%+v kept=%v", st1, ht.kept("g1"))
	}
	if st2 := ht.state("g2"); st2.State != kb.HistoryDone || len(ht.kept("g2")) != 0 {
		t.Fatalf("chat g2 final state=%+v kept=%v", st2, ht.kept("g2"))
	}
}

// Non-numeric anchor positions cannot use positional window reads; they must stay out of incremental scheduling
// while !anchors.Done and fall back cleanly to AnchorFilter once anchors.Done becomes true.
func TestIncrementalPersonalNonNumericPositionsWaitForSearchDone(t *testing.T) {
	numMsgs := historyConv("gnum", 60, recentStart(60, time.Minute), time.Minute, 30)
	opMsgs := historyConv("gop", 12, recentStart(12, time.Minute), time.Minute, 5)
	for i := range opMsgs {
		opMsgs[i].Position = "opaque-" + opMsgs[i].Position
	}
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "gnum", Kind: "group"}, {ID: "gop", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{"gnum": numMsgs, "gop": opMsgs},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(2), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    2,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 2}},
		}},
		Anchors: []connectorwire.HistoryAnchor{
			{Chat: "gnum", Position: "30", Mine: true, At: numMsgs[30].At},
			{Chat: "gop", Position: "opaque-5", Mine: true, At: opMsgs[5].At},
		},
	})

	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if q.Chat == "gop" {
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil || !cache.Done {
				t.Fatalf("non-numeric chat gop read before anchors.Done: q=%+v err=%v", q, err)
			}
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	src.anchorHook = func(_ connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		if stNum := ht.state("gnum"); stNum.State != kb.HistoryRunning || stNum.Positions == nil {
			t.Fatalf("numeric chat gnum did not run incrementally: %+v", stNum)
		}
		if stOp := ht.state("gop"); stOp.State == kb.HistoryDone || stOp.Filter != nil || stOp.Positions != nil {
			t.Fatalf("non-numeric chat gop touched before anchors.Done: %+v", stOp)
		}
		return connectorwire.HistoryAnchors{}, nil, true
	}

	ht.run()

	if stNum := ht.state("gnum"); stNum.State != kb.HistoryDone || !slices.Equal(ht.kept("gnum"), span(28, 32)) {
		t.Fatalf("gnum final state=%+v kept=%v", stNum, ht.kept("gnum"))
	}
	if stOp := ht.state("gop"); stOp.State != kb.HistoryDone || stOp.Filter == nil || stOp.Positions != nil || !slices.Equal(ht.kept("gop"), span(3, 7)) {
		t.Fatalf("gop final state=%+v kept=%v", stOp, ht.kept("gop"))
	}
}

// A personal chat deferred with local_gap during incremental scheduling stays deferred even if later anchor
// pages discover more anchors for it in the same run; switching fill mode releases it and merges all anchors.
func TestIncrementalPersonalDeferredLocalGapDoesNotLoopOrPrematurelyFinish(t *testing.T) {
	const total = 320
	msgs := historyConv("g", total, recentStart(total, time.Minute), time.Minute, 50, 250)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "g", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(5), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    1,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 1}},
		}},
		Anchors: []connectorwire.HistoryAnchor{
			{Chat: "g", Position: "250", Mine: true, At: msgs[250].At},
		},
	})

	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if q.Chat == "g" && src.info.HistoryFill == "local" {
			return connectorwire.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		if q.Cursor == "p1" {
			older := connectorwire.HistoryAnchor{Chat: "g", Position: "50", Mine: true, At: msgs[50].At}
			return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{older}, More: true, Next: "p2"}, nil, true
		}
		return connectorwire.HistoryAnchors{}, nil, true
	}

	ht.run()

	if src.count("page g") != 1 {
		t.Fatalf("deferred chat g was retried during search: calls=%v", src.calls)
	}
	if st := ht.state("g"); st.State != kb.HistoryDeferred || st.DeferredReason != "local_gap" || st.DeferredFill != "local" {
		t.Fatalf("chat g state after local_gap = %+v", st)
	}
	if st := ReadStatus(ht.data)[testSource]; st.State != "deferred" {
		t.Fatalf("source status = %+v, want deferred", st)
	}

	// Switching fill to ephemeral releases chat g and merges both pre-cached (250) and newly found (50) anchors.
	src.info.HistoryFill = "ephemeral"
	ht.run()

	wantKept := append(span(45, 55), span(245, 255)...)
	if got := ht.kept("g"); !slices.Equal(got, wantKept) {
		t.Fatalf("kept after release = %v, want %v", got, wantKept)
	}
	if st := ht.state("g"); st.State != kb.HistoryDone {
		t.Fatalf("chat g state after release = %+v, want done", st)
	}
}

// A bot mention anchor dropped during incremental scheduling must not be re-inserted by subsequent syncPositions
// calls within the same run, must stay HistoryRunning until anchors.Done, and must converge cleanly to HistoryDone.
func TestIncrementalPersonalDroppedBotMentionDoesNotResurrect(t *testing.T) {
	msgs := historyConv("g", 160, recentStart(160, time.Minute), time.Minute)
	msgs[100].Mentioned = true
	msgs[100].SenderType = "bot"
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "g", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		mr := historyMessages(t, intPtr(5), intPtr(5), false)
		r := mr.Rules[kb.RuleMentions]
		r.IgnoreBotSenders = boolPtr(true)
		mr.Rules[kb.RuleMentions] = r
		s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days, Messages: mr}}
	})
	ht.plan(true, nil)

	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    1,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 1}},
		}},
		Anchors: []connectorwire.HistoryAnchor{
			{Chat: "g", Position: "100", Mention: true, At: msgs[100].At},
		},
	})

	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		if st := ht.state("g"); st.State != kb.HistoryRunning || st.Positions == nil || len(st.Positions.Anchors) != 0 {
			t.Fatalf("after dropping bot mention during search: state=%+v pos=%+v", st, st.Positions)
		}
		if q.Cursor == "p1" {
			return connectorwire.HistoryAnchors{More: true, Next: "p2"}, nil, true
		}
		return connectorwire.HistoryAnchors{}, nil, true
	}

	ht.run()

	if src.count("page g") != 1 {
		t.Fatalf("dropped bot mention was re-queried: calls=%v", src.calls)
	}
	if st := ht.state("g"); st.State != kb.HistoryDone || len(ht.kept("g")) != 0 {
		t.Fatalf("final state=%+v kept=%v", st, ht.kept("g"))
	}
}
