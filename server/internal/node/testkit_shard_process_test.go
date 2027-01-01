package node

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// stubStartMarks makes procStartMarkOf answer from marks ("" for a pid not in it: gone).
func stubStartMarks(t *testing.T, marks map[int]string) {
	t.Helper()
	was := procStartMarkOf
	t.Cleanup(func() { procStartMarkOf = was })
	procStartMarkOf = func(pid int) string { return marks[pid] }
}

type stdinBuf struct{ bytes.Buffer }

func (*stdinBuf) Close() error { return nil }

func lifecycle(n *Node, p *nodeassistant.Process, id, state string) {
	n.readAssistant(p, strings.NewReader(`{"type":"command_lifecycle","command_uuid":"`+id+`","state":"`+state+`"}`+"\n"))
}

type reapHookStdin struct {
	mu      sync.Mutex
	closes  int
	writes  int
	onWrite func()
}

func (s *reapHookStdin) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.writes++
	fn := s.onWrite
	s.onWrite = nil
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return len(p), nil
}

func (s *reapHookStdin) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	return nil
}

func (s *reapHookStdin) counts() (closes, writes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes, s.writes
}

func reapTestProc(id string, idleFor time.Duration, started ...func(*procNow)) (*nodeassistant.Process, *reapHookStdin) {
	in := &reapHookStdin{}
	return procNow{ProcessStart: agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Stdin: in, Cmd: &exec.Cmd{}, LastActive: time.Now().Add(-idleFor)}}.proc(started...), in
}

// holdsInput has Claude Code hold a message written to p: one it said it queued, or one it has said nothing of yet.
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

// unanswered are the messages written to p that its Claude Code, one that says what becomes of each, has said nothing
// final of.
func unanswered(p *nodeassistant.Process) []agentexec.ProcessInput {
	p.CommandLifecycle("another message", "queued")
	return p.HeldInputs()
}

// pendingControl has p wait for the answer to a control request until end.
func pendingControl(t *testing.T, p *nodeassistant.Process) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Control(ctx, map[string]any{"subtype": "mcp_status"}) }()
	cliWait(t, "the control request to wait", func() bool {
		return p.EditBlocked() && goroutineAt("select", "assistant.(*Process).ControlAnswer(")
	})
	return func() { cancel(); <-done }
}

// feedAssistant hands p lines as if its claude printed them (readAssistant), and returns once they are read.
func feedAssistant(n *Node, p *nodeassistant.Process, lines ...string) {
	n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n"))
}

func compactsNow(p *nodeassistant.Process) bool                 { asked, _, _ := p.TurnAsked(); return asked.Compacts }
func chainNow(p *nodeassistant.Process) *nodeassistant.Recovery { _, _, r := p.TurnAsked(); return r }

// beginsIdleCompaction has p compact as the sweep has it before letting it go.
func beginsIdleCompaction(t *testing.T, p *nodeassistant.Process) {
	t.Helper()
	if _, begun := p.BeginIdleCompaction(time.Now()); !begun {
		t.Fatal("the process works: it is not compacted as idle")
	}
}

// taskReader closes once the read of an idle Codex process's background terminals that is on its way is done; nil: none is.
func taskReader(p *nodeassistant.Process) <-chan struct{} {
	done, _ := p.StaleInventory(false, false)
	return done
}

// goroutineAt: a goroutine waits in frame, in status as its trace names it.
func goroutineAt(status, frame string) bool {
	var stacks strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	for goroutine := range strings.SplitSeq(stacks.String(), "\n\n") {
		header, _, _ := strings.Cut(goroutine, "\n")
		if strings.Contains(header, status) && strings.Contains(goroutine, frame) {
			return true
		}
	}
	return false
}

// tasksLine is Claude Code's list of the background tasks that run.
func tasksLine(running ...string) string {
	tasks := make([]map[string]string, len(running))
	for i, what := range running {
		tasks[i] = map[string]string{"description": what}
	}
	line, _ := json.Marshal(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": tasks})
	return string(line)
}

// procNow is a process as it is at one moment: what a case has it start as, or reads of it.
type procNow struct {
	agentexec.ProcessStart
	agentexec.ProcessRun
	Model modelExecution
}

func nowOf(p *nodeassistant.Process) (v procNow) {
	v.ProcessStart, v.ProcessRun, v.Model.Execution = p.Stands()
	v.Model.opening = p.OpenedOn()
	if given, ok := givenTo.Load(weak.Make(p)); ok {
		v.Cmd, v.Stdin = given.(agentexec.ProcessStart).Cmd, given.(agentexec.ProcessStart).Stdin
		return v
	}
	v.Cmd, v.Stdin = p.Command(), procInput{p}
	if p.PID() > 0 {
		v.Cmd.Process, _ = os.FindProcess(p.PID())
	}
	return v
}

// givenTo is the command and the input a case built a process with (weak.Pointer → agentexec.ProcessStart): p keeps its own.
var givenTo sync.Map

func built(p *nodeassistant.Process, start agentexec.ProcessStart) *nodeassistant.Process {
	givenTo.Store(weak.Make(p), agentexec.ProcessStart{Cmd: start.Cmd, Stdin: start.Stdin})
	return p
}

// procInput is the input of a process production built.
type procInput struct{ p *nodeassistant.Process }

func (in procInput) Close() error { in.p.CloseInput(); return nil }
func (in procInput) Write(line []byte) (int, error) {
	return len(line), in.p.Write(bytes.TrimSuffix(line, []byte("\n")))
}

// proc is a process as production builds it from v.
func (v procNow) proc(changes ...func(*procNow)) *nodeassistant.Process {
	for _, change := range changes {
		change(&v)
	}
	return built(nodeassistant.NewProcess(v.ProcessStart, v.ProcessRun, v.Model.Execution, v.Model.opening), v.ProcessStart)
}

// testProc is a process as production builds it from what it was started with and where it stands; running then puts it
// into what is left of the state a case starts from.
func testProc(start agentexec.ProcessStart, running ...func(*nodeassistant.Process)) *nodeassistant.Process {
	return testProcAt(start, agentexec.ProcessRun{}, modelExecution{}, running...)
}

func testProcAt(start agentexec.ProcessStart, run agentexec.ProcessRun, model modelExecution, running ...func(*nodeassistant.Process)) *nodeassistant.Process {
	p := built(nodeassistant.NewProcess(start, run, model.Execution, model.opening), start)
	for _, set := range running {
		set(p)
	}
	return p
}

// startedLike is another process of p's conversation, like p but for change.
func startedLike(p *nodeassistant.Process, change func(*procNow)) *nodeassistant.Process {
	return nowOf(p).proc(change)
}

// alreadyEnded has p end as its exit waiter does for a process with no runner.
func alreadyEnded(p *nodeassistant.Process) {
	exitWatched(p)
	exits(p)
}

// exitWatched has someone wait for p's exit, as for a process that started and has no runner; exits is that exit.
func exitWatched(p *nodeassistant.Process) {
	p.WatchedOn(nil, nil, false)
	p.Started()
}

func exits(p *nodeassistant.Process) {
	p.Ended()
	p.ExitHandled()
}

const queueTestID = "11111111-2222-3333-4444-555555555555"

// queueTestProc is a busy Persona conversation on the CLI with texts written to it while it worked, each one queued
// by claude.
func queueTestProc(t *testing.T, texts ...string) (*Node, *nodeassistant.Process, *fakeClaudeIn) {
	t.Helper()
	return queueTestProcAs(t, func(*procNow) {}, texts...)
}

func queueTestProcAs(t *testing.T, started func(*procNow), texts ...string) (*Node, *nodeassistant.Process, *fakeClaudeIn) {
	t.Helper()
	n := assistantNode(t)
	f := &fakeClaudeIn{taken: map[string]bool{}}
	p := procNow{ProcessStart: agentexec.ProcessStart{ID: queueTestID, Agent: "claude", Stdin: f}, ProcessRun: agentexec.ProcessRun{Busy: true}}.proc(started)
	f.p = p
	n.processes.Register(queueTestID, "", p)
	for _, text := range texts {
		writeQueued(t, n, p, f, text)
	}
	return n, p, f
}

// writeQueued writes text as admitAssistant does and has claude queue it, through its stdout.
func writeQueued(t *testing.T, n *Node, p *nodeassistant.Process, f *fakeClaudeIn, text string) {
	t.Helper()
	in := agentexec.ProcessInput{Text: text, Content: contentOf([]map[string]any{{"type": "text", "text": "<snapshot>"}, {"type": "text", "text": text}})}
	if err := tellClaude(p, in); err != nil {
		t.Fatal(err)
	}
	lines := f.userLines()
	lifecycle(n, p, lines[len(lines)-1].id, "queued")
}
