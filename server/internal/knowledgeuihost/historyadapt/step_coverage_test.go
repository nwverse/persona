package historyadapt

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func TestStepDirectionalCoverage(t *testing.T) {
	// Owner window [38,42]. The exclusive cursor proves the near edge.
	// The far edge requires a survivor, a numeric empty page or a terminal page.
	for _, tc := range []struct {
		name, dir string
		cursor    int64
		page      history.HistoryPage
		live      []int64
		want      [2]int64
	}{
		{"before gap", "before", 43, history.HistoryPage{More: true}, []int64{39, 40}, [2]int64{39, 42}},
		{"after gap", "after", 37, history.HistoryPage{Newer: "41"}, []int64{40, 41}, [2]int64{38, 41}},
		{"start", "before", 43, history.HistoryPage{}, []int64{40}, [2]int64{38, 42}},
		{"end", "after", 37, history.HistoryPage{}, []int64{40}, [2]int64{38, 42}},
		{"empty before", "before", 43, history.HistoryPage{More: true, Older: "39"}, nil, [2]int64{39, 42}},
		{"empty after", "after", 37, history.HistoryPage{Newer: "41"}, nil, [2]int64{38, 41}},
		{"empty start", "before", 43, history.HistoryPage{}, nil, [2]int64{38, 42}},
		{"empty end", "after", 37, history.HistoryPage{}, nil, [2]int64{38, 42}},
		{"wrong older", "before", 43, history.HistoryPage{More: true, Older: "43"}, nil, [2]int64{}},
		{"wrong newer", "after", 37, history.HistoryPage{Newer: "36"}, nil, [2]int64{}},
		{"deferred", "before", 43, history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, []int64{40}, [2]int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := mentionStep(t, "40")
			op := f.positionRead(t, tc.dir, tc.cursor, tc.page, tc.live...)
			op.Cover = &[2]int64{38, 42}
			if *op.Cover != tc.want && f.send(t.Context(), op) == nil {
				t.Fatal("unproved edge accepted")
			}
			if tc.want != [2]int64{} {
				f.cover(t, op, tc.want[0], tc.want[1], false)
				if !slices.Equal(f.c.view.Positions.Have, [][2]int64{tc.want}) {
					t.Fatal("wrong coverage", f.c.view.Positions.Have)
				}
			}
		})
	}
}

func TestStepCoverageBoundaries(t *testing.T) {
	// A certified center and a live span do not prove the gap between them.
	f := mentionStep(t)
	page := history.HistoryPage{ProvenLo: new(int64(100)), ProvenHi: new(int64(100))}
	op := f.positionRead(t, "around", 100, page, 103, 105)
	for _, span := range [][2]int64{{-1, 100}, {105, 103}, {100, 105}} {
		op.Cover = &span
		if f.send(t.Context(), op) == nil {
			t.Fatal("accepted invalid interval", span)
		}
	}
	op.Cover, op.Finish = &[2]int64{103, 105}, true
	if f.send(t.Context(), op) == nil {
		t.Fatal("finished with an incomplete window")
	}
	f.cover(t, op, 103, 105, false)
	for _, tc := range []struct {
		dir, owner string
		cursor     int64
	}{
		{"before", "103", 102}, {"after", "97", 98},
	} {
		f := mentionStep(t, tc.owner)
		op := f.positionRead(t, tc.dir, tc.cursor, history.HistoryPage{More: true, Newer: "101"}, 99, 101)
		f.cover(t, op, 99, 101, false)
		if _, mention := windowAt(f.c.view, 100); !mention {
			t.Fatal("in-direction page did not check the mention", tc.dir)
		}
	}
}

func TestStepUncheckedMentionContext(t *testing.T) {
	f := mentionStep(t, "105")
	// Before 105 proves the skipped positions up to 104, but both survivors
	// precede the mention at 100. Neither row has a verified window yet.
	op := f.positionRead(t, "before", 105, history.HistoryPage{More: true}, 97, 99)
	op.Cover = &[2]int64{97, 104}
	if f.send(t.Context(), op) == nil {
		t.Fatal("covered an unchecked window")
	}
	op.Cover = &[2]int64{103, 104}
	if f.send(t.Context(), op) == nil {
		t.Fatal("wrote unchecked context alongside a valid owner window")
	}
	op.Drop, op.Context = op.Context, nil
	f.cover(t, op, 103, 104, false)
	if f.c.view.Positions.Anchors[0].MentionChecked || f.c.previous.Written != 0 {
		t.Fatal("cursor gap verified a mention")
	}
}

func TestStepSparsePositionCompletion(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Unix(100, 0)
		width := rapid.IntRange(3, 20).Draw(rt, "window")
		center := rapid.Int64Range(30, 500).Draw(rt, "owner")
		lo, hi := center-int64(width), center+int64(width)
		ps := &history.PositionState{}
		c := &boundChat{view: stepChat{Cutoff: at, Plan: history.ReadPlan{Read: true, Personal: true, Mine: true, Context: width, Mentions: true, MentionContext: 1}, Positions: ps}, source: &boundSource{start: at.Add(time.Hour)}}
		c.source.view.Search = []stepSearch{{Since: at, Until: c.source.start, Done: true}}
		p := issuedPage{chat: c, view: stepPage{Ref: "p", Direction: "around", Position: &center}}
		op := stepResponse{Page: "p", Cover: &[2]int64{lo, hi}, Finish: true}
		for pos := lo; pos <= hi; pos++ {
			mine := pos == center
			interior := lo < pos && pos < hi && !mine
			mention := interior && (pos == center-1 || pos != center+1 && rapid.Bool().Draw(rt, "mention"))
			if mine || mention {
				ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: pos, At: at, Mine: mine})
			}
			if interior && (pos == center-1 || pos == center+1 || rapid.Bool().Draw(rt, "deleted")) {
				continue
			}
			ref := strconv.FormatInt(pos, 10)
			p.view.Messages = append(p.view.Messages, stepMessage{Ref: ref, At: at, Position: &pos, Mine: mine, Mention: mention})
			p.body = append(p.body, history.SourceMessage{Position: ref, At: at, Mine: mine, Mentioned: mention})
			if mine || mention {
				op.Keep = append(op.Keep, ref)
			} else {
				op.Context = append(op.Context, ref)
			}
		}
		result, err := p.prove(op)
		if err != nil || !result.Next.Finished() || len(result.Messages) != len(p.body) || !slices.Equal(result.Next.Positions.Have, [][2]int64{{lo, hi}}) {
			rt.Fatal("sparse window did not finish", err)
		}
		for _, a := range result.Next.Positions.Anchors {
			if a.Mine == a.MentionChecked {
				rt.Fatal("wrong check", a)
			}
		}
		// Remove a surviving edge without any proof of its deletion.
		if rapid.Bool().Draw(rt, "left") {
			p.view.Messages = p.view.Messages[1:]
		} else {
			p.view.Messages = p.view.Messages[:len(p.view.Messages)-1]
		}
		if _, ok := p.covered(*op.Cover); ok {
			rt.Fatal("missing edge was credited")
		}
	})
}

// Each case starts with the program's read. Its next request, including
// page, can be sent directly to the program. Rebind only the random refs.
func TestStepCoverageExamples(t *testing.T) {
	raw, err := os.ReadFile("testdata/step_coverage.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name           string
		Read, Response json.RawMessage
		Request        stepRequest
		Accept         bool
		After          struct {
			State   string
			Read    int
			Have    [][2]int64
			Checked []int64
			RetryAt time.Time `json:"retry_at"`
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatal("invalid examples", err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			req := tc.Request
			src, page := req.Sources[0], req.Page
			chat := src.Chats[0]
			f := positionStep(t, chat.Plan.Context, chat.Plan.MentionContext)
			st := f.c.checkpoint().Next
			st.UpdatedAt = req.Now
			st.Positions, st.Read, st.State = chat.Positions, chat.Read, chat.State
			if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
				t.Fatal(err)
			}
			f.r.id, f.r.chats = req.Round, map[string]*boundChat{chat.Ref: f.c}
			f.c.view, f.c.previous = chat, st
			src.Chats = nil
			f.c.source.view, f.c.source.start = src, req.Now
			f.h.answer = history.HistoryPage{Deferred: page.Deferred, DeferredReason: page.Reason, ProvenLo: page.ProvenLo, ProvenHi: page.ProvenHi, More: page.More}
			for _, m := range page.Messages {
				f.h.answer.Messages = append(f.h.answer.Messages, history.SourceMessage{ID: m.Ref, Text: m.Ref, Position: strconv.FormatInt(*m.Position, 10), At: m.At, Mine: m.Mine, Mentioned: m.Mention})
			}
			if _, err := f.r.accept(t.Context(), tc.Read, req.Now); err != nil {
				t.Fatal(err)
			}
			got := &f.r.pending.view
			got.Ref = page.Ref
			for i := range got.Messages {
				got.Messages[i].Ref = page.Messages[i].Ref
			}
			issued, err := f.r.request(t.Context(), req.Now)
			if err != nil || !reflect.DeepEqual(issued, req) {
				t.Fatalf("fixture differs from issued request: page=%+v, error=%v", got, err)
			}
			wake, err := f.r.accept(t.Context(), tc.Response, req.Now)
			if (err == nil) != tc.Accept || !wake.Equal(tc.After.RetryAt) {
				t.Fatalf("accept=%v, wake=%v, error=%v", tc.Accept, wake, err)
			}
			state, ok, err := f.h.assets.HistoryState(f.c.id)
			if !ok || err != nil {
				t.Fatal("missing state", err)
			}
			var checked []int64
			for _, a := range state.Positions.Anchors {
				if a.MentionChecked {
					checked = append(checked, a.Pos)
				}
			}
			want := tc.After
			if state.State != want.State || state.Read != want.Read || !state.RetryAt.Equal(want.RetryAt) || !slices.Equal(state.Positions.Have, want.Have) || !slices.Equal(checked, want.Checked) {
				t.Fatalf("got %+v, checked %v, have %v", state, checked, state.Positions.Have)
			}
		})
	}
}

// The query belongs to the page even when no survivor is at the center.
func TestStepPageQueryZero(t *testing.T) {
	f := mentionStep(t, "0")
	op := f.positionRead(t, "around", 0, history.HistoryPage{}, 1, 2)
	req, err := f.r.request(t.Context(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(req.Page)
	var page stepPage
	if err != nil || json.Unmarshal(raw, &page) != nil || page.Direction != "around" || page.Position == nil || *page.Position != 0 {
		t.Fatalf("lost query at position zero: %s", raw)
	}
	op.Cover = &[2]int64{1, 2}
	forged := op
	forged.Direction, forged.Position = "before", new(int64(3))
	if f.send(t.Context(), forged) == nil {
		t.Fatal("commit supplied its own query")
	}
	if err := f.send(t.Context(), op); err != nil {
		t.Fatal(err)
	}
}

func TestStepPendingPageRestart(t *testing.T) {
	for _, tc := range []struct {
		dir   string
		pos   int64
		page  history.HistoryPage
		live  []int64
		cover [2]int64
	}{
		{"before", 43, history.HistoryPage{More: true}, []int64{39, 40}, [2]int64{39, 42}},
		{"after", 37, history.HistoryPage{Newer: "41"}, []int64{40, 41}, [2]int64{38, 41}},
		{"around", 100, deletedPage(98, 102), nil, [2]int64{98, 102}},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			f := mentionStep(t, "40")
			op := f.positionRead(t, tc.dir, tc.pos, tc.page, tc.live...)
			op.Cover = &tc.cover
			prev := f.r
			f.h.beforeReturn = func() { t.Fatal("the host issued another source read") }
			f.generation++
			f.reopen(t)
			req, err := f.r.request(t.Context(), f.now)
			if err != nil || req.Page == nil || req.Page.Direction != tc.dir || req.Page.Position == nil || *req.Page.Position != tc.pos {
				t.Fatalf("lost issuing query: %+v, %v", req.Page, err)
			}
			if req.Round == prev.id || req.Page.Ref == op.Page || req.Page.Chat != f.c.view.Ref || f.send(t.Context(), op) == nil {
				t.Fatal("retired request survived restart")
			}
			next := stepResponse{Op: "commit", Page: req.Page.Ref, Cover: &tc.cover}
			for _, m := range req.Page.Messages {
				if slices.Contains(op.Keep, m.Ref) || slices.Contains(op.Context, m.Ref) {
					t.Fatal("reused a message reference")
				}
				if m.Mine {
					next.Keep = append(next.Keep, m.Ref)
				} else {
					next.Context = append(next.Context, m.Ref)
				}
			}
			if err := f.send(t.Context(), next); err != nil || !slices.Equal(f.c.view.Positions.Have, [][2]int64{tc.cover}) {
				t.Fatal("could not commit the reissued page", err)
			}
		})
	}
}

func TestStepPendingPageRequiresQuery(t *testing.T) {
	for _, change := range []string{"missing query", "consent changed", "progress moved"} {
		t.Run(change, func(t *testing.T) {
			f := mentionStep(t)
			f.positionRead(t, "around", 100, deletedPage(98, 102))
			switch change {
			case "missing query":
				f.r.pending.view.Direction, f.r.pending.view.Position = "", nil
			case "consent changed":
				f.store.ChangeHistoryConsent()()
			case "progress moved":
				next := f.c.previous
				next.Read++
				if err := f.h.assets.PutHistoryState(f.c.id, next); err != nil {
					t.Fatal(err)
				}
			}
			f.generation++
			f.h.raw = history.HistoryQuery{}
			f.reopen(t)
			if f.r.pending != nil || f.h.raw.Chat != "" || f.c.view.Positions.Anchors[0].MentionChecked {
				t.Fatal("restored an unbound page or reread without an instruction")
			}
			f.cover(t, f.positionRead(t, "around", 100, deletedPage(98, 102)), 98, 102, false)
			if f.h.raw.Around != "100" || !f.c.view.Positions.Anchors[0].MentionChecked {
				t.Fatal("fresh read did not verify the deletion")
			}
		})
	}
}
