package source

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ownerFillerCalls are n unrelated tool calls from start on, one every five seconds, enough to make the read prune.
func ownerFillerCalls(seq, n int, start time.Time) []proto.Item {
	out := make([]proto.Item, 0, n)
	for i := range n {
		out = append(out, ownerToolUse(seq+i, start.Add(time.Duration(i)*5*time.Second), "Bash",
			map[string]any{"command": fmt.Sprintf("git log --oneline -n %d", i+1)}))
	}
	return out
}

// ownerPagedRead serves each machine's pages newest first; a page's next one is asked for by its first seq.
func ownerPagedRead(pages map[string][]ownerPage) ownerReader {
	return func(_ context.Context, machine, _ string, before int) (ownerPage, error) {
		list := pages[machine]
		for i, p := range list {
			if before == 0 || (len(p.Items) > 0 && p.Items[len(p.Items)-1].Seq < before) {
				p.HasMore = i < len(list)-1
				return p, nil
			}
		}
		return ownerPage{}, nil
	}
}

// ownerRowSource is the source of the row whose text starts with prefix, "" when there is none.
func ownerRowSource(sc *ownerScan, prefix string) string {
	for _, r := range ownerRowsOf(sc, nil, nil, time.UTC) {
		if strings.HasPrefix(r.Text, prefix) {
			return r.Source
		}
	}
	return ""
}

// A session whose page is scheduled in this round but not consumed yet is open even though its computer's page
// budget is spent: the calls another session's page brought in before it must not be pruned away from its lines.
func TestOwnerScheduledSessionKeepsEvidence(t *testing.T) {
	words := "Please rebase the payment branch onto main and rerun the checks."
	at := ownerT0.Add(20 * time.Minute)
	sender := append([]proto.Item{ownerToolUse(1, at.Add(-10*time.Minute), "Bash",
		map[string]any{"command": "herdr prompt p2 '" + words + "'"})}, ownerFillerCalls(2, 40, at.Add(-9*time.Minute))...)
	pages := map[string][]ownerPage{
		"s": {{Items: sender}},
		"r": {{Items: []proto.Item{ownerText(1, at, words)}}},
	}
	targets := []ownerTarget{{machine: "s", machineName: "S", session: "s"}, {machine: "r", machineName: "R", session: "r"}}
	sc := ownerScanBounded(context.Background(), targets, ownerT0, ownerT0.Add(time.Hour), ownerPagedRead(pages), nil, 1, 1,
		ownerLineWordsMax, ownerRetainBytes)
	if got := ownerRowSource(sc, "Please rebase"); got != ownerSourceAgent {
		t.Fatalf("the receiving session's line is %q: its sender's call was pruned while its page was still scheduled", got)
	}
}

// What the prune keeps: a call an earlier page brought in still proves a line a later page of another session holds,
// and one that proves a line later in the page being consumed, whichever session is read first.
func TestOwnerPruneKeepsWhatLaterLinesNeed(t *testing.T) {
	words := "Ship the onboarding copy once the translations have been reviewed."
	at := ownerT0.Add(40 * time.Minute)
	proving := ownerToolUse(1, at.Add(-time.Minute), "Bash", map[string]any{"command": "herdr prompt p1 '" + words + "'"})
	t.Run("line on a later page", func(t *testing.T) {
		pages := map[string][]ownerPage{
			"s": {{Items: append([]proto.Item{proving}, ownerFillerCalls(2, 40, at.Add(-50*time.Second))...)}},
			"r": {
				{Items: []proto.Item{ownerText(9, at.Add(10*time.Minute), "A newer line on the first page.")}},
				{Items: []proto.Item{ownerText(5, at, words)}},
			},
			// Read after r's first page, with calls of its own after r's frontier: the prune drops those, not proving.
			"t": {{Items: ownerFillerCalls(1, 40, at.Add(11*time.Minute))}},
		}
		targets := []ownerTarget{{machine: "s", session: "s"}, {machine: "r", session: "r"}, {machine: "t", session: "t"}}
		for _, readers := range []int{1, ownerReaders} {
			sc := ownerScanBounded(context.Background(), targets, ownerT0, ownerT0.Add(2*time.Hour), ownerPagedRead(pages), nil, 10,
				readers, ownerLineWordsMax, ownerRetainBytes)
			if got := ownerRowSource(sc, "Ship the onboarding"); got != ownerSourceAgent {
				t.Fatalf("readers %d: the later page's line is %q", readers, got)
			}
		}
	})
	t.Run("prune in the middle of the line's page", func(t *testing.T) {
		receiver := append(ownerFillerCalls(1, 40, at.Add(-5*time.Minute)), ownerText(50, at, words))
		pages := map[string][]ownerPage{"s": {{Items: []proto.Item{proving}}}, "r": {{Items: receiver}}}
		for _, order := range [][]ownerTarget{
			{{machine: "s", session: "s"}, {machine: "r", session: "r"}},
			{{machine: "r", session: "r"}, {machine: "s", session: "s"}},
		} {
			for _, readers := range []int{1, ownerReaders} {
				sc := ownerScanBounded(context.Background(), order, ownerT0, ownerT0.Add(2*time.Hour), ownerPagedRead(pages), nil, 1,
					readers, ownerLineWordsMax, ownerRetainBytes)
				if got := ownerRowSource(sc, "Ship the onboarding"); got != ownerSourceAgent {
					t.Fatalf("%s first, readers %d: the line is %q", order[0].machine, readers, got)
				}
			}
		}
	})
}

// The prune predicate on its own: a call stays while another open session may still yield a line at or after it,
// a session's own call or one later than every open frontier goes, and dropped calls leave nothing behind in the
// slice's spare capacity.
func TestOwnerPruneDropsUnneededCallsAndClearsThem(t *testing.T) {
	at := ownerT0
	call := func(session string, d time.Duration) ownerCall {
		return ownerCall{at: at.Add(d), machine: session, session: session, name: "Bash", who: session, words: strings.Repeat("w", 64)}
	}
	open := ownerReadState{target: ownerTarget{machine: "b", session: "b"}, oldestTS: at}
	for _, c := range []struct {
		name  string
		state ownerReadState
		used  int
		want  []bool // for the calls below, in order
	}{
		{"open session with pages left", open, 0, []bool{true, false, false}},
		{"budget spent, page still scheduled", func() ownerReadState { s := open; s.pending = true; return s }(), 1, []bool{true, false, false}},
		{"budget spent, nothing scheduled", open, 1, []bool{false, false, false}},
		{"page being consumed, newer items in it", func() ownerReadState {
			s := open
			s.pending, s.reading, s.pageNewest = true, true, at.Add(2*time.Minute)
			return s
		}(), 1, []bool{true, true, false}},
		{"page being consumed, nothing newer in it", func() ownerReadState {
			s := open
			s.pending, s.reading, s.pageNewest = true, true, at.Add(-time.Hour)
			return s
		}(), 1, []bool{true, false, false}},
		{"done", func() ownerReadState { s := open; s.done = true; return s }(), 0, []bool{false, false, false}},
	} {
		e := ownerEvidence{calls: make([]ownerCall, 0, 8)}
		e.calls = append(e.calls, call("a", -time.Minute), call("a", time.Minute), call("b", -time.Minute))
		retain := &ownerRetain{limit: ownerRetainBytes}
		for _, x := range e.calls {
			retain.chargeEvidence(ownerCallBytes(x, retain.limit))
		}
		want := map[string]bool{}
		for i, keep := range c.want {
			want[fmt.Sprint(e.calls[i].session, e.calls[i].at)] = keep
		}
		e.prune(nil, []ownerReadState{c.state}, map[string]int{"b": c.used}, 1, retain)
		kept := 0
		for _, x := range e.calls {
			if !want[fmt.Sprint(x.session, x.at)] {
				t.Errorf("%s: kept %s's call at %v", c.name, x.session, x.at)
			}
			kept++
		}
		for _, keep := range want {
			if keep {
				kept--
			}
		}
		if kept != 0 {
			t.Errorf("%s: %d calls fewer or more than expected: %+v", c.name, kept, e.calls)
		}
		for i, x := range e.calls[len(e.calls):cap(e.calls)] {
			if x != (ownerCall{}) {
				t.Errorf("%s: spare slot %d still holds a dropped call's words (%d bytes)", c.name, i, len(x.words))
			}
		}
		if want := ownerCallBytes(call("a", 0), retain.limit) * len(e.calls); retain.evidence != want {
			t.Errorf("%s: %d evidence bytes charged for %d calls, want %d", c.name, retain.evidence, len(e.calls), want)
		}
	}
}

// ownerBandFleet is a synthetic fleet read back in ten-minute bands: every session's page p covers the same band, with
// a large non-row item, a call that sends the next session's line of that band, fillers and one owner line.
type ownerBandFleet struct {
	machines, sessions, pages, fillers int
	end                                time.Time
	payload                            string // shared by every large item: big on the wire, not in the test's heap
	inflight, peak, reads, raw         atomic.Int64
}

func (f *ownerBandFleet) n() int { return f.machines * f.sessions }

func (f *ownerBandFleet) targets() []ownerTarget {
	var out []ownerTarget
	for m := range f.machines {
		for s := range f.sessions {
			id := fmt.Sprintf("m%d", m)
			out = append(out, ownerTarget{machine: id, machineName: id, session: fmt.Sprintf("s%d", s), title: "T"})
		}
	}
	return out
}

func (f *ownerBandFleet) words(x, p int) string {
	return fmt.Sprintf("Owner request %d on band %d: please review the change set and report back today.", x, p)
}

func (f *ownerBandFleet) per() int { return f.fillers + 3 }

func (f *ownerBandFleet) page(x, p int) ownerPage {
	start := f.end.Add(-time.Duration(p+1) * 10 * time.Minute)
	seq := (f.pages-1-p)*f.per() + 1
	items := []proto.Item{{ID: fmt.Sprintf("big-%d-%d", x, p), Seq: seq, TS: start.Add(30 * time.Second), Role: "assistant",
		Kind: proto.KindText, Text: f.payload}}
	next := (x + 1) % f.n()
	items = append(items, ownerToolUse(seq+1, start.Add(time.Minute), "Bash",
		map[string]any{"command": "herdr prompt p1 '" + f.words(next, p) + "'"}))
	for i := range f.fillers {
		items = append(items, ownerToolUse(seq+2+i, start.Add(2*time.Minute+time.Duration(i)*time.Second), "Bash",
			map[string]any{"command": fmt.Sprintf("make check %d %d %d %s", x, p, i, strings.Repeat("z", 1024))}))
	}
	line := ownerText(seq+2+f.fillers, start.Add(7*time.Minute), f.words(x, p))
	line.ID = fmt.Sprintf("u-%d-%d", x, p)
	items = append(items, line)
	f.raw.Add(int64(len(f.payload)))
	return ownerPage{Items: items, HasMore: p < f.pages-1}
}

func (f *ownerBandFleet) read(_ context.Context, machine, session string, before int) (ownerPage, error) {
	now := f.inflight.Add(1)
	defer f.inflight.Add(-1)
	for {
		peak := f.peak.Load()
		if now <= peak || f.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	f.reads.Add(1)
	var m, s int
	fmt.Sscanf(machine+" "+session, "m%d s%d", &m, &s)
	p := 0
	if before > 0 {
		p = f.pages - 1 - (before-1)/f.per() + 1
	}
	return f.page(m*f.sessions+s, p), nil
}

func (f *ownerBandFleet) window() (time.Time, time.Time) {
	return f.end.Add(-time.Duration(f.pages)*10*time.Minute - time.Hour), f.end.Add(time.Hour)
}

// A window whose pages come to far more than the 64 MiB the read once inspected in all: mostly large items that
// never become rows and calls the prune can drop. Every page is read once, at most four requests at a time, under a
// retained cap of 3 MiB, with no gap; every line is there and proven by the call that sent it, as a serial read
// finds it.
func TestOwnerLargeWindowReadsEverythingWithinBounds(t *testing.T) {
	fleet := func() *ownerBandFleet {
		return &ownerBandFleet{machines: 4, sessions: 3, pages: 9, fillers: 40, end: ownerT0.Add(48 * time.Hour),
			payload: strings.Repeat("r", 1<<20)}
	}
	f := fleet()
	from, until := f.window()
	const retain = 3 << 20
	sc := ownerScanBounded(context.Background(), f.targets(), from, until, f.read, nil, 100, ownerReaders, ownerLineWordsMax, retain)
	if f.raw.Load() <= 96<<20 {
		t.Fatalf("the fixture served only %d bytes", f.raw.Load())
	}
	if sc.limited || len(sc.unread)+len(sc.incomplete) != 0 {
		t.Fatalf("limited=%v gaps=%v / %v", sc.limited, sc.unread, sc.incomplete)
	}
	if want := int64(f.n() * f.pages); f.reads.Load() != want {
		t.Fatalf("%d page reads, want %d", f.reads.Load(), want)
	}
	if p := f.peak.Load(); p > ownerReaders {
		t.Fatalf("%d requests in flight at once, over %d", p, ownerReaders)
	}
	rows := ownerRowsOf(sc, nil, nil, time.UTC)
	if len(rows) != f.n()*f.pages {
		t.Fatalf("%d rows, want %d", len(rows), f.n()*f.pages)
	}
	for _, r := range rows {
		if r.Source != ownerSourceAgent {
			t.Fatalf("row %q is %s: its sender's call was lost", r.Text, r.Source)
		}
	}
	g := fleet()
	serial := ownerScanBounded(context.Background(), g.targets(), from, until, g.read, nil, 100, 1, ownerLineWordsMax, retain)
	if !reflect.DeepEqual(serial, sc) {
		t.Fatal("the parallel read of the large window differs from the serial one")
	}
	t.Logf("served %d MiB in %d pages; %d lines, %d calls, retained cap %d MiB", f.raw.Load()>>20, f.reads.Load(),
		len(sc.lines), f.n()*f.pages*(f.fillers+1), retain>>20)
}

// The refresh compares only what is new: doubling the calls and lines of a read roughly doubles the pairs compared,
// where re-matching every line at each prune would quadruple them. The figures are logged for the PR.
func TestOwnerPruneWorkGrowsLinearly(t *testing.T) {
	run := func(pages int) (work, calls, lines int, took time.Duration) {
		f := &ownerBandFleet{machines: 4, sessions: 5, pages: pages, fillers: 10, end: ownerT0.Add(72 * time.Hour)}
		from, until := f.window()
		start := time.Now()
		sc := ownerScanBounded(context.Background(), f.targets(), from, until, f.read, nil, 10*pages, ownerReaders,
			ownerLineWordsMax, ownerRetainBytes)
		took = time.Since(start)
		if sc.limited || len(sc.unread)+len(sc.incomplete) != 0 || len(sc.lines) != f.n()*pages {
			t.Fatalf("pages %d: limited=%v lines=%d gaps=%v / %v", pages, sc.limited, len(sc.lines), sc.unread, sc.incomplete)
		}
		if pages == 150 {
			// What the read charged for the same line before it was judged on reading: the trimmed raw item and its
			// target, twice.
			l := sc.lines[0]
			raw := struct {
				line   ownerLine
				target *ownerTarget
			}{ownerLine{item: proto.Item{ID: l.item, Seq: l.seq, TS: l.at, Role: "user", Kind: proto.KindText, Text: l.verdict.text},
				machine: l.machine, session: l.session, typedTurn: true}, l.target}
			now, before := ownerLineBytes(l, ownerRetainBytes), 2*ownerSize(raw, ownerRetainBytes)
			t.Logf("one line is charged %d retained bytes (its session's target once %d more); the raw line was %d",
				now, ownerSize(*l.target, ownerRetainBytes), before)
			if now > before {
				t.Fatalf("a judged line costs %d bytes of the cap, more than the %d its raw line did", now, before)
			}
		}
		return sc.evidence.work, f.n() * pages * (f.fillers + 1), len(sc.lines), took
	}
	w1, c1, l1, t1 := run(75)
	w2, c2, l2, t2 := run(150)
	t.Logf("%d calls, %d lines: %d pairs compared in %v", c1, l1, w1, t1)
	t.Logf("%d calls, %d lines: %d pairs compared in %v", c2, l2, w2, t2)
	if w2 > 5*w1/2 {
		t.Fatalf("doubling the read multiplied the pairs compared by %.2f", float64(w2)/float64(w1))
	}
	if w2 > 64*(c2+l2) {
		t.Fatalf("%d pairs compared for %d calls and %d lines", w2, c2, l2)
	}
}
