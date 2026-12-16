package kbhistory

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func configureMentions(t *testing.T, ht *historyTest, ignore bool) {
	t.Helper()
	ht.selection(func(s *testSelection) {
		mr := historyMessages(t, intPtr(0), intPtr(0), false)
		r := mr.Rules["mentions"]
		r.IgnoreBotSenders = boolPtr(ignore)
		r.IncludeAll = boolPtr(false)
		mr.Rules["mentions"] = r
		s.History[testSource] = testHistorySelection{Messages: mr, BackDays: intPtr(30)}
	})
}

func TestUnreadableCompleteCachedAnchors(t *testing.T) {
	msgs := historyConv("g", 125, recentStart(125, time.Minute), time.Minute)
	src := positionalSource("g", msgs, span(0, 59)...)
	msgs[120].SenderType = "bot"
	msgs[121].MentionedAll = true
	msgs[122].At = time.Now().UTC().AddDate(0, 0, -40)
	msgs[123].ID = msgs[60].ID
	for i := 60; i < len(msgs); i++ {
		m := msgs[i]
		a := history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true, Message: &m}
		if i == 124 {
			a.Message = nil
		}
		src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], a)
	}
	src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		return history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}, nil, true
	}
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Chat != "" {
			t.Fatalf("unexpected refresh %+v", q)
		}
		return history.HistoryAnchors{}, nil, false
	}
	ht := newHistoryTest(t, src)
	configureMentions(t, ht, true)
	ht.plan(true, nil)
	ht.run()
	st := ht.state("g")
	if got := ht.kept("g"); !slices.Equal(got, span(0, 119)) || st.Written != 120 || st.State != history.HistoryUnreadable {
		t.Fatalf("kept %v, written %d, state %s", got, st.Written, st.State)
	}
}

func TestUnreadableCachePermission(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		prior     int
		state     string
		refresh   int
	}{
		{"legacy", `{"unreadable":true,"local_only":true,"fill":"local"}`, 0, history.HistoryUnreadable, 1},
		{"restricted", `{"unreadable":true,"cached_anchors_allowed":false}`, 0, history.HistoryUnreadable, 1},
		{"prior_deferral", `{"unreadable":true,"cached_anchors_allowed":true}`, 1, history.HistoryUnreadable, 0},
		{"excluded", `{"unreadable":true,"cached_anchors_allowed":true,"deferred":true,"deferred_reason":"visibility_excluded"}`, 0, history.HistoryDeferred, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Deferred = tc.prior
			m := ht.src.convs["g"][100]
			hit := history.HistoryAnchor{Chat: "g", Position: "100", At: m.At, Mine: true, Message: &m}
			w.cache = &historyAnchorsCache{Done: true, Anchors: []history.HistoryAnchor{hit}}
			var page history.HistoryPage
			if err := json.Unmarshal([]byte(tc.raw), &page); err != nil {
				t.Fatal(err)
			}
			ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) { return page, nil, true }
			refresh := 0
			ht.src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				if q.Chat != "g" {
					t.Fatalf("unexpected scope %+v", q)
				}
				refresh++
				fresh := m
				fresh.Text = "Fresh result #101."
				hit.Message = &fresh
				return history.HistoryAnchors{Anchors: []history.HistoryAnchor{hit}}, nil, true
			}
			if _, err := ht.d.stepPositional(context.Background(), ht.e, w, st); err != nil {
				t.Fatal(err)
			}
			var want []int
			if tc.refresh > 0 {
				want = []int{101}
			}
			if got := ht.kept("g"); refresh != tc.refresh || !slices.Equal(got, want) || st.Written != len(want) || st.State != tc.state {
				t.Fatalf("refresh %d kept %v state %+v", refresh, got, st)
			}
		})
	}
}

func TestWideAnchorDirectionalReads(t *testing.T) {
	for _, mode := range []string{"full", "short", "deleted", "stalled", "deferred", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			ht.cfg.Sources[0].PageLimit = 0
			ht.d.info.HistoryPageLimit = 90
			msgs := ht.src.convs["g"]
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Before == "" || q.Around != "" || q.After != "" || q.Limit != 90 || n == 1 && q.Before != "151" {
					t.Fatalf("unexpected query %+v", q)
				}
				end, err := strconv.Atoi(q.Before)
				if err != nil {
					t.Fatal(err)
				}
				if n == 1 {
					switch mode {
					case "deleted":
						return history.HistoryPage{More: true, Older: "145", Deferred: true, DeferredReason: "history_cursor_unknown"}, nil, true
					case "stalled":
						return history.HistoryPage{More: true, Older: q.Before}, nil, true
					case "deferred":
						return history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
					case "unreadable":
						return history.HistoryPage{Unreadable: true}, nil, true
					}
				}
				limit := q.Limit
				if mode == "short" {
					limit = 30
				}
				lo := max(0, end-limit)
				return history.HistoryPage{Messages: msgs[lo:end], Older: strconv.Itoa(lo), More: lo > 0}, nil, true
			}
			for range 5 {
				done, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
				if err != nil {
					t.Fatal(err)
				}
				if done || !hasUnreadWindow(st.Positions.Have, historyWindows(st.Positions.Anchors, 50, 0)) {
					break
				}
			}
			if mode == "stalled" || mode == "deferred" || mode == "unreadable" {
				wantState := history.HistoryDeferred
				if mode == "unreadable" {
					wantState = history.HistoryUnreadable
				}
				if ht.src.pages != 1 || len(st.Positions.Have) != 0 || st.State != wantState {
					t.Fatalf("state %+v, calls %v", st, ht.src.calls)
				}
				return
			}
			want := span(50, 150)
			calls := 2
			if mode == "full" && ht.src.pages == 2 && ht.src.queries[1].Before != "61" {
				t.Fatalf("wrong second cursor %+v", ht.src.queries)
			}
			if mode == "short" {
				calls = 4
			}
			if mode == "deleted" {
				want = span(50, 144)
				calls = 3
			}
			if got := ht.kept("g"); !slices.Equal(got, want) || ht.src.pages != calls || st.Written != len(want) || !historyCovered(st.Positions.Have, 150) {
				t.Fatalf("kept %v queries %+v state %+v", got, ht.src.queries, st)
			}
		})
	}
}

func TestBotMentionWindowSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bot, ignore bool
		want        []int
	}{
		{"bot_dm", true, true, []int{10}},
		{"bot_dm_allowed", true, false, []int{10, 100}},
		{"group", false, true, []int{10, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := historyConv("g", 110, recentStart(110, time.Minute), time.Minute, 10)
			src := positionalSource("g", msgs, 10)
			src.info.HistoryPageLimit = 90
			if tc.bot {
				src.chats[0].Kind = "dm"
				src.chats[0].Bot = true
			}
			m := msgs[100]
			src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true})
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].PageLimit = 0
			configureMentions(t, ht, tc.ignore)
			ht.plan(true, nil)
			ht.run()
			if got := ht.kept("g"); !slices.Equal(got, tc.want) || len(src.queries) != len(tc.want) {
				t.Fatalf("kept %v, queries %+v", got, src.queries)
			}
			for _, q := range src.queries {
				if q.Limit != 1 || q.Around == "" {
					t.Fatalf("expected a single position: %+v", q)
				}
			}
		})
	}
}

func TestAnchorQueryThreshold(t *testing.T) {
	ht, _, st := proofFixture(t)
	d := ht.d
	d.info.HistoryPageLimit = 90
	if got := d.windowQuery(st.Positions, 75, 125); got.Around != "100" {
		t.Fatalf("51 positions fit around the anchor: %+v", got)
	}
	if got := d.windowQuery(st.Positions, 74, 125); got.Before != "126" {
		t.Fatalf("52 positions need a directional read: %+v", got)
	}
	d.info.HistoryPageLimit = 50
	if got := d.windowQuery(st.Positions, 50, 150); got.Around != "100" {
		t.Fatalf("small connector page: %+v", got)
	}
}

func TestBotMentionCheckpointKeepsMine(t *testing.T) {
	ht, w, st := proofFixture(t)
	w.chat.Bot, w.need.IgnoreBotSenders = true, true
	st.Positions.Anchors = append(st.Positions.Anchors, history.PositionAnchor{Pos: 160})
	cache := historyAnchorsCache{Done: true}
	changed, _ := cache.syncPositions(ht.e, w, st, nil)
	if !changed || len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].Mine {
		t.Fatalf("restored anchors %+v", st.Positions.Anchors)
	}
}
