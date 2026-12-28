//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What triage reads of a session (agents_triage.go triageRead, #8132): a turn once, and nothing that would start a
// stopped agent. An engine that lets idle agents go (Paseo) loads one to answer for its items, which relaunches its
// provider's process; with a triage model that kept failing, every retry read the turn again.

func triageCalls(f *fakeHub) []modelCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]modelCall(nil), f.triageAsked...)
}

func setTriageAnswer(f *fakeHub, answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.triage = answer
}

// Backfill retries failed triage after the turn is read, even across a to-do outage, without rereading its cached transcript.
func TestTriageRetryReadsTheTurnOnce(t *testing.T) {
	f, st := newFakeHub(), &restoredTodoCIStore{}
	c := stopped("s1", "Fixed the bug")
	c.UpdatedAt = time.Now().Add(-time.Hour)
	f.setSessions("box", c)
	f.items = []proto.Item{
		{Seq: 1, ID: "1#0", Kind: proto.KindText, Role: "user", Text: "Fix the bug"},
		{Seq: 2, ID: "2#0", Kind: proto.KindText, Role: "assistant", Text: "Fixed the bug and ran the tests"},
	}
	f.itemsFail = 1 // the node does not answer the first read
	s := newServiceOn(t, f, st)
	s.work.switches = &TriageSwitches{Enabled: true}
	triage(t, s, "s1") // no model answer: it fails
	if _, ok := s.workEntry([2]string{"box", "s1"}); ok {
		t.Fatal("a turn whose model call failed was triaged")
	}
	if n, asked := itemReads(f), triageCalls(f); n != 1 || len(asked) != 1 {
		t.Fatalf("first attempt: %d reads, %d model calls", n, len(asked))
	}
	triage(t, s, "s1")
	if n := itemReads(f); n != 2 {
		t.Fatalf("a read that failed is read again: %d reads, want 2", n)
	}
	setTriageAnswer(f, `{"phase":"done","line":"Fixed the bug"}`)
	c.Status, c.State = proto.StatusIdle, proto.StateIdle
	f.setSessions("box", c)
	key := [2]string{"box", c.SessionID}
	s.todos.mu.Lock()
	s.todos.loaded = false // force the retry to read the inventory again
	s.todos.mu.Unlock()
	st.failTodo.Store(true)
	s.work.mu.Lock()
	before := s.work.tried[key]
	s.work.mu.Unlock()
	ctx := t.Context()
	s.backfillWork(ctx, s.newWorkView(ctx), before.at.Add(workRetryTriage))
	var tried triedTurn
	waitFor(t, "the retry that could not load to-dos", func() bool {
		s.work.mu.Lock()
		defer s.work.mu.Unlock()
		tried = s.work.tried[key]
		return tried.at != before.at && !s.work.triaging[key]
	})
	if n := len(triageCalls(f)); !tried.modelFailed || n != 2 {
		t.Fatalf("todo read failure: retry eligible=%v, model calls=%d; want true, 2", tried.modelFailed, n)
	}
	st.failTodo.Store(false)
	s.backfillWork(ctx, s.newWorkView(ctx), tried.at.Add(workRetryTriage))
	waitForTriage(t, s, c.SessionID)
	if n := itemReads(f); n != 2 {
		t.Fatalf("the retry read the turn again: %d reads, want 2", n)
	}
	asked := triageCalls(f)
	if len(asked) != 3 || !strings.Contains(asked[2].User, "Fixed the bug and ran the tests") || !strings.Contains(asked[2].User, "Fix the bug") {
		t.Fatalf("the retry did not judge the turn read before: %+v", asked)
	}
	if e := entryOf(t, s, "s1"); e.Work.Phase != proto.WorkDone {
		t.Fatalf("work %+v", e.Work)
	}
	s.work.mu.Lock()
	finished := s.work.tried[key]
	s.work.mu.Unlock()
	if finished.read != nil || finished.modelFailed {
		t.Fatal("a triaged turn must clear the cached transcript and retry marker")
	}

	next := stopped("s1", "又改了一处")
	next.UpdatedAt = time.Now()
	f.setSessions("box", next)
	triage(t, s, "s1")
	if n := itemReads(f); n != 3 {
		t.Fatalf("the next turn: %d reads, want 3", n)
	}
}

// Triage never has a stopped agent started to read its turn. A session not running is not triaged; a read its runtime
// refuses because it would start the agent (not_loaded: Paseo loads an agent it let go to answer for its items) counts
// as read with nothing in it: the row's last words stand in for the reply, and the retry asks the node nothing.
func TestTriageStartsNoStoppedAgent(t *testing.T) {
	s, f := workService(t)
	off := stopped("s1", "做完了")
	off.Status, off.State = proto.StatusOffline, proto.StateOffline
	f.setSessions("box", off)
	triage(t, s, "s1")
	if n, asked := itemReads(f), triageCalls(f); n != 0 || len(asked) != 0 {
		t.Fatalf("a session not running: %d reads, %d model calls", n, len(asked))
	}

	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: proto.CodeNotLoaded, Message: "reading it would start the agent"}
	})
	f.setSessions("box", stopped("s2", "部署完了，等你确认"))
	triage(t, s, "s2") // no model answer: it fails
	asked := triageCalls(f)
	if n := itemReads(f); n != 1 || len(asked) != 1 || !strings.Contains(asked[0].User, "部署完了，等你确认") {
		t.Fatalf("a refused read: %d reads, the model asked %+v", n, asked)
	}
	setTriageAnswer(f, `{"phase":"done","line":"部署完了"}`)
	triage(t, s, "s2")
	if n := itemReads(f); n != 1 {
		t.Fatalf("the retry asked the node again: %d reads", n)
	}
	if e := entryOf(t, s, "s2"); e.Work.Phase != proto.WorkDone {
		t.Fatalf("work %+v", e.Work)
	}
}
