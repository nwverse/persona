package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

type fakeClaudeIn struct {
	p *nodeassistant.Process

	mu       sync.Mutex
	users    []fakeUserLine
	controls []map[string]any
	taken    map[string]bool // ids claude took in already: cancel_async_message answers cancelled false
	sendNow  string          // the interrupt's send_now answer
	refuse   string          // an error for every control request (a Claude Code without them)
	// queueAtOnce: claude says it queued a user message before the write returns, as its reader may get the line
	// before the writer goes on (assistant_round_hold_test.go).
	queueAtOnce bool
	failUsers   error                        // the write of every user message fails with it
	onControl   func(request map[string]any) // runs before a control request is answered, no lock held
}

type fakeUserLine struct {
	id   string
	text string // the last text block: the user's words
}

func (f *fakeClaudeIn) Write(b []byte) (int, error) {
	var m struct {
		Type      string         `json:"type"`
		UUID      string         `json:"uuid"`
		RequestID string         `json:"request_id"`
		Request   map[string]any `json:"request"`
		Message   struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return 0, err
	}
	var answer *agentexec.ControlResponse
	f.mu.Lock()
	switch m.Type {
	case "user":
		if err := f.failUsers; err != nil {
			f.mu.Unlock()
			return 0, err
		}
		text, _ := m.Message.Content[len(m.Message.Content)-1]["text"].(string)
		f.users = append(f.users, fakeUserLine{id: m.UUID, text: text})
		if f.queueAtOnce {
			defer f.p.CommandLifecycle(m.UUID, "queued")
		}
	case "control_request":
		f.controls = append(f.controls, m.Request)
		a := agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(m.RequestID), Subtype: "success"}
		switch {
		case f.refuse != "":
			a.Subtype, a.Error = "error", agentexec.ControlError(f.refuse)
		case m.Request["subtype"] == "cancel_async_message":
			id, _ := m.Request["message_uuid"].(string)
			a.Response, _ = json.Marshal(map[string]bool{"cancelled": !f.taken[id]})
		case m.Request["subtype"] == "interrupt":
			a.Response, _ = json.Marshal(map[string]any{"send_now": f.sendNow})
		}
		answer = &a
	}
	onControl := f.onControl
	f.mu.Unlock()
	if answer != nil {
		if onControl != nil {
			onControl(m.Request)
		}
		f.p.ControlResponse(*answer)
	}
	return len(b), nil
}

func (f *fakeClaudeIn) Close() error { return nil }

func (f *fakeClaudeIn) userLines() []fakeUserLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.users)
}

type noSendEffects struct{}

func (noSendEffects) TurnBegins(*nodeassistant.Process)                                {}
func (noSendEffects) Reordered(*nodeassistant.Process)                                 {}
func (noSendEffects) Written(context.Context, *nodeassistant.Process, time.Time, bool) {}

// tellClaude puts in to p as a send does once it has the process, and leaves an idle p idle: these cases are about the
// message, not its turn. urgent: ahead of what waits.
func tellClaude(p *nodeassistant.Process, in agentexec.ProcessInput, urgent ...bool) error {
	target, err := new(nodeassistant.Owner).Bind(p.ID(), nodeassistant.Input{})
	if err != nil {
		return err
	}
	target.WentOnWith(p.ID(), p)
	target.ThroughClaude(noSendEffects{}, "", p.Runs(), nil, false, in, len(urgent) > 0, "", nodeassistant.StartTries{})
	target.Tries(false, nil)
	if !p.Turning() {
		defer p.ReleaseTurn()
	}
	_, err = target.Send(context.Background(), target.Binding(), agentexec.SendRequest{})
	return err
}

func pendingControl(t *testing.T, p *nodeassistant.Process) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Control(ctx, map[string]any{"subtype": "mcp_status"}) }()
	awaitCondition(t, "the control request to wait", func() bool {
		return p.EditBlocked() && goroutineAt("select", "assistant.(*Process).ControlAnswer(")
	})
	return func() { cancel(); <-done }
}

func contentOf(blocks []map[string]any) agentexec.MessageContent {
	b, _ := json.Marshal(blocks)
	return agentexec.MessageContent(b)
}

func holdsInput(t *testing.T, p *nodeassistant.Process, queued bool, in agentexec.ProcessInput) (id string) {
	t.Helper()
	if err := tellClaude(p, in); err != nil {
		t.Fatal(err)
	}
	held := unanswered(p)
	id = string(held[len(held)-1].ID)
	if queued {
		p.CommandLifecycle(id, "queued")
	}
	return id
}

func queuedNow(p *nodeassistant.Process) []string {
	return nodeassistant.QueueTexts(p.Queued())
}

func retires(t *testing.T, n *testNode, p *nodeassistant.Process) {
	t.Helper()
	target, _ := n.node.Assistants().Bind(p.ID(), nodeassistant.Input{})
	target.WentOnWith(p.ID(), p)
	if until, err := target.GoesInto(nodeassistant.SentBy(false, false, false, false), p.Runs(), agentexec.ReplacementAsk{OtherTools: true}, agentexec.ReplacementNeed{}, false); err != nil || until == "" {
		t.Fatalf("the process stays (%q, %v)", until, err)
	}
}

const queueTestID = "11111111-2222-3333-4444-555555555555"
const holdQuiet = 200 * time.Millisecond

type holdingNode struct {
	*testNode
	rs   *nodeassistant.Recoveries
	seat nodeassistant.Seat
	hook bool
}

func holding(t *testing.T) *holdingNode {
	n := startNodeWith(t, nil, map[string]any{queueTestID: recordtest.Row{Launcher: "claude", OriginKnown: true, Cwd: t.TempDir()}})
	n.configure()
	return &holdingNode{testNode: n, rs: nodeassistant.NewRecoveries(), seat: nodeassistant.NewSeat(nil, n.node, n.node.Assistants(), new(execpolicy.PolicyStore))}
}

type heldLine struct {
	*node.Node
	release chan struct{}
}

func (b heldLine) AssistantLine(p *nodeassistant.Process, line []byte) {
	b.Node.AssistantLine(p, line)
	<-b.release
}

// What a process holds that is no turn, and that stopping it would lose (#7315, assistant_round.go workingLocked,
// stopSettled, roundSettled): a message Claude Code has said nothing of yet, a line the reader has not got to, and the
// messages a queue edit cancelled and has yet to write again.

// holdTestProc is queueTestProc's process as one that can be stopped, its turn running, quiet for long enough to
// settle once it stops working.
func holdTestProc(t *testing.T, texts ...string) (*holdingNode, *nodeassistant.Process, *fakeClaudeIn) {
	t.Helper()
	n := holding(t)
	f := &fakeClaudeIn{}
	p := testProc(agentexec.ProcessStart{ID: queueTestID, Agent: "claude", Stdin: f, Cmd: &exec.Cmd{}, Born: time.Now().Add(-time.Minute)}, agentexec.ProcessRun{Busy: true, InitSeen: true})
	f.p = p
	n.node.Assistants().Register(queueTestID, "", p)
	for _, text := range texts {
		id := writeText(t, p, f, text)
		feedAssistant(n.testNode, p, fmt.Sprintf(lifecycleShape, id, "queued"))
	}
	return n, p, f
}

// quietNow returns once p has printed nothing for a settle.
func quietNow(t *testing.T, p *nodeassistant.Process) {
	t.Helper()
	awaitCondition(t, "the process to be quiet for a settle", func() bool { return p.Quiet() >= holdQuiet })
}

// stoppedNow is whether the node stops p, the conversation's process, at one look now (stopSettled with a context
// already ended: no wait for it to settle).
func stoppedNow(n *holdingNode, p *nodeassistant.Process) bool {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return n.seat.StopSettled(ctx, n.rs, p, holdQuiet, func(*nodeassistant.Process) bool { return n.hook })
}

func writeText(t *testing.T, p *nodeassistant.Process, f *fakeClaudeIn, text string) string {
	t.Helper()
	if err := tellClaude(p, agentexec.ProcessInput{Text: text, Content: contentOf([]map[string]any{{"type": "text", "text": text}})}); err != nil {
		t.Fatal(err)
	}
	lines := f.userLines()
	return lines[len(lines)-1].id
}

// Claude Code says it queued a message within a millisecond of its write (measured on 2.1.322), which the reader may
// get before the writer goes on: the message is remembered before it is written, so that line is not dropped and the
// message shows queued. One whose write failed is not remembered.
func TestALifecycleLineBeforeTheWriteReturnsIsKept(t *testing.T) {
	_, p, f := holdTestProc(t)
	f.queueAtOnce = true
	writeText(t, p, f, "fast")
	if got := queuedNow(p); !slices.Equal(got, []string{"fast"}) {
		t.Fatalf("queued %q, want the message Claude Code queued as it was written", got)
	}
	f.failUsers = errors.New("broken pipe")
	if err := tellClaude(p, agentexec.ProcessInput{Text: "lost", Content: contentOf([]map[string]any{{"type": "text", "text": "lost"}})}); err == nil {
		t.Fatal("the failed write went through")
	}
	if left := len(p.HeldInputs()); left != 1 {
		t.Fatalf("%d messages remembered, want only the one written", left)
	}
}

// A message written to a Claude Code that says what became of each one is held until it says so: its lines may wait
// in the pipe behind a turn's result, or Claude Code may not have read it yet, and a process stopped then never runs
// it. A started line starts a turn also for a message the node no longer knows. A Claude Code that never said anything
// of its messages holds only what it queued.
func TestAMessageClaudeCodeHasNotSpokenOfHoldsTheProcess(t *testing.T) {
	t.Run("held until its lifecycle comes", func(t *testing.T) {
		n, p, f := holdTestProc(t, "the round") // its lifecycle lines say what became of every message
		round := string(p.HeldInputs()[0].ID)
		feedAssistant(n.testNode, p, fmt.Sprintf(lifecycleShape, round, "started"))
		id := writeText(t, p, f, "the owner's question") // on its way in as the round's turn ends
		feedAssistant(n.testNode, p, turnResult)
		quietNow(t, p)
		if stoppedNow(n, p) {
			t.Fatal("stopped with a message Claude Code had said nothing of")
		}
		feedAssistant(n.testNode, p, fmt.Sprintf(lifecycleShape, id, "queued"))
		quietNow(t, p)
		if stoppedNow(n, p) {
			t.Fatal("stopped with a message queued")
		}
		feedAssistant(n.testNode, p, fmt.Sprintf(lifecycleShape, id, "started"), turnResult, fmt.Sprintf(lifecycleShape, id, "completed"))
		quietNow(t, p)
		if !stoppedNow(n, p) {
			t.Fatal("not stopped once its message's turn ended")
		}
	})
	t.Run("a started line of a message it no longer knows", func(t *testing.T) {
		n, p, _ := holdTestProc(t)
		feedAssistant(n.testNode, p, turnResult, fmt.Sprintf(lifecycleShape, "written-long-ago", "started"))
		if working, _ := workingNow(n.testNode, p); !working {
			t.Fatal("the turn Claude Code started is not under way")
		}
	})
	t.Run("a Claude Code without lifecycle lines", func(t *testing.T) {
		n, p, f := holdTestProc(t)
		writeText(t, p, f, "the owner's question")
		feedAssistant(n.testNode, p, turnResult)
		quietNow(t, p)
		if !stoppedNow(n, p) {
			t.Fatal("a Claude Code that never says what became of its messages is held by one")
		}
	})
}

// While the reader is on a line (a turn's result, whose transcript refresh and pushes can take a while), the lines
// behind it wait in the pipe, a turn's init among them: the process is not quiet, however long that line took, until
// the reader is back at the pipe.
func TestALineNotReadYetKeepsTheProcess(t *testing.T) {
	n, p, _ := holdTestProc(t)
	block := heldLine{n.node, make(chan struct{})}
	read := make(chan struct{})
	go func() {
		defer close(read)
		p.Read(block, strings.NewReader(turnResult+"\n"))
	}()
	awaitCondition(t, "the result to end the turn", func() bool {
		return !p.Turning()
	})
	ended := time.Now()
	awaitCondition(t, "the reader to be on that line for longer than a settle", func() bool { return time.Since(ended) > holdQuiet })
	stopped := stoppedNow(n, p)
	close(block.release)
	<-read
	if stopped {
		t.Fatal("stopped while a line behind the result was not read yet")
	}
	if stoppedNow(n, p) { // the quiet counts from when the reader was done with the line
		t.Fatal("stopped as the reader got back to the pipe, before the line behind the result")
	}
	feedAssistant(n.testNode, p, turnInitLine) // the turn Claude Code started on its own, read now
	if working, _ := workingNow(n.testNode, p); !working {
		t.Fatal("the turn Claude Code started is not under way")
	}

	current := n.node.Assistants().Session(queueTestID) == p

	if !current {
		t.Fatal("the process was let go")
	}
}

// A round's process marked to retire is not let go in the middle of a queue edit: once the last cancel went through,
// nothing is queued and it may look settled, but the edit has yet to write the cancelled messages again, and they
// would go into a process let go. The edit holds the conversation (assistantLife) as retiring takes it.
func TestARetiringRoundProcessWaitsForAQueueEdit(t *testing.T) {
	n, p, f := holdTestProc(t, "a", "b")
	held := p.HeldInputs()
	ids := []string{string(held[0].ID), string(held[1].ID)}
	retires(t, n.testNode, p) // a message joined it while it worked, and the look is on its way

	feedAssistant(n.testNode, p, turnResult) // the turn they waited behind ended; both still queued
	paused, resume := make(chan struct{}), make(chan struct{})
	f.onControl = func(request map[string]any) {
		if request["message_uuid"] == ids[1] {
			// The second cancel went through (its own line removed b), its answer not back yet: nothing is queued,
			// and the process printed nothing for a settle.
			p.CommandLifecycle(ids[1], "cancelled")
			awaitCondition(t, "a quiet process", func() bool { return p.Quiet() >= time.Second })
			close(paused)
			<-resume
		}
	}
	edited := make(chan error, 1)
	go func() {
		_, err := nodeCall(t, n.testNode, "session.queue.edit", map[string]any{"session_id": queueTestID, "keep": []int{1, 0}})
		edited <- err
	}()

	select {
	case <-paused:
	case err := <-edited:
		t.Fatalf("edit ended early: %v", err)
	case <-time.After(patience):
		t.Fatal("queue edit did not cancel")
	}
	// The scheduled look reaches the life queue while the edit is paused.
	awaitCondition(t, "the settled look to wait on the edit", func() bool { return goroutineAt("", "assistant.Seat.RetireRound(") })
	close(resume)
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	awaitCondition(t, "the look to finish", func() bool { return !goroutineAt("", "assistant.Seat.RetireRound(") })

	current := n.node.Assistants().Session(queueTestID) == p

	if !current {
		t.Fatal("the round's process was let go in the middle of the queue edit")
	}
	again := f.userLines()[2:]
	if len(again) != 2 || again[0].text != "b" || again[1].text != "a" {
		t.Fatalf("written again %+v, want b then a", again)
	}
}

type closeProbeStdin struct {
	onClose func()
}

func (s *closeProbeStdin) Write(p []byte) (int, error) { return len(p), nil }
func (s *closeProbeStdin) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return nil
}

// stopSettled must release p.mu before calling p.stop() (avoiding self-deadlock when p.stop() invokes p.inShellInit()
// on an unstarted Claude process), refuse to stop processes with pending controls, active recoveries, or in-flight
// hooks, and clear Codex akeys + cached task observations via takeAssistantLocked.
func TestStopSettledReleasesLockGuardsActiveAndCleansCodexKey(t *testing.T) {
	t.Run("p.mu unlocked before p.stop and inShellInit", func(t *testing.T) {
		n := holding(t)
		const sid = "55555555-5555-4555-8555-555555555555"
		muHeldDuringStop := false
		inShellInitCalled := false
		var p *nodeassistant.Process
		in := &closeProbeStdin{onClose: func() {
			looked := make(chan bool, 1)
			go func() { looked <- p.InShellInit() }() // takes p.mu
			select {
			case inShellInitCalled = <-looked:
			case <-time.After(5 * time.Second):
				muHeldDuringStop = true
			}
		}}
		p = testProc(agentexec.ProcessStart{ID: sid, Agent: "claude", Cmd: &exec.Cmd{}, Stdin: in, Born: time.Now().Add(-time.Minute)})
		p.WatchedOn(nil, nil, false) // unstarted: inShellInit() acquires p.mu
		quietNow(t, p)

		n.node.Assistants().Register(sid, "", p)

		if !stoppedNow(n, p) {
			t.Fatal("settled process was not stopped")
		}
		if muHeldDuringStop {
			t.Fatal("p.mu was still held when p.stop() ran (self-deadlocks p.inShellInit)")
		}
		if !inShellInitCalled {
			t.Fatal("expected p.inShellInit() to observe unstarted shell state without deadlocking")
		}
	})

	for _, tc := range []struct {
		name string
		set  func(n *holdingNode, p *nodeassistant.Process) func()
	}{
		{name: "pending control", set: func(_ *holdingNode, p *nodeassistant.Process) func() {
			return pendingControl(t, p)
		}},
		{name: "active recovery", set: func(n *holdingNode, p *nodeassistant.Process) func() {

			failure := "API Error: 503 no eligible upstream account is currently available"
			verdict := assistantrecovery.ClassifyFailure(true, true, false, false, true, false, "", failure, "", time.Time{}, time.Now(), 0, nil)
			a, _ := n.rs.Next(n.node.Assistants(), p, nil, nodeassistant.NewFailure(failure, nil), verdict)
			a.Sent()
			a.Ended()

			return func() {}
		}},
		{name: "active hook flight", set: func(n *holdingNode, p *nodeassistant.Process) func() {
			n.hook = true
			return func() { n.hook = false }
		}},
	} {
		t.Run("keeps process with "+tc.name, func(t *testing.T) {
			n := holding(t)
			const sid = "66666666-6666-4666-8666-666666666666"
			closed := false
			p := testProc(agentexec.ProcessStart{ID: sid, Agent: "claude", Cmd: &exec.Cmd{}, Stdin: &closeProbeStdin{onClose: func() { closed = true }}, Born: time.Now().Add(-time.Minute)})
			quietNow(t, p)

			n.node.Assistants().Register(sid, "", p)

			cleanup := tc.set(n, p)
			defer cleanup()

			if stoppedNow(n, p) {
				t.Fatalf("stopSettled stopped process during %s", tc.name)
			}
			if closed {
				t.Fatalf("stdin closed during %s", tc.name)
			}

			kept := n.node.Assistants().Session(sid) == p

			if !kept {
				t.Fatalf("process removed from the process directory during %s", tc.name)
			}
		})
	}

	t.Run("clears Codex akeys and invalidates observed tasks", func(t *testing.T) {
		n := holding(t)

		const sid = "77777777-7777-4777-8777-777777777777"
		p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: sid, Agent: "codex", Cmd: &exec.Cmd{}, Stdin: &closeProbeStdin{}, Born: time.Now().Add(-time.Minute)}, agentexec.ProcessRun{TasksObserved: true}, modelswitch.Execution{}, nil)
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "codex-settled-key"}, nil)
		quietNow(t, p)

		n.node.Assistants().Register(sid, "", p)
		n.node.Assistants().Register("", "codex-settled-key", p)

		if !stoppedNow(n, p) {
			t.Fatal("settled Codex process was not stopped")
		}

		procLeft := n.node.Assistants().Session(sid)
		keyLeft := n.node.Assistants().Provisional("codex-settled-key")

		if procLeft != nil || keyLeft != nil {
			t.Fatalf("stale entries left after stopSettled: proc=%v key=%v", procLeft != nil, keyLeft != nil)
		}
		observed := nowOf(p).TasksObserved
		if observed {
			t.Fatal("tasksObserved was not invalidated on settled Codex stop")
		}
	})
}

func TestLettingARetiredRoundProcessGoKeepsItsReplacementsTasks(t *testing.T) {
	n, p, _ := holdTestProc(t)
	retires(t, n.testNode, p)
	p.ReleaseTurn()
	quietNow(t, p)
	rows := recordtest.New(map[string]recordtest.Row{queueTestID: {Launcher: "claude"}})
	sessions := new(sessionassistant.Sessions)
	release := sessions.Life().Take(queueTestID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.seat.RetireRound(sessions, rows, n.rs, p, holdQuiet, func(*nodeassistant.Process) bool { return false })
	}()
	awaitCondition(t, "retirement waiting for the replacement", func() bool { return goroutineAt("", "assistant.Seat.RetireRound(") })
	n.node.Assistants().Forget(queueTestID, "", p)
	p.Stop()
	next := testProc(agentexec.ProcessStart{ID: queueTestID, Agent: "claude", Cmd: &exec.Cmd{}})
	n.node.Assistants().Register(queueTestID, "", next)
	tasks := []string{"a background command"}
	recordtest.Put(rows, queueTestID, recordtest.Row{Launcher: "claude", Tasks: tasks})
	release()
	<-done
	if st, _ := recordtest.Get(rows, queueTestID); !slices.Equal(st.Tasks, tasks) {
		t.Fatalf("replacement tasks: %q", st.Tasks)
	}
	if n.node.Assistants().Session(queueTestID) != next || !next.Alive() {
		t.Fatal("replacement was stopped")
	}
	if strings.Contains(n.logs.String(), "let go") {
		t.Fatalf("retired replacement: %s", n.logs.String())
	}
}
