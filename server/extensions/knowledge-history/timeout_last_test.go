package kbhistory

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func twoChatSource(ids ...string) *fakeHistory {
	src := &fakeHistory{convs: map[string][]history.SourceMessage{}}
	for _, id := range ids {
		src.chats = append(src.chats, history.HistoryChat{ID: id, Kind: "dm"})
		src.convs[id] = historyConv(id, 60, recentStart(60, time.Hour), time.Hour)
	}
	return src
}

// The root cause of the stops: a read that took about 30 s and came back as an error without a code. The driver
// classifies that as call_no_code and stops the whole import (unchanged here; this pins what the connector must
// not send for a timeout).
func TestHistoryUncodedSlowErrorStopsTheImport(t *testing.T) {
	src := twoChatSource("a", "b")
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 2 {
			src.clock.Advance(31 * time.Second)
			return history.HistoryPage{}, errors.New("connector: the read timed out"), true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	stop, stopped := readStop(ht.e)
	if !stopped || stop.Code != "call_no_code" {
		t.Fatalf("STOP %+v %v", stop, stopped)
	}
}

// What the connector answers for a timed-out read now: a deferred page with retry for that chat. The same 31 s call
// rests the pacer as a very slow call (thresholds unchanged), the other chat goes on, the timed-out chat is read again
// from the same place after its own backoff, and the import finishes without a stop and without losing a message.
func TestHistoryTimeoutDeferredRetryKeepsTheImportRunning(t *testing.T) {
	src := twoChatSource("a", "b")
	var timedOut string
	var timedOutQuery history.HistoryQuery
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 2 {
			timedOut, timedOutQuery = q.Chat, q
			src.clock.Advance(31 * time.Second)
			return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "read_timeout"}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("stopped: %+v", stop)
	}
	st := readStatus(ht.data)[testSource]
	if st.State != "done" || st.LastStop != nil {
		t.Fatalf("status %+v", st)
	}
	if st.LastSlow == nil || st.LastSlow.Code != "very_slow" {
		t.Fatalf("the slow call was not charged as before: %+v", st.LastSlow)
	}
	for _, id := range []string{"a", "b"} {
		if got := ht.kept(id); !slices.Equal(got, span(0, 59)) {
			t.Fatalf("chat %s kept %v", id, got)
		}
		if s := ht.state(id); s.State != history.HistoryDone || s.Retries != 0 || !s.RetryAt.IsZero() {
			t.Fatalf("chat %s state %+v", id, s)
		}
	}
	// The other chat was read before the timed-out one came back, and that one resumed with the same query.
	var after []string
	again := false
	for i, q := range src.queries[2:] {
		after = append(after, q.Chat)
		if q.Chat == timedOut && !again {
			again = true
			if q != timedOutQuery {
				t.Fatalf("retried %+v, timed out %+v", q, timedOutQuery)
			}
			if i == 0 || !slices.ContainsFunc(src.queries[2:2+i], func(x history.HistoryQuery) bool { return x.Chat != timedOut }) {
				t.Fatalf("no other chat ran before the retry: %v", after)
			}
		}
	}
	if !again {
		t.Fatalf("never retried: %v", src.calls)
	}
}

// A chat that keeps timing out ends deferred (stalled) after the retry budget, the rest finish, and
// kb_history_resume with requeue_deferred releases it from the same place.
func TestHistoryTimeoutStallsToDeferredAndRequeues(t *testing.T) {
	src := twoChatSource("a", "b")
	src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat == "a" {
			return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "read_timeout"}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if stop, stopped := readStop(ht.e); stopped {
		t.Fatalf("stopped: %+v", stop)
	}
	a := ht.state("a")
	if a.State != history.HistoryDeferred || !strings.HasPrefix(a.LastError, "stalled:read_timeout") {
		t.Fatalf("a %+v", a)
	}
	if got := ht.kept("b"); !slices.Equal(got, span(0, 59)) {
		t.Fatalf("b kept %v", got)
	}
	p, _, err := ht.e.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	n, err := requeueDeferredChats(ht.e, testSource, p, ht.e.Selection(), ht.clock.Now())
	if err != nil || n != 1 {
		t.Fatalf("requeue %d %v", n, err)
	}
	src.mu.Lock()
	src.hook = nil
	src.mu.Unlock()
	ht.run()
	if got := ht.kept("a"); !slices.Equal(got, span(0, 59)) {
		t.Fatalf("a kept %v after requeue", got)
	}
}

// Chats listed in run_last get their turn only once no other chat is ready: every page of the other chats comes
// first. The plan, the selection and the checkpoints are untouched.
func TestHistoryRunLastChatsAfterTheRest(t *testing.T) {
	for _, tc := range []struct {
		name string
		last []string
	}{{"by id", []string{"big"}}, {"by suffix", []string{" 7000001 "}}} {
		t.Run(tc.name, func(t *testing.T) {
			ids := []string{"big", "a", "b"}
			if tc.name == "by suffix" {
				ids[0] = "src-7000001"
			}
			src := twoChatSource(ids...)
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].RunLast = tc.last
			ht.plan(true, nil)
			ht.run()
			firstBig, lastOther := -1, -1
			for i, q := range src.queries {
				switch {
				case q.Chat == ids[0] && firstBig < 0:
					firstBig = i
				case q.Chat != ids[0]:
					lastOther = i
				}
			}
			if firstBig < 0 || lastOther < 0 || firstBig < lastOther {
				t.Fatalf("order %v", src.calls)
			}
			for _, id := range ids {
				if got := ht.kept(id); !slices.Equal(got, span(0, 59)) {
					t.Fatalf("chat %s kept %v", id, got)
				}
			}
		})
	}
	// Without run_last the same chats share the rotation.
	src := twoChatSource("big", "a", "b")
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	firstBig, lastOther := -1, -1
	for i, q := range src.queries {
		switch {
		case q.Chat == "big" && firstBig < 0:
			firstBig = i
		case q.Chat != "big":
			lastOther = i
		}
	}
	if firstBig > lastOther {
		t.Fatalf("control already ran big last: %v", src.calls)
	}
}

// A run_last chat still runs while the others only wait out a retry: the import does not idle.
func TestHistoryRunLastDoesNotIdle(t *testing.T) {
	now := time.Now()
	work := []historyWork{
		{chat: planChat{ID: "a"}, retryAt: now.Add(time.Hour)},
		{chat: planChat{ID: "big"}},
		{chat: planChat{ID: "b"}},
	}
	last := func(w historyWork) bool { return runsLast([]string{"big"}, w) }
	if i, d := nextHistoryWork(work, 0, now, last); i != 2 || d != 0 {
		t.Fatalf("picked %d %v, want b", i, d)
	}
	work[2].retryAt = now.Add(time.Hour)
	if i, d := nextHistoryWork(work, 0, now, last); i != 1 || d != 0 {
		t.Fatalf("picked %d %v, want big", i, d)
	}
	work[1].retryAt = now.Add(time.Minute)
	if i, d := nextHistoryWork(work, 0, now, last); d != time.Minute {
		t.Fatalf("picked %d %v, want a one-minute wait", i, d)
	}
}

// A window that reaches the start of the conversation says where it began: when its first position is gone (deleted
// or recalled), the start probe (one page around position 0) is no longer sent, and the years before the chat are
// still dropped.
func TestHistoryWindowAtStartSkipsTheStartProbe(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	const n = 1150
	start := now.Add(-8 * 24 * time.Hour)
	msgs := historyConv("g", n, start, 10*time.Minute, 20, 900)
	src := positionalSource("g", msgs, 20, 900)
	src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool { return m.Position == "0" })
		return p
	}
	ht := newHistoryTest(t, src)
	ht.clock.t = now
	ht.plan(true, nil)
	ht.run()
	probes := 0
	for _, q := range src.queries {
		if q.Around == "0" {
			probes++
		}
	}
	st := ht.state("g")
	if probes != 0 {
		t.Fatalf("%d start probes: %+v", probes, src.queries)
	}
	if st.State != history.HistoryDone || !st.Positions.Start.Equal(msgs[1].At) || len(st.Positions.Fallback) != 0 {
		t.Fatalf("state %+v %+v", st, st.Positions)
	}
	if got := ht.kept("g"); !slices.Equal(got, append(span(1, 70), span(850, 950)...)) {
		t.Fatalf("kept %v", got)
	}
}
