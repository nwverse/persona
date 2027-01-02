package undelivered

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// The contract's own numbers (docs/assistant/assistant.md "Messages that could not go in"), not read from the code.
var (
	wakeModelWaits = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
	wakeModelLook  = 3 * time.Minute
	wakeModelTick  = 15 * time.Second
	wakeModelFloor = 100 * time.Millisecond
)

type wakeOutcome string

const (
	wakeOK       wakeOutcome = "delivered"
	wakeAgain    wakeOutcome = "refused as waking"
	wakeBusy     wakeOutcome = "refused as at work"
	wakeNoStart  wakeOutcome = "could not start"
	wakeDoubt    wakeOutcome = "no answer"
	wakeCanceled wakeOutcome = "manager stopped"
)

func (o wakeOutcome) err() error {
	refused := func(code, data string) error { return &rpc.Error{Code: code, Data: json.RawMessage(data)} }
	switch o {
	case wakeAgain:
		return refused(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"waking"}`)
	case wakeBusy:
		return refused(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"turn"}`)
	case wakeNoStart:
		return refused("start_failed", `{"delivered":"none"}`)
	case wakeDoubt:
		return context.DeadlineExceeded
	}
	return nil
}

// wakeTry is one send of a kept message that reached the node.
type wakeTry struct {
	start, end time.Duration
	outcome    wakeOutcome // empty while it runs
	deaf       bool        // it ends in its own time also when the manager stops
}

type wakeMessage struct {
	id, session string
	waking      bool // refused first as waking
	refusals    int  // before it was kept: none for one kept behind others, which was never tried
	code        string
	reason      assistantwire.BusyReason
	kept        time.Duration
	script      []wakeTry // what each try does: how long it takes (end) and how it ends; the last one settles it
	tries       []wakeTry // what reached the node
}

// settled is when m stopped holding up the ones behind it: it went in, or the look for a try in doubt ended.
func (m *wakeMessage) settled() (time.Duration, bool) {
	if len(m.tries) == 0 {
		return 0, false
	}
	switch last := m.tries[len(m.tries)-1]; last.outcome {
	case wakeOK:
		return last.end, true
	case wakeDoubt:
		return last.end + wakeModelLook, true
	}
	return 0, false
}

// showsWaking is whether the row says that m wakes its conversation: as its last answer said, and not once in doubt.
func (m *wakeMessage) showsWaking() bool {
	waking := m.waking
	for _, try := range m.tries {
		if try.outcome != "" {
			waking = try.outcome == wakeAgain
		}
	}
	return waking
}

// wakeHost counts the passes, which overlap: each ends with one ReapSupervisorSettles.
type wakeHost struct {
	*fakeHost
	passes atomic.Int64
}

func (h *wakeHost) ReapSupervisorSettles(time.Time) { h.passes.Add(1) }

// wakeFailure is a broken property, carried out of the case's virtual clock.
type wakeFailure string

func failWake(format string, args ...any) { panic(wakeFailure(fmt.Sprintf(format, args...))) }

type wakeEvent struct {
	at      time.Duration
	kind    string // keep, repeat, wake, look, stop
	message *wakeMessage
	session string
}

// The wake scheduler as a state machine, run by the real Loop: messages kept as waking, at work or behind others, in
// several conversations, whose sends overlap, are refused, get no answer or go in, while more wakes, repeats of a keep
// and the manager's stop come at any moment. The trace of what reached the node is checked against the contract above.
// TestWakingConversationGetsItsMessageAtOnce and its neighbors in waking_test.go are the minimized cases.
func TestWakeSchedulingProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// A virtual clock for each case: rapid counts its own time by the real one, and ends early, without a word,
		// after a day of the other.
		var failed any
		synctest.Test(t, func(t *testing.T) {
			defer func() { failed = recover() }()
			checkWakeSchedule(t, rt)
		})
		// Each kind of end leaves from a line of its own, by which rapid tells them apart when it shrinks a case.
		if broken, ok := failed.(wakeFailure); ok {
			rt.Fatal(string(broken))
		}
		if failed != nil {
			panic(failed)
		}
	})
}

func drawWakeSchedule(rt *rapid.T) (queues [][]*wakeMessage, events []wakeEvent) {
	// Each event has microseconds of its own and all else is a multiple of 50 ms, so that no two causes fall together
	// and every check has one right answer.
	moment := func(label string) time.Duration {
		grid := time.Duration(rapid.IntRange(0, 800).Draw(rt, label)) * 50 * time.Millisecond
		return grid + time.Duration(len(events)+1)*time.Microsecond
	}
	failures := []wakeOutcome{wakeAgain, wakeBusy, wakeNoStart}
	for i := range rapid.IntRange(1, 4).Draw(rt, "conversations") {
		session := fmt.Sprintf("conv%d", i)
		var queue []*wakeMessage
		for j := range rapid.IntRange(1, 3).Draw(rt, "messages") {
			m := &wakeMessage{id: fmt.Sprintf("m%d-%d", i, j), session: session, code: assistantwire.CodeConversationBusy, refusals: 1}
			switch rapid.SampledFrom([]string{"waking", "waking", "busy", "behind"}).Draw(rt, "kept as") {
			case "waking":
				m.waking, m.reason = true, assistantwire.BusyReasonWaking
			case "busy":
				m.reason = assistantwire.BusyReasonTurn
			case "behind":
				m.code, m.refusals = assistantwire.CodeUndeliveredAhead, 0
			}
			for range rapid.IntRange(0, 3).Draw(rt, "failures") {
				m.script = append(m.script, wakeTry{outcome: rapid.SampledFrom(failures).Draw(rt, "failure")})
			}
			m.script = append(m.script, wakeTry{outcome: rapid.SampledFrom([]wakeOutcome{wakeOK, wakeOK, wakeOK, wakeDoubt}).Draw(rt, "ends")})
			for k := range m.script {
				// From an immediate answer to a start slower than the first retry of another conversation.
				m.script[k].end = time.Duration(rapid.IntRange(1, 900).Draw(rt, "takes")) * 50 * time.Millisecond
				m.script[k].deaf = rapid.Bool().Draw(rt, "deaf")
			}
			events = append(events, wakeEvent{at: moment("kept at"), kind: "keep", message: m, session: session})
			queue = append(queue, m)
		}
		queues = append(queues, queue)
	}
	all := slices.Concat(queues...)
	for range rapid.IntRange(0, 12).Draw(rt, "other events") {
		m := rapid.SampledFrom(all).Draw(rt, "on")
		events = append(events, wakeEvent{at: moment("at"), message: m, session: m.session,
			kind: rapid.SampledFrom([]string{"repeat", "wake", "look", "look"}).Draw(rt, "event")})
	}
	if rapid.IntRange(0, 2).Draw(rt, "stops") == 0 {
		events = append(events, wakeEvent{at: moment("stop at"), kind: "stop"})
	}
	slices.SortFunc(events, func(a, b wakeEvent) int { return int(a.at - b.at) })
	// A conversation's order is the order in which its messages were kept.
	for i := range queues {
		queues[i] = nil
		for _, e := range events {
			if e.kind == "keep" && e.session == fmt.Sprintf("conv%d", i) {
				queues[i] = append(queues[i], e.message)
			}
		}
	}
	return queues, events
}

func checkWakeSchedule(t *testing.T, rt *rapid.T) {
	queues, events := drawWakeSchedule(rt)
	_, base := newBook(t)
	h := &wakeHost{fakeHost: base}
	c := New(h, h.mu)
	began := time.Now()
	since := func() time.Duration { return time.Since(began) }

	var mu sync.Mutex
	byID := map[string]*wakeMessage{}
	for _, m := range slices.Concat(queues...) {
		byID[m.id] = m
	}
	running := map[string]string{}
	var broken []string // what the node saw that must never happen
	h.HandleCalls(func(ctx context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		m := byID[params.(map[string]any)["client_msg_id"].(string)]
		if other := running[m.session]; other != "" {
			broken = append(broken, fmt.Sprintf("%s and %s are sent to %s together", other, m.id, m.session))
		}
		n := len(m.tries)
		m.tries = append(m.tries, wakeTry{start: since()})
		if n >= len(m.script) {
			broken = append(broken, m.id+" is sent again after "+string(m.script[len(m.script)-1].outcome))
			mu.Unlock()
			return nil, nil
		}
		running[m.session] = m.id
		mu.Unlock()
		outcome, stop := m.script[n].outcome, ctx.Done()
		if m.script[n].deaf {
			stop = nil
		}
		err := outcome.err()
		select {
		case <-time.After(m.script[n].end):
		case <-stop:
			outcome, err = wakeCanceled, ctx.Err()
		}
		mu.Lock()
		defer mu.Unlock()
		delete(running, m.session)
		m.tries[n].end, m.tries[n].outcome = since(), outcome
		return nil, err
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); c.Loop(ctx) }()
	defer func() { cancel(); <-done }()

	wakes := map[string][]time.Duration{}
	signals := 0
	stopped := time.Duration(-1)
	kept := map[string]bool{}
	// look compares the rows with the tries that have ended so far.
	look := func() {
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		views, ok := c.Views(t.Context())
		if !ok {
			failWake("the kept messages could not be read")
		}
		for _, queue := range queues {
			var want []*wakeMessage
			for _, m := range queue {
				if kept[m.id] && (len(m.tries) == 0 || m.tries[len(m.tries)-1].outcome != wakeOK) {
					want = append(want, m)
				}
			}
			rows := views[queue[0].session]
			if len(rows) != len(want) {
				failWake("at %v %s shows %d messages, want %d", since(), queue[0].session, len(rows), len(want))
			}
			for i, m := range want {
				row := rows[i].Shown()
				if row.ID != m.id {
					failWake("at %v place %d of %s is %s, want %s", since(), i, m.session, row.ID, m.id)
				}
				if got := row.Blocker == proto.UndeliveredBlockerWaking; got != m.showsWaking() {
					failWake("at %v %s has blocker %q, want waking: %v", since(), m.id, row.Blocker, m.showsWaking())
				}
				if m.showsWaking() && (!row.Queued || row.State != proto.UndeliveredWaiting || row.Error != i18n.T(i18n.En, "assistant-undelivered.waking")) {
					failWake("at %v %s wakes its conversation but shows %+v", since(), m.id, row)
				}
			}
		}
	}
	for _, e := range events {
		<-time.After(e.at - since())
		synctest.Wait()
		switch e.kind {
		case "keep", "repeat":
			mu.Lock()
			ended, _ := e.message.settled()
			went := len(e.message.tries) > 0 && ended > 0
			mu.Unlock()
			if e.kind == "repeat" && (!kept[e.message.id] || went) {
				continue // the hub repeats a keep only while it has no answer
			}
			if e.kind == "keep" {
				mu.Lock()
				e.message.kept = since()
				mu.Unlock()
				kept[e.message.id] = true
			}
			if _, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
				MachineID: "server", SessionID: e.session, Human: true, Lang: "en", Code: e.message.code, Reason: e.message.reason,
				Params: map[string]any{"text": e.message.id, "client_msg_id": e.message.id},
			}); err != nil {
				failWake("%v", err)
			}
			signals++
		case "wake":
			wakes[e.session] = append(wakes[e.session], since())
			signals++
			c.WakeFor("server", e.session)
		case "look":
			look()
		case "stop":
			stopped = since()
			cancel()
			// What is woken while the running sends end starts nothing.
			for _, queue := range queues {
				synctest.Wait()
				c.WakeFor("server", queue[0].session)
			}
			<-done
			mu.Lock()
			last := stopped
			for _, m := range byID {
				for _, try := range m.tries {
					last = max(last, try.end)
				}
			}
			mu.Unlock()
			if since() != last {
				failWake("the loop ended %v after the manager stopped and %v after the last send", since()-stopped, since()-last)
			}
		}
		if stopped >= 0 {
			break
		}
	}
	if stopped < 0 {
		// Every try, wait and look of the longest queue, one after the other, and then some idle ticks.
		<-time.After(time.Hour)
		look()
	} else {
		// What is due after the stop starts nothing either.
		<-time.After(10 * time.Minute)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(broken) > 0 {
		failWake("%v", broken)
	}
	checkWakeTrace(queues, wakes, kept, stopped)
	checkWakePasses(int(h.passes.Load()), queues, signals, since())
}

// checkWakeTrace checks when each try began: never before it may, in order, and not later than it has to.
func checkWakeTrace(queues [][]*wakeMessage, wakes map[string][]time.Duration, kept map[string]bool, stopped time.Duration) {
	var busy []wakeTry // when any conversation was being sent to
	for _, m := range slices.Concat(queues...) {
		busy = append(busy, m.tries...)
	}
	slices.SortFunc(busy, func(a, b wakeTry) int { return int(a.start - b.start) })
	for _, queue := range queues {
		for i, m := range queue {
			if !kept[m.id] {
				continue
			}
			if stopped < 0 && len(m.tries) != len(m.script) {
				failWake("%s was tried %d times, want %d: %+v", m.id, len(m.tries), len(m.script), m.tries)
			}
			for n, try := range m.tries {
				if stopped >= 0 && try.start >= stopped {
					failWake("%s is sent at %v, after the manager stopped at %v", m.id, try.start, stopped)
				}
				from, due, atOnce := m.kept, m.kept, true
				if n > 0 {
					from = m.tries[n-1].end
				}
				if refusals := m.refusals + n; n > 0 || refusals > 0 && !m.waking {
					due, atOnce = from+wakeModelWaits[min(refusals, len(wakeModelWaits))-1], false
				}
				if n == 0 && i > 0 {
					before, ok := queue[i-1].settled()
					if !ok || before > try.start {
						failWake("%s is sent at %v before %s is settled: %+v", m.id, try.start, queue[i-1].id, queue[i-1].tries)
					}
					if before > m.kept { // it waited behind the other and goes as soon as that one is settled
						from, due, atOnce = before, before, queue[i-1].tries[len(queue[i-1].tries)-1].outcome == wakeOK
					}
				}
				for _, at := range wakes[m.session] {
					if at > from && at < due {
						due, atOnce = at, true
					}
				}
				if try.start < due {
					failWake("try %d of %s began at %v, %v too early", n+1, m.id, try.start, due-try.start)
				}
				if atOnce && try.start != due {
					failWake("try %d of %s began %v after it was woken at %v", n+1, m.id, try.start-due, due)
				}
				// A retry that came due while others were sent to may wait for them, and then for one shortest wait.
				idle := due
				for _, other := range busy {
					if other.start <= idle && other.end > idle {
						idle = other.end
					}
				}
				if try.start > idle+wakeModelFloor {
					failWake("try %d of %s was due at %v with nothing under way after %v, but began at %v", n+1, m.id, due, idle, try.start)
				}
			}
		}
	}
}

// checkWakePasses allows a pass per signal and one look after it, per deadline and per idle tick: more is a spin.
func checkWakePasses(passes int, queues [][]*wakeMessage, signals int, ran time.Duration) {
	deadlines := 0
	for _, m := range slices.Concat(queues...) {
		deadlines++
		for _, try := range m.tries {
			deadlines++
			if try.outcome == wakeDoubt {
				deadlines += 4 // the looks
			}
		}
	}
	if most := 1 + 2*signals + 2*deadlines + int(ran/wakeModelTick); passes > most {
		failWake("%d passes in %v, want at most %d for %d signals and %d deadlines", passes, ran, most, signals, deadlines)
	}
}
