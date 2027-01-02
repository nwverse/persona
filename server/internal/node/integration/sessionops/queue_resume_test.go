package sessionops_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexLine is an assistant conversation on a fake Codex whose threads run their queues as the real one's do.
type codexLine struct {
	*codexSegment

	mu      sync.Mutex
	threads map[string]*codexapptest.Thread
	runs    map[string]*cliRun // the process that has the thread
}

// startCodexLine's conversation has a turn that runs.
func startCodexLine(t *testing.T) *codexLine {
	t.Helper()
	l := &codexLine{codexSegment: startCodexSegment(t), runs: map[string]*cliRun{},
		threads: map[string]*codexapptest.Thread{codexThread: codexapptest.NewThread("turn-1")}}
	l.runs[codexThread] = l.codex.last()
	l.codex.asks(l.answers)
	return l
}

func (l *codexLine) answers(run *cliRun, call codexCall) bool {
	var about struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(call.Params, &about)
	thread := l.thread(about.ThreadID)
	result, refused, told, known := thread.Answer(call.Method, call.Params)
	if !known {
		return true
	}
	l.mu.Lock()
	l.runs[about.ThreadID] = run
	l.mu.Unlock()
	if refused != nil {
		run.says(map[string]any{"id": call.ID, "error": map[string]any{"code": refused.Code, "message": refused.Message}})
	} else {
		run.says(map[string]any{"id": call.ID, "result": result})
	}
	l.hearsOf(about.ThreadID, told)
	return false
}

func (l *codexLine) thread(id string) *codexapptest.Thread {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.threads[id] == nil {
		l.threads[id] = codexapptest.NewThread("")
	}
	return l.threads[id]
}

func (l *codexLine) hearsOf(thread string, told []codexapptest.Told) {
	l.mu.Lock()
	run := l.runs[thread]
	l.mu.Unlock()
	for _, one := range told {
		params := maps.Clone(one.Params)
		params["threadId"] = thread
		run.says(map[string]any{"method": one.Method, "params": params})
	}
}

// says is the owner's message to the conversation, and the node's answer.
func (l *codexLine) says(id, text string, more map[string]any) reply {
	params := map[string]any{"text": text, "client_msg_id": "client-" + text, "origin_known": true}
	maps.Copy(params, more)
	return l.ask(send, id, params)
}

// settles waits until the node knows which turn of the conversation runs.
func (l *codexLine) settles(id string) {
	l.t.Helper()
	l.until("the node to know the turn of "+id, func() bool {
		turn, have := l.thread(id).Turn(), l.turnOf(id)
		return (have.Status == proto.StatusWorking) == (turn != "") && (turn == "" || have.TurnID == turn)
	})
}

func (l *codexLine) stops(id string) {
	l.t.Helper()
	l.must("session.interrupt", map[string]any{"session_id": id})
	l.settles(id)
}

func (l *codexLine) ends(id, status string) {
	l.t.Helper()
	l.hearsOf(id, l.thread(id).Ends(status))
	l.settles(id)
}

// runsOut lets every turn end well until none is left.
func (l *codexLine) runsOut(id string) {
	l.t.Helper()
	for l.thread(id).Turn() != "" {
		l.ends(id, "completed")
	}
}

// has fails the test unless the thread's turns took exactly these messages, each in a turn of its own unless a + joins
// them, and these wait, in Codex and as the clients see it.
func (l *codexLine) has(id string, took []string, waits ...string) {
	l.t.Helper()
	var have []string
	turn := ""
	for _, one := range l.thread(id).Took() {
		if words := firstLine(one.Words); one.Turn == turn {
			have[len(have)-1] += "+" + words
		} else {
			have, turn = append(have, words), one.Turn
		}
	}
	var left []string
	for _, one := range l.thread(id).Waiting() {
		left = append(left, firstLine(codexapptest.Words(one.Input)))
	}
	if !slices.Equal(have, took) || !slices.Equal(left, waits) {
		l.t.Fatalf("turns took %q and %q waits, want %q and %q", have, left, took, waits)
	}
	l.until("the queue "+strings.Join(waits, ", "), func() bool {
		row := l.row(id)
		return row.Capabilities != nil && !row.Capabilities.QueueUnverified && slices.Equal(row.Queued, waits)
	})
}

// firstLine is a message without the note on its pictures.
func firstLine(words string) string {
	line, _, _ := strings.Cut(words, "\n")
	return line
}

var waitsForTheTurn, joinsTheTurn = map[string]any{"steer": false}, map[string]any{"steer": true}

// A waits for a turn that the owner stops. B goes behind it and has the queue go on, whichever way the owner prefers to send
// follow-ups: no turn runs that B could join. C, sent while A runs, waits behind B unless its sender chose to join the turn.
// The apps do not say which while a message waits.
func TestCodexStoppedQueue(t *testing.T) {
	for name, c := range map[string]struct {
		b, c   map[string]any
		answer reply // to C
		took   []string
	}{
		"C waits":            {nil, waitsForTheTurn, queued, []string{"A", "B", "C"}},
		"C joins the turn":   {nil, joinsTheTurn, delivered, []string{"A+C", "B"}},
		"C does not say":     {nil, nil, queued, []string{"A", "B", "C"}},
		"both wait":          {waitsForTheTurn, waitsForTheTurn, queued, []string{"A", "B", "C"}},
		"steering preferred": {map[string]any{"interject_background": true}, joinsTheTurn, delivered, []string{"A+C", "B"}},
	} {
		t.Run(name, func(t *testing.T) {
			l := startCodexLine(t)
			read(t, l.says(l.id, "A", waitsForTheTurn), queued)
			l.has(l.id, nil, "A")
			l.stops(l.id)
			l.has(l.id, nil, "A")

			read(t, l.says(l.id, "B", c.b), queued)
			l.settles(l.id)
			l.has(l.id, []string{"A"}, "B")
			read(t, l.says(l.id, "C", c.c), c.answer)
			l.runsOut(l.id)
			l.has(l.id, c.took)

			// The queue is through: the next one has its turn at once.
			read(t, l.says(l.id, "D", nil), delivered)
			l.settles(l.id)
			l.has(l.id, append(c.took, "D"))
		})
	}
}

// A Stop holds the rest again, and a message that asks to go in at once, or Send now, does what it did before.
func TestCodexStoppedQueueKeepsTheOtherActions(t *testing.T) {
	l := startCodexLine(t)
	for _, text := range []string{"A1", "A2", "A3"} {
		read(t, l.says(l.id, text, waitsForTheTurn), queued)
	}
	l.stops(l.id)
	read(t, l.says(l.id, "B", nil), queued)
	l.settles(l.id)
	l.stops(l.id)
	l.has(l.id, []string{"A1"}, "A2", "A3", "B")

	l.until("the queue to be shown as it is", func() bool { return l.row(l.id).Capabilities.QueueRevision != "" })
	if have := l.ask(sendNow, l.id, map[string]any{"expected_queue_revision": l.row(l.id).Capabilities.QueueRevision}); have.code != "" {
		t.Fatalf("send now: %+v", have)
	}
	l.settles(l.id)
	l.stops(l.id)
	l.has(l.id, []string{"A1", "A2"}, "A3", "B")

	read(t, l.says(l.id, "X", joinsTheTurn), delivered)
	l.settles(l.id)
	l.has(l.id, []string{"A1", "A2", "X"}, "A3", "B")
	l.runsOut(l.id)
	l.has(l.id, []string{"A1", "A2", "X", "A3", "B"})
}

// The same words twice are two messages, one sent again under its id is one, and a picture goes with its message.
func TestCodexStoppedQueueKeepsEachMessageWhole(t *testing.T) {
	l := startCodexLine(t)
	picture := map[string]any{"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}}}
	read(t, l.says(l.id, "go on", map[string]any{"steer": false, "client_msg_id": "one", "images": picture["images"]}), queued)
	l.stops(l.id)
	for range 2 {
		read(t, l.says(l.id, "go on", map[string]any{"client_msg_id": "two"}), queued)
	}
	l.settles(l.id)
	read(t, l.says(l.id, "look", map[string]any{"steer": false, "images": picture["images"]}), queued)
	l.runsOut(l.id)
	l.has(l.id, []string{"go on", "go on", "look"})
	var pictures []int
	for _, one := range l.thread(l.id).Took() {
		pictures = append(pictures, strings.Count(fmt.Sprint(one.Input), "localImage"))
	}
	if !slices.Equal(pictures, []int{1, 0, 1}) {
		t.Errorf("the turns took %v pictures", pictures)
	}
}

// A stopped queue stays stopped over a restart of the node, whatever Persona sends, until the owner's next message.
func TestCodexStoppedQueueAfterARestart(t *testing.T) {
	l := startCodexLine(t)
	thread := threadAt(writeRollout(t, l.codexHome, codexThread, startAssistantDir()))
	l.codex.finds("thread/resume", thread)
	read(t, l.says(l.id, "A", waitsForTheTurn), queued)
	l.stops(l.id)
	l.restart(func(map[string]any) {})
	l.configure()

	for _, kind := range []string{proto.SourceSupervision, proto.SourceNotice, proto.SourceConversation} {
		have := l.says(l.id, "from "+kind, map[string]any{"message_source": map[string]any{"kind": kind}})
		if have.code != assistantwire.CodeConversationBusy || !strings.Contains(have.data, `"delivered":"none"`) {
			t.Fatalf("%s: %+v", kind, have)
		}
	}
	l.settles(l.id)
	l.has(l.id, nil, "A")
	read(t, l.says(l.id, "B", nil), queued)
	l.runsOut(l.id)
	l.has(l.id, []string{"A", "B"})
}

// Each conversation goes on with its own queue.
func TestCodexStoppedQueuesOfTwoConversations(t *testing.T) {
	l := startCodexLine(t)
	other := startAssistantReplyOf(t, l.call("assistant.send", map[string]any{"launcher": "codex", "cwd": startAssistantDir(), "text": "hello"})).SessionID
	if other == l.id {
		t.Fatal("one conversation")
	}
	l.settles(other)
	for _, id := range []string{l.id, other} {
		read(t, l.says(id, "A of "+id, waitsForTheTurn), queued)
		l.stops(id)
	}
	read(t, l.says(other, "B of "+other, nil), queued)
	l.settles(other)
	l.runsOut(other)
	l.has(other, []string{"hello", "A of " + other, "B of " + other})
	l.has(l.id, nil, "A of "+l.id)
}

// Messages of several clients, clicks and stops at once: each message goes in once, and behind what waited before them all.
func TestCodexStoppedQueueAtOnce(t *testing.T) {
	l := startCodexLine(t)
	read(t, l.says(l.id, "A", waitsForTheTurn), queued)
	l.stops(l.id)
	var all sync.WaitGroup
	for i := range 6 {
		all.Go(func() {
			if have := l.says(l.id, fmt.Sprintf("B%d", i), waitsForTheTurn); have.result != queued.result && have.result != delivered.result {
				t.Errorf("B%d: %+v", i, have)
			}
		})
		if i%3 == 0 {
			all.Go(func() { l.ask("session.interrupt", l.id, nil) })
			all.Go(func() {
				l.ask(sendNow, l.id, map[string]any{"expected_queue_revision": l.row(l.id).Capabilities.QueueRevision})
			})
		}
	}
	all.Wait()
	l.settles(l.id)
	l.runsOut(l.id)
	if len(l.thread(l.id).Waiting()) > 0 { // the last of them was a stop
		read(t, l.says(l.id, "last", nil), queued)
		l.settles(l.id)
		l.runsOut(l.id)
	}
	count, first := map[string]int{}, ""
	for _, one := range l.thread(l.id).Took() {
		count[one.Words]++
		if first == "" {
			first = one.Words
		}
	}
	for i := range 6 {
		if text := fmt.Sprintf("B%d", i); count[text] != 1 {
			t.Errorf("%s went in %d times", text, count[text])
		}
	}
	if first != "A" || count["A"] != 1 {
		t.Errorf("first went %s, and A %d times", first, count["A"])
	}
}
