package kbhistory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Under fill="local" with profile="careful", archive.history pages run on the accelerated localPacer (0.1-0.3 s,
// default page limit 100) while history.anchors strictly stays on remotePacer (careful: >= 2 s, default page limit
// 50) with single in-flight concurrency preserved.
func TestHistoryDualPacerLocalHistoryWithCarefulAnchors(t *testing.T) {
	const total = 420
	start := recentStart(total, time.Minute)
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
		convs: map[string][]kb.SourceMessage{
			"a": historyConv("a", total, start, time.Minute),
			"g": historyConv("g", 11, recentStart(11, time.Minute), time.Minute),
		},
	}
	src.convs["g"][5].Mentioned = true

	var pageTimes []time.Time
	var pageLimits []int
	var anchorTimes []time.Time
	var anchorLimits []int

	src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if q.Chat == "a" {
			pageTimes = append(pageTimes, src.clock.Now())
			pageLimits = append(pageLimits, q.Limit)
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		anchorTimes = append(anchorTimes, src.clock.Now())
		anchorLimits = append(anchorLimits, q.Limit)
		switch q.Cursor {
		case "":
			hit := connectorwire.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
			return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}, More: true, Next: "p2"}, nil, true
		case "p2":
			return connectorwire.HistoryAnchors{More: true, Next: "p3"}, nil, true
		case "p3":
			return connectorwire.HistoryAnchors{}, nil, true
		default:
			t.Fatalf("unexpected anchor cursor %q", q.Cursor)
			return connectorwire.HistoryAnchors{}, nil, true
		}
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.cfg.Sources[0].PageLimit = 0 // use track defaults: 100 local, 50 remote
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *kb.Selection) {
		days := 3
		s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days}}
	})
	ht.plan(true, nil)
	cut, end := ht.e.CutoffFor(3), ht.clock.Now()
	writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
		Source: testSource, Since: cut,
		Years: []historyAnchorYear{{Year: end.Year(), Since: cut, Until: end,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end}}}},
	})

	runStart := ht.clock.Now()
	ht.run()

	if len(pageTimes) < 4 {
		t.Fatalf("expected at least 4 local pages for chat a, got %d", len(pageTimes))
	}
	if len(anchorTimes) != 3 {
		t.Fatalf("expected 3 anchor calls, got %d", len(anchorTimes))
	}
	if src.most.Load() != 1 {
		t.Fatalf("max in-flight calls = %d, want 1", src.most.Load())
	}
	for i, lim := range pageLimits {
		if lim != historyLocalPageLimit {
			t.Fatalf("local page %d limit = %d, want %d", i, lim, historyLocalPageLimit)
		}
	}
	for i, lim := range anchorLimits {
		if lim != historyPageLimit {
			t.Fatalf("anchor call %d limit = %d, want %d", i, lim, historyPageLimit)
		}
	}
	// All local pages of chat a must finish at local speed (0.1-0.3 s each), before the first careful anchor call
	// (2-6 s) even becomes due.
	if elapsed := pageTimes[len(pageTimes)-1].Sub(runStart); elapsed > 2*time.Second {
		t.Fatalf("local history pages took %v, expected < 2s on localPacer", elapsed)
	}
	for i := 1; i < len(pageTimes); i++ {
		if gap := pageTimes[i].Sub(pageTimes[i-1]); gap < 100*time.Millisecond || gap > 350*time.Millisecond {
			t.Fatalf("local page gap %d = %v, want within [100ms, 350ms]", i, gap)
		}
	}
	// Every anchor call must strictly honor careful pacing (>= 2 s from start and between calls).
	if firstAnchor := anchorTimes[0].Sub(runStart); firstAnchor < 2*time.Second {
		t.Fatalf("first anchor call ran after %v, want careful >= 2s", firstAnchor)
	}
	for i := 1; i < len(anchorTimes); i++ {
		if gap := anchorTimes[i].Sub(anchorTimes[i-1]); gap < 2*time.Second {
			t.Fatalf("anchor gap %d = %v, want careful >= 2s", i, gap)
		}
	}
	st := ReadStatus(ht.data)[testSource]
	if st.State != "done" || st.Pace == nil || st.LocalPace == nil {
		t.Fatalf("expected done with both Pace and LocalPace persisted: %+v", st)
	}
}

// A carried-over remote quiet period or long rest in an older status.json (without local_pace) must not block local
// archive.history reads, while history.anchors still waits out the full remote deadline.
func TestHistoryRemoteQuietAndRestDoNotBlockLocalHistory(t *testing.T) {
	for _, waiting := range []string{"quiet", "resting"} {
		t.Run(waiting, func(t *testing.T) {
			src := &fakeHistory{
				info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
				chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
				convs: map[string][]kb.SourceMessage{
					"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour),
					"g": historyConv("g", 11, recentStart(11, time.Minute), time.Minute),
				},
			}
			src.convs["g"][5].Mentioned = true

			var localFinish time.Time
			var firstAnchor time.Time
			src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Chat == "a" {
					localFinish = src.clock.Now()
				}
				return connectorwire.HistoryPage{}, nil, false
			}
			src.anchorHook = func(_ connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
				if firstAnchor.IsZero() {
					firstAnchor = src.clock.Now()
				}
				hit := connectorwire.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
				return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}}, nil, true
			}

			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			noQuiet := assistantwire.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.selection(func(s *kb.Selection) {
				days := 3
				s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days}}
			})
			ht.plan(true, nil)
			cut, end := ht.e.CutoffFor(3), ht.clock.Now()
			writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
				Source: testSource, Since: cut,
				Years: []historyAnchorYear{{Year: end.Year(), Since: cut, Until: end,
					Periods: []historyAnchorPeriod{{Since: cut, Until: end}}}},
			})

			// Write a legacy status.json without local_pace carrying a 2-hour remote quiet/resting window.
			runStart := ht.clock.Now()
			remoteUntil := runStart.Add(2 * time.Hour)
			legacy := map[string]any{
				testSource: map[string]any{
					"state": waiting,
					"until": remoteUntil,
					"pace": map[string]any{
						"not_before": remoteUntil,
						"waiting":    waiting,
						"mult":       1,
						"batch_left": 50,
					},
				},
			}
			raw, err := json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(historyStatusPath(ht.data), raw, 0o600); err != nil {
				t.Fatal(err)
			}

			ht.run()

			if localFinish.IsZero() || localFinish.Sub(runStart) > 5*time.Second {
				t.Fatalf("local history was blocked by remote %s: finished after %v", waiting, localFinish.Sub(runStart))
			}
			if firstAnchor.IsZero() || firstAnchor.Before(remoteUntil) {
				t.Fatalf("remote anchors ran at %v before carried-over %s ended at %v", firstAnchor, waiting, remoteUntil)
			}
			if st := ht.state("a"); st.State != kb.HistoryDone {
				t.Fatalf("chat a state %+v", st)
			}
			if st := ht.state("g"); st.State != kb.HistoryDone {
				t.Fatalf("chat g state %+v", st)
			}
		})
	}
}

// A source-level pause (e.g. retry_after) applies to both tracks and survives a restart even when fill is "local".
func TestHistorySourcePauseBlocksLocalAcrossRestart(t *testing.T) {
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
	}
	var pausedAt, nextAt time.Time
	src.hook = func(k int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		switch k {
		case 2:
			pausedAt = src.clock.Now()
			return connectorwire.HistoryPage{Pace: &connectorwire.Pace{RetryAfterMS: 3600_000}}, nil, true
		case 3:
			nextAt = src.clock.Now()
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.plan(true, nil)
	ctx, cancel := context.WithCancel(context.Background())
	ht.d.sleep = func(ctx context.Context, d time.Duration) error {
		if !pausedAt.IsZero() && ht.clock.Now().Sub(pausedAt) > time.Minute {
			cancel()
		}
		return ht.clock.Sleep(ctx, d)
	}
	if err := ht.d.runOnce(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run: %v", err)
	}
	if src.count("page") != 2 {
		t.Fatalf("pages before restart = %d, want 2", src.count("page"))
	}

	// Restart in a new process: must wait out the full remaining retry_after pause before making another local call.
	ht.d.sleep, ht.d.instance = ht.clock.Sleep, "test-2"
	ht.d.remotePacer, ht.d.localPacer = nil, nil
	ht.run()
	if nextAt.Sub(pausedAt) < time.Hour {
		t.Fatalf("local call resumed after %v, want >= 1h retry_after", nextAt.Sub(pausedAt))
	}
	if got := len(ht.kept("a")); got != 60 {
		t.Fatalf("kept %d messages, want 60", got)
	}
}

// A legacy status.json carrying a source-level "paused" deadline (with no local_pace field) still blocks local reads.
func TestHistoryLegacySourcePauseBlocksLocalStart(t *testing.T) {
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": historyConv("a", 20, recentStart(20, time.Hour), time.Hour)},
	}
	var firstPage time.Time
	src.hook = func(_ int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if firstPage.IsZero() {
			firstPage = src.clock.Now()
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.plan(true, nil)
	runStart := ht.clock.Now()
	pauseUntil := runStart.Add(45 * time.Minute)
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
		st.State = "paused"
		st.Until = pauseUntil
		st.Pace = &historyPaceState{NotBefore: pauseUntil, Waiting: "paused", Mult: 1, BatchLeft: 50}
		st.LocalPace = nil
	})
	ht.run()
	if firstPage.Before(pauseUntil) {
		t.Fatalf("first local page ran at %v before legacy source pause ended at %v", firstPage, pauseUntil)
	}
}

// Non-local modes (ephemeral or empty) strictly use remotePacer and never populate local_pace.
func TestHistoryNonLocalFillAlwaysUsesRemotePacer(t *testing.T) {
	for _, fill := range []string{"", "ephemeral"} {
		t.Run("fill="+fill, func(t *testing.T) {
			src := &fakeHistory{
				info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: fill},
				chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
				convs: map[string][]kb.SourceMessage{"a": historyConv("a", 120, recentStart(120, time.Hour), time.Hour)},
			}
			var pageTimes []time.Time
			var limits []int
			src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				pageTimes = append(pageTimes, src.clock.Now())
				limits = append(limits, q.Limit)
				return connectorwire.HistoryPage{}, nil, false
			}
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = ""
			ht.cfg.Sources[0].PageLimit = 0
			noQuiet := assistantwire.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.plan(true, nil)
			start := ht.clock.Now()
			ht.run()

			if len(pageTimes) < 2 {
				t.Fatalf("expected >= 2 pages, got %d", len(pageTimes))
			}
			if pageTimes[0].Sub(start) < 2*time.Second {
				t.Fatalf("first page waited %v, want careful >= 2s", pageTimes[0].Sub(start))
			}
			for i := 1; i < len(pageTimes); i++ {
				if gap := pageTimes[i].Sub(pageTimes[i-1]); gap < 2*time.Second {
					t.Fatalf("page gap %d = %v, want careful >= 2s", i, gap)
				}
			}
			for i, lim := range limits {
				if lim != historyPageLimit {
					t.Fatalf("page %d limit = %d, want remote default %d", i, lim, historyPageLimit)
				}
			}
			if st := ReadStatus(ht.data)[testSource]; st.LocalPace != nil {
				t.Fatalf("non-local run unexpectedly wrote LocalPace: %+v", st.LocalPace)
			}
		})
	}
}

// archive_media always uses remotePacer's image interval even while archive.history runs on localPacer.
func TestHistoryMediaAlwaysUsesRemotePacerUnderLocalFill(t *testing.T) {
	msgs := historyConv("a", 20, recentStart(20, time.Hour), time.Hour)
	msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-5"}
	msgs[6].Type, msgs[6].Media = "IMAGE", []string{"img-6"}
	var pageAt time.Time
	var mediaTimes []time.Time
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, Media: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": msgs},
	}
	src.hook = func(_ int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if pageAt.IsZero() {
			pageAt = src.clock.Now()
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	src.media = func(_ string) (connectorwire.Media, error) {
		mediaTimes = append(mediaTimes, src.clock.Now())
		return connectorwire.Media{Mime: "image/png", Data: []byte("png")}, nil
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
	ht.plan(true, nil)
	start := ht.clock.Now()
	ht.run()

	if pageAt.Sub(start) > time.Second {
		t.Fatalf("local history page waited %v, want < 1s", pageAt.Sub(start))
	}
	if len(mediaTimes) != 2 {
		t.Fatalf("expected 2 media calls, got %d", len(mediaTimes))
	}
	// careful image_interval is 6-15 s.
	if gap := mediaTimes[0].Sub(pageAt); gap < 6*time.Second {
		t.Fatalf("first image download waited %v, want careful image interval >= 6s", gap)
	}
	if gap := mediaTimes[1].Sub(mediaTimes[0]); gap < 6*time.Second {
		t.Fatalf("second image download waited %v, want careful image interval >= 6s", gap)
	}
}

// Local pacer preserves all safety invariants: very-slow backoff/stop, source Pace.Stop, STOP file,
// local_pace persistence across restarts, and isolation from remote anchors during a local slow rest.
func TestHistoryLocalPacerSafetyGates(t *testing.T) {
	t.Run("very_slow_backoff_and_stop", func(t *testing.T) {
		src := &fakeHistory{
			info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
			took:  6 * time.Second,
			chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]kb.SourceMessage{"a": historyConv("a", 200, recentStart(200, time.Hour), time.Hour)},
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		ht.plan(true, nil)
		start := ht.clock.Now()
		ht.run()
		if got := src.count("page"); got != 2 {
			t.Fatalf("pages = %d, want 2", got)
		}
		if elapsed := ht.clock.Now().Sub(start); elapsed < 30*time.Minute {
			t.Fatalf("local very-slow did not rest 30m: elapsed %v", elapsed)
		}
		stop, stopped := ReadStop(ht.data)
		if !stopped || stop.Code != "very_slow_twice" {
			t.Fatalf("STOP = %+v (stopped=%v), want very_slow_twice", stop, stopped)
		}
		st := ReadStatus(ht.data)[testSource]
		if st.LocalPace == nil || st.LocalPace.Mult <= 1 {
			t.Fatalf("expected elevated LocalPace multiplier persisted: %+v", st.LocalPace)
		}
	})

	t.Run("source_stop_and_disk_guard", func(t *testing.T) {
		src := &fakeHistory{
			info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
			chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
		}
		src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			if n == 1 {
				return connectorwire.HistoryPage{Pace: &connectorwire.Pace{Stop: true, Reason: "disk guard"}}, nil, true
			}
			return connectorwire.HistoryPage{}, nil, false
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		ht.plan(true, nil)
		ht.run()
		stop, stopped := ReadStop(ht.data)
		if !stopped || stop.Code != "source_stop" || src.count("page") != 1 {
			t.Fatalf("STOP = %+v (stopped=%v), pages = %d", stop, stopped, src.count("page"))
		}
	})

	t.Run("stop_file_halts_before_next_local_call", func(t *testing.T) {
		src := &fakeHistory{
			info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
			chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]kb.SourceMessage{"a": historyConv("a", 120, recentStart(120, time.Hour), time.Hour)},
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			if n == 1 {
				if err := WriteStop(ht.data, Stop{At: ht.clock.Now(), By: "tool", historyReason: NewReason("stop_file")}); err != nil {
					t.Fatal(err)
				}
			}
			return connectorwire.HistoryPage{}, nil, false
		}
		ht.plan(true, nil)
		ht.run()
		if got := src.count("page"); got != 1 {
			t.Fatalf("pages after STOP file = %d, want 1", got)
		}
	})

	t.Run("local_pace_restores_across_restart", func(t *testing.T) {
		src := &fakeHistory{
			info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
			chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]kb.SourceMessage{"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour)},
		}
		var firstPage time.Time
		src.hook = func(_ int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			if firstPage.IsZero() {
				firstPage = src.clock.Now()
			}
			return connectorwire.HistoryPage{}, nil, false
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		ht.plan(true, nil)
		runStart := ht.clock.Now()
		restUntil := runStart.Add(15 * time.Minute)
		UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
			st.LocalPace = &historyPaceState{
				NotBefore:  restUntil,
				Waiting:    "resting",
				Mult:       4,
				BatchLeft:  250,
				WatchUntil: runStart.Add(time.Hour),
			}
		})
		ht.run()
		if firstPage.Before(restUntil) {
			t.Fatalf("local page ran at %v before restored local rest ended at %v", firstPage, restUntil)
		}
		if st := ReadStatus(ht.data)[testSource]; st.LocalPace == nil || st.LocalPace.Mult < 4 {
			t.Fatalf("restored local multiplier was lost: %+v", st.LocalPace)
		}
	})

	t.Run("local_slow_rest_does_not_block_remote_anchors", func(t *testing.T) {
		src := &fakeHistory{
			info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
			chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]kb.SourceMessage{
				"a": historyConv("a", 60, recentStart(60, time.Hour), time.Hour),
				"g": historyConv("g", 11, recentStart(11, time.Minute), time.Minute),
			},
		}
		src.convs["g"][5].Mentioned = true
		var anchorTimes []time.Time
		var secondLocalPage time.Time
		src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			if q.Chat == "a" {
				if n == 1 {
					// Simulate one very-slow local page (6 s -> 30 m rest on localPacer).
					src.clock.Advance(6 * time.Second)
				} else if secondLocalPage.IsZero() {
					secondLocalPage = src.clock.Now()
				}
			}
			return connectorwire.HistoryPage{}, nil, false
		}
		src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
			anchorTimes = append(anchorTimes, src.clock.Now())
			if q.Cursor == "" {
				hit := connectorwire.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
				return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}, More: true, Next: "last"}, nil, true
			}
			return connectorwire.HistoryAnchors{}, nil, true
		}
		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		noQuiet := assistantwire.KBRange{0, 0}
		ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
		ht.selection(func(s *kb.Selection) {
			days := 3
			s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days}}
		})
		ht.plan(true, nil)
		cut, end := ht.e.CutoffFor(3), ht.clock.Now()
		writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
			Source: testSource, Since: cut,
			Years: []historyAnchorYear{{Year: end.Year(), Since: cut, Until: end,
				Periods: []historyAnchorPeriod{{Since: cut, Until: end}}}},
		})
		runStart := ht.clock.Now()
		ht.run()

		if len(anchorTimes) != 2 {
			t.Fatalf("expected 2 anchor calls, got %d", len(anchorTimes))
		}
		// Remote anchors must finish well within 1 minute, without waiting 30m for localPacer's slow rest.
		if anchorDone := anchorTimes[len(anchorTimes)-1].Sub(runStart); anchorDone > 2*time.Minute {
			t.Fatalf("remote anchors were blocked by local slow rest: finished after %v", anchorDone)
		}
		// Meanwhile the second local page of chat a still waited out its full 30m rest.
		if secondLocalPage.Sub(runStart) < 30*time.Minute {
			t.Fatalf("second local page did not wait 30m slow rest: ran after %v", secondLocalPage.Sub(runStart))
		}
		if !slices.Equal(ht.kept("g"), []int{5}) || len(ht.kept("a")) != 60 {
			t.Fatalf("incomplete archive after isolated slow rest: a=%d g=%v", len(ht.kept("a")), ht.kept("g"))
		}
	})
}

// Switching from local to ephemeral mid-run while remotePacer has an active carried-over quiet period immediately
// honors remotePacer's quiet period on the very next archive.history call.
func TestHistoryFillSwitchHonorsRemoteQuietImmediately(t *testing.T) {
	msgs := historyConv("a", 60, recentStart(60, time.Hour), time.Hour)
	var pageTimes []time.Time
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryFill: "local"},
		chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]kb.SourceMessage{"a": msgs},
	}
	src.hook = func(n int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		pageTimes = append(pageTimes, src.clock.Now())
		if n == 1 {
			return connectorwire.HistoryPage{Messages: []kb.SourceMessage{msgs[59]}, More: true, Older: "45", Fill: "ephemeral"}, nil, true
		}
		return connectorwire.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := assistantwire.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.plan(true, nil)

	runStart := ht.clock.Now()
	remoteUntil := runStart.Add(90 * time.Minute)
	UpdateStatus(ht.data, testSource, func(st *SourceStatus) {
		st.Pace = &historyPaceState{NotBefore: remoteUntil, Waiting: "quiet", Mult: 1, BatchLeft: 50}
	})
	ht.run()

	if len(pageTimes) < 2 {
		t.Fatalf("expected >= 2 pages, got %d", len(pageTimes))
	}
	if pageTimes[0].Sub(runStart) > time.Second {
		t.Fatalf("initial local page was blocked by remote quiet: %v", pageTimes[0].Sub(runStart))
	}
	if pageTimes[1].Before(remoteUntil) {
		t.Fatalf("page 2 after switch to ephemeral ran at %v before remote quiet ended at %v", pageTimes[1], remoteUntil)
	}
}

// Regression test for dual-track retry_wait when all chats are in retry backoff (delay > 0), localHold is empty,
// and the remaining retry window is shorter than localPacer's next interval (e.g. 50 ms < 100-300 ms). The loop
// must enter retry_wait rather than falling through to work[i] (where i may equal len(work)) or reading before retryAt.
func TestHistoryDualTrackShortRetryWaitDoesNotPanicOrReadEarly(t *testing.T) {
	for _, remoteState := range []string{"careful", "quiet"} {
		t.Run(remoteState, func(t *testing.T) {
			src := &fakeHistory{
				info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
				chats: []connectorwire.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
				convs: map[string][]kb.SourceMessage{
					"a": historyConv("a", 30, recentStart(30, time.Hour), time.Hour),
					"g": historyConv("g", 11, recentStart(11, time.Minute), time.Minute),
				},
			}
			src.convs["g"][5].Mentioned = true

			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			noQuiet := assistantwire.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.selection(func(s *kb.Selection) {
				days := 3
				s.History = map[string]kb.HistorySelection{testSource: {BackDays: &days}}
			})
			ht.plan(true, nil)
			cut, end := ht.e.CutoffFor(3), ht.clock.Now()
			writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
				Source: testSource, Since: cut,
				Years: []historyAnchorYear{{Year: end.Year(), Since: cut, Until: end,
					Periods: []historyAnchorPeriod{{Since: cut, Until: end}}}},
			})

			var retryAt time.Time
			var secondLocalAt time.Time
			src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Chat == "a" {
					if n == 1 {
						return connectorwire.HistoryPage{Deferred: true, Retry: true, DeferredReason: "local_gap"}, nil, true
					}
					if secondLocalAt.IsZero() {
						secondLocalAt = src.clock.Now()
					}
				}
				return connectorwire.HistoryPage{}, nil, false
			}
			src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
				if q.Cursor == "" {
					retryAt = ht.state("a").RetryAt
					if retryAt.IsZero() {
						t.Fatal("expected chat a to have a retry deadline before anchor search")
					}
					// Advance to 50 ms before retryAt so delay (50 ms) < localPacer interval (100-300 ms) while
					// workLoop's index i == len(work) == 1.
					if gap := retryAt.Add(-50 * time.Millisecond).Sub(ht.clock.Now()); gap > 0 {
						ht.clock.Advance(gap)
					}
					if remoteState == "quiet" {
						ht.d.remotePacer.notBefore = retryAt.Add(time.Hour)
						ht.d.remotePacer.waiting = "quiet"
						ht.d.remotePacer.notBeforeLogged = true
					}
					// Keep chat g anchorless on page 1 so chat a stays the sole active work item in retry backoff
					// when the dual-track loop evaluates the 50 ms retry_wait boundary.
					return connectorwire.HistoryAnchors{More: true, Next: "p2"}, nil, true
				}
				hit := connectorwire.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
				return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}}, nil, true
			}

			ht.run()

			if secondLocalAt.IsZero() {
				t.Fatal("chat a was never retried")
			}
			if secondLocalAt.Before(retryAt) {
				t.Fatalf("chat a retried early at %v before retryAt %v", secondLocalAt, retryAt)
			}
			if st := ht.state("a"); st.State != kb.HistoryDone {
				t.Fatalf("chat a state %+v, want done", st)
			}
			if st := ht.state("g"); st.State != kb.HistoryDone {
				t.Fatalf("chat g state %+v, want done", st)
			}
		})
	}
}
