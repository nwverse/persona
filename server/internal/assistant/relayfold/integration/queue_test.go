package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
)

// What becomes of the head of a queue when nobody knows whether it arrived, and when its removal is not saved.

// leaves has msgs waiting for conversation side, as a manager before this one saved them.
func (r *rig) leaves(msgs ...relay.Message) {
	r.t.Helper()
	r.seed(relayKey, map[string]any{"queue": map[string][]relay.Message{"side": msgs}})
}

// line is what waits for side.
func (r *rig) line() (queue []relay.Message) {
	r.t.Helper()
	raw, err := json.Marshal(r.queued("side"))
	if err == nil {
		err = json.Unmarshal(raw, &queue)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return queue
}

// rewrite changes that as another manager does that writes meanwhile.
func (r *rig) rewrite(change func(queue []relay.Message) []relay.Message) {
	r.t.Helper()
	var doc map[string]any
	if _, err := r.pg.Setting(context.Background(), relayKey, &doc); err != nil {
		r.t.Fatal(err)
	}
	doc["queue"] = map[string]any{"side": change(r.line())}
	r.seed(relayKey, doc)
}

func (r *rig) want(when string, asked, waiting int) {
	r.t.Helper()
	if a, w := len(r.node.asks()), len(r.line()); a != asked || w != waiting {
		r.t.Fatalf("%s: sent %d time(s) and %d waiting, want %d and %d", when, a, w, asked, waiting)
	}
}

// lost has the node take every message and its answer not come back.
func (r *rig) lost() { r.node.onTaken = func(string, string) error { return context.DeadlineExceeded } }

// never has the node not get a message, which nobody hears either.
func (r *rig) never(does func(to, text string)) {
	r.node.onSend = func(to, text string) bool {
		if does != nil {
			does(to, text)
		}
		return false
	}
}

func fromPlanning(text string) relay.Message {
	return relay.Message{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: text, At: time.Now().UTC()}
}

// Every try of a queued message goes under one once_id (the node sends an id once), another message under its own.
func TestRelayTriesShareOneMessageID(t *testing.T) {
	r := newRig(t)
	second := fromPlanning("second")
	second.From = "conv3" // those of one sender go in turn
	r.leaves(fromPlanning("first"), second)
	r.never(nil)
	r.start()
	r.recover("side", 5*time.Minute)
	ids := map[string][]string{}
	for _, a := range r.node.asks() {
		for _, name := range []string{"first", "second"} {
			if strings.Contains(a.text, name) {
				ids[name] = append(ids[name], a.once)
			}
		}
	}
	for _, name := range []string{"first", "second"} {
		if list := ids[name]; len(list) < 2 || list[0] == "" || len(slices.Compact(slices.Clone(list))) != 1 {
			t.Fatalf("the tries of %s went under %q, want one id each time", name, list)
		}
	}
	if ids["first"][0] == ids["second"][0] {
		t.Fatal("two messages share an id")
	}
}

// The node took the message and wrote it, but answered after the manager stopped waiting: the message is in the
// conversation, on an older page of it by now, so it is taken as delivered and never sent again.
func TestRelayInDoubtButInTheConversationIsNotSentAgain(t *testing.T) {
	r := newRig(t)
	r.leaves(fromPlanning("please register the lanes"))
	r.node.page = 1
	r.node.onTaken = func(to, _ string) error {
		r.node.set(func() { r.node.line(to, "something else", r.clock.Now()) })
		return context.DeadlineExceeded
	}
	r.start()
	r.pass(0)
	r.pass(relay.LookGap + time.Second)
	r.want("found in the conversation", 1, 0)
}

// A try in doubt whose line is not there stays queued, and the message behind it is not held up: it goes next. The
// doubtful one is tried again under its id once it was looked for often enough.
func TestRelayInDoubtNotFoundStaysQueuedWithoutBlocking(t *testing.T) {
	r := newRig(t)
	second := fromPlanning("second")
	second.From, second.At = "conv3", second.At.Add(time.Second)
	r.leaves(fromPlanning("first"), second)
	r.never(nil)
	r.start()
	r.pass(0)
	if q := r.line(); len(q) != 2 || q[0].TriedAt.IsZero() {
		t.Fatalf("after a try in doubt: %+v", q)
	}
	r.node.set(func() { r.node.onSend = nil })
	r.recover("side", 5*time.Minute)
	asks := r.node.asks()
	if len(asks) != 3 || !strings.Contains(asks[1].text, "second") || asks[0].once != asks[2].once || asks[0].once == asks[1].once {
		t.Fatalf("sent %+v, want first, second, then first again under its id", asks)
	}
	r.want("in the end", 3, 0)
}

// relayIDs are the ids in the lines hubs write: one without is known by its words, as those of an older hub are.
var relayIDs = regexp.MustCompile(`,?"relay_id":"[^"]*"`)

// Only the very message settles a try in doubt: not an older line with its words, nor another conversation's, nor a line
// of the same sender that differs in its context alone.
func TestRelayInDoubtOtherLinesAreNotIt(t *testing.T) {
	const only = `<persona-context kind="context">The only content.</persona-context>`
	for _, tc := range []struct {
		name, text string
		line       func(text string) string
		age        time.Duration
	}{
		{"older line with the same words", "please register the lanes", func(text string) string { return text }, 10 * time.Minute},
		{"same words from another conversation", "please register the lanes", func(text string) string {
			return strings.NewReplacer("conv2", "conv9", "Planning", "Other").Replace(text)
		}, 0},
		{"another context", only, func(text string) string { return strings.ReplaceAll(text, "The only content", "An unrelated message") }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.leaves(fromPlanning(tc.text))
			var sent atomic.Pointer[string]
			r.never(func(to, text string) {
				sent.Store(&text)
				r.node.set(func() { r.node.line(to, relayIDs.ReplaceAllString(tc.line(text), ""), r.clock.Now().Add(-tc.age)) })
			})
			r.start()
			r.pass(0)
			r.pass(relay.LookGap + time.Second)
			r.want("with a line that is not it", 1, 1)
			r.node.set(func() { r.node.line("side", *sent.Load(), r.clock.Now()) })
			r.pass(relay.LookGap + time.Second)
			r.want("with its own", 1, 0)
		})
	}
}

// A line that shows only after the look settles the try all the same: the next drain looks first, since a node that was
// restarted meanwhile knows no once_id any more. The next manager does so too, and not ahead of its time.
func TestRelayInDoubtLooksAgainBeforeSendingAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restart bool
		away    time.Duration
	}{{name: "same manager"}, {"next manager", true, 0}, {"next manager, receipt expired", true, receiptKept + time.Minute}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.leaves(fromPlanning("please register the lanes"))
			r.lost()
			r.node.lag = 5 * time.Second
			r.start()
			r.pass(0)
			before := r.line()
			if len(before) != 1 || before[0].TriedAt.IsZero() || before[0].Looks != 1 || before[0].LookAfter.IsZero() {
				t.Fatalf("the try and the time of the next look are not saved: %+v", before)
			}
			r.node.restart()
			if tc.restart {
				r.p.kill()
				r.clock.Advance(tc.away)
				r.start()
			}
			if tc.away == 0 {
				r.pass(0)
				if q := r.line(); len(q) != 1 || q[0] != before[0] {
					t.Fatalf("changed before its look was due: %+v, was %+v", q, before)
				}
			}
			r.pass(relay.LookGap + time.Second)
			r.want("once the line shows", 1, 0)
		})
	}
}

// A manager that stops in the middle of a send had saved that it tries.
func TestRelayAttemptIsSavedBeforeSend(t *testing.T) {
	r := newRig(t)
	r.leaves(fromPlanning("check the schedule"))
	var atSend []relay.Message
	r.node.onSend = func(string, string) bool { atSend = r.line(); return true }
	r.cutOnce()
	r.start()
	r.pass(0)
	r.waitFor("the manager to stop during the send", r.p.dead.Load)
	if len(atSend) != 1 || atSend[0].TriedAt.IsZero() || atSend[0].Looks != 0 {
		t.Fatalf("sent with nothing saved of the try: %+v", atSend)
	}
	r.node.restart()
	r.start()
	r.recover("side", time.Minute)
	r.want("after the stop", 1, 0)
}

func TestRelayUnsavedAttemptDoesNotSend(t *testing.T) {
	r := newRig(t)
	r.leaves(relay.Message{Tool: relay.SuperviseTool, Text: "review the schedule", At: time.Now().UTC()})
	p := r.start()
	p.onSave(func(key string, _ any) string {
		if isRelay(key) {
			return saveRefused
		}
		return ""
	})
	r.pass(0)
	r.want("while nothing can be saved", 0, 1)
	p.onSave(func(string, any) string { return "" })
	r.recover("side", time.Minute)
	r.want("once it can", 1, 0)
}

// A transcript that cannot be read says nothing: neither is it read ahead of time, nor does it count as a miss.
func TestRelayFailedReadWaitsForLateTranscript(t *testing.T) {
	r := newRig(t)
	r.leaves(fromPlanning("check the schedule"))
	r.lost()
	r.node.unread, r.node.lag = true, 25*time.Second
	r.start()
	r.pass(0)
	reads := r.node.reads
	r.pass(0) // an early list
	if reads == 0 || r.node.reads != reads {
		t.Fatalf("read %d times, and again before the look was due: %d", reads, r.node.reads)
	}
	r.node.set(func() { r.node.unread = false })
	for range 2 {
		r.pass(relay.LookGap + time.Second) // readable, and the line is not there yet
		r.want("before the line shows", 1, 1)
	}
	r.pass(relay.LookGap + time.Second)
	r.want("once it does", 1, 0)
}

func TestRelayRetriesAfterBoundedUnreadableTranscript(t *testing.T) {
	r := newRig(t)
	r.leaves(relay.Message{Tool: relay.SuperviseTool, Text: "review the schedule", At: time.Now().UTC()})
	r.never(func(string, string) { r.node.set(func() { r.node.onSend = nil }) })
	r.node.unread = true
	r.start()
	r.pass(0)
	for i := 1; i < 2*relay.LookLimit; i++ {
		r.want(fmt.Sprintf("after %d looks", i), 1, 1)
		if i == relay.LookLimit {
			r.node.set(func() { r.node.unread = false }) // now each is a miss
		}
		r.pass(relay.LookGap + time.Second)
	}
	r.recover("side", time.Minute)
	r.want("after as many misses", 2, 0)
	if asks := r.node.asks(); asks[0].once == "" || asks[0].once != asks[1].once {
		t.Fatalf("sent as %+v, want one id", asks)
	}
}

// Every answer is lost: each message is sent once and leaves once, with a bounded number of writes and reads. The first
// one carries the owner's words, which a comparison of pointers would never find again in the stored queue.
func TestRelayCASQuotedHeadRetiresAndTenMessageReplay(t *testing.T) {
	r := newRig(t)
	msgs := make([]relay.Message, 10)
	for i := range msgs {
		msgs[i] = relay.Message{From: fmt.Sprintf("source-%d", i), Tool: "conversation_send", Text: fmt.Sprintf("synthetic report %d.", i), At: time.Now().UTC().Add(time.Duration(i) * time.Millisecond)}
	}
	msgs[0].Quote = &quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: "synthetic owner request", At: msgs[0].At}}
	msgs[3].Tool, msgs[3].State = relay.NoticeTool, "failed"
	r.leaves(msgs...)
	r.lost()
	var writes atomic.Int64
	r.hook = func(key string, _ any) string {
		if isRelay(key) {
			writes.Add(1)
		}
		return ""
	}
	r.start()
	r.recover("side", 5*time.Minute)
	r.want("in the end", 10, 0)
	for i := range msgs {
		if n := r.node.arrived("side", fmt.Sprintf("synthetic report %d.", i)); n != 1 {
			t.Errorf("message %d arrived %d times", i, n)
		}
	}
	if writes.Load() > 100 || r.node.reads > 40 {
		t.Fatalf("%d writes and %d transcript reads", writes.Load(), r.node.reads)
	}
}

// The message arrived, and its removal is not saved, or is and nobody hears so.
func TestRelayCASRetirementSaveFailureRecoversWithoutResend(t *testing.T) {
	for _, how := range []string{saveRefused, saveUnheard} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			msg := fromPlanning("synthetic report")
			msg.Quote = &quoteverify.Request{}
			r.leaves(msg)
			r.lost()
			var failed atomic.Bool
			r.hook = func(key string, value any) string {
				raw, _ := json.Marshal(value)
				if isRelay(key) && r.node.arrived("side", "synthetic report") > 0 && !strings.Contains(string(raw), "synthetic report") && failed.CompareAndSwap(false, true) {
					return how
				}
				return ""
			}
			r.start()
			r.pass(0)
			if want := map[string]int{saveRefused: 1}[how]; !failed.Load() || len(r.line()) != want {
				t.Fatalf("the save failed %v, %d waiting, want %d", failed.Load(), len(r.line()), want)
			}
			r.recover("side", time.Minute)
			r.want("in the end", 1, 0)
		})
	}
}

// While the message is on its way another manager gives its place to one that says something else. That one stays, and is
// not sent in the same breath.
func TestRelayCASConflictPreservesChangedGeneration(t *testing.T) {
	r := newRig(t)
	msg := fromPlanning("report")
	msg.OnceID, msg.Quote = "stable-delivery", &quoteverify.Request{}
	r.leaves(msg)
	r.node.onTaken = func(string, string) error {
		r.rewrite(func(queue []relay.Message) []relay.Message {
			queue[0].Quote = &quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: "changed by a competing writer"}}
			return queue
		})
		r.node.set(func() { r.node.asked = append(r.node.asked, ask{}) }) // what follows is asked after this mark
		return nil
	}
	r.start()
	r.pass(0)
	if q := r.line(); len(q) != 1 || q[0].Quote == nil || q[0].Quote.Text != "changed by a competing writer" {
		t.Fatalf("the newer message left with the old one: %+v", q)
	}
	if n := len(r.node.asks()); n != 2 {
		t.Fatalf("the newer message was sent at once: %+v", r.node.asks())
	}
}

// Another manager puts a supervision message, withdrawn by now, before a quoted head that is on its way, with eight
// reports behind. Nothing is sent twice, and what was withdrawn is not sent.
func TestRelayCASPreemptedTenMessageReplay(t *testing.T) {
	r := newRig(t)
	msgs := make([]relay.Message, 9)
	for i := range msgs {
		msgs[i] = relay.Message{From: fmt.Sprintf("source-%d", i), Tool: "conversation_send", Text: fmt.Sprintf("synthetic report %d", i), At: time.Now().UTC().Add(time.Duration(i) * time.Millisecond)}
	}
	msgs[0].Quote = &quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: "synthetic request", At: msgs[0].At}}
	r.leaves(msgs...)
	var once atomic.Bool
	r.node.onTaken = func(string, string) error {
		if once.CompareAndSwap(false, true) {
			r.rewrite(func(queue []relay.Message) []relay.Message {
				return append([]relay.Message{{From: relay.SuperviseTool, Tool: relay.SuperviseTool, Text: "withdrawn review", At: time.Now().UTC(), Withdrawn: true,
					Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{})}}, queue...)
			})
		}
		return context.DeadlineExceeded
	}
	r.start()
	r.recover("side", 5*time.Minute)
	r.want("in the end", 9, 0)
	seen := map[string]bool{}
	for _, a := range r.node.asks() {
		if seen[a.once] || strings.Contains(a.text, "withdrawn review") {
			t.Fatalf("sent again, or though it was withdrawn: %+v", a)
		}
		seen[a.once] = true
	}
}
