package node

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Commands waiting for input in Antigravity (agy) panes (#14527, docs/integrations/engines.md "Commands waiting for
// input"). agy runs a long command as a background task of its conversation. When that command stops at a prompt (a
// password, a pasted token, a sign-in code), nothing in the pane can answer it: what is typed there goes to agy's own
// input box, and agy holds every message while a non-daemon background task runs, so a message that carries the answer
// does not even start a turn until the task ends. The node reads the pane's conversation instead: a task whose output
// stops at a prompt is a command-input card in the node's card list (codexask.go), and the owner's line goes straight
// into the task through agy's language server, as agy's own manage_task send_input does, never through the model.
//
// What agy keeps of a conversation, under <agy data>/brain/<conversation>/.system_generated/:
//
//	tasks/task-N.log     the task's output as its pseudo-terminal wrote it, a prompt last and no newline after it
//	messages/<id>.json   messages to the conversation: "Task id \"<conversation>/task-N\" finished with result: ..." or
//	                     "... was canceled with result: ..." from <conversation>/task-N when a task ends, a notice from
//	                     "system" when a restart stopped them
//	logs/transcript.jsonl the step that started a task ("... background task with task id: <conversation>/task-N",
//	                     then "Task Description: <command>")

const (
	// agyInputQuiet: a prompt is asked once it has been the output's last line this long.
	agyInputQuiet = agyinput.Quiet
	// agyInputMaxAge: task logs not written for longer are not looked at.
	agyInputMaxAge = agyinput.MaxAge
	// agyInputStartKeep: how long a pane's agy start time is kept before it is read again.
	agyInputStartKeep = agyinput.StartKeep
	// agyInputSendWait bounds finding agy's language server and its answer to the line.
	agyInputSendWait = agyinput.SendWait
	// agyInputScanKeep: how long the card list takes one reading of a pane's processes.
	agyInputScanKeep = agyinput.ScanKeep
)

// Codes of a refusal to type an answer; the manager says each in the answering app's language (fleet_ix_command.go).
const (
	codeCommandInputLine        = agyinput.CodeLine
	codeCommandInputUnreachable = agyinput.CodeUnreachable
	codeCommandInputRefused     = agyinput.CodeRefused
	codeCommandInputUnconfirmed = agyinput.CodeUnconfirmed
	codeCommandInputGone        = agyinput.CodeGone
)

// agyInputEnv names the variables agy puts in the environment of every command it runs.
const (
	agyLSAddressEnv = agyinput.LSAddressEnv
	agyLSTokenEnv   = agyinput.LSTokenEnv
)

// agyInputs is what the node remembers between two readings of the agy panes' tasks.
type agyInputs struct {
	mu     sync.Mutex
	logs   map[string]agyLogSeen     // task log path → how it looked
	convs  map[string]*agyConvSeen   // conversation → the messages read so far
	starts map[string]agyPaneStarted // pane → when its agy started
	cards  map[string]agyInputCardAt // card id → the card as first made (CreatedAt and the title stay)
	scans  map[string]agyPaneScan    // pane → the last reading of its processes (the language server left out)
}

// agyLogSeen is a task log as the last reading saw it.
type agyLogSeen struct {
	size        int64
	mod         time.Time
	since, seen time.Time // since: when it first looked like this; seen: the last reading that looked
	// over: the task waits for nothing as long as its log looks like this (it ended, agy answered its prompt, or no
	// command of agy's ran when it was last written): a dead task never writes again, so its card never comes back.
	over bool
}

// agyConvSeen is what a conversation's messages say of its tasks.
type agyConvSeen struct {
	read    map[string]bool // message files read (they do not change once written)
	ended   map[string]bool // tasks with an end message
	restart time.Time       // the newest restart notice: no task started before it runs
	seen    time.Time
}

// agyPaneStarted is when a pane's agy started (zero when the system does not tell), and when that was read.
type agyPaneStarted struct {
	start, at time.Time
}

// agyInputCardAt is a card as first made, and the last reading that listed it.
type agyInputCardAt struct {
	ix   proto.Interaction
	seen time.Time
}

// agyInputPane is an agy pane whose conversation is known.
type agyInputPane struct {
	id, pane, cwd, conversation string
}

// agyWaitingTask is a task stopped at a prompt. The root shape keeps the
// white-box tests on the lowercase fields; the card-id rule itself lives in
// node/agentexec/agy/agyinput (CommandID).
type agyWaitingTask struct {
	conversation, task string
	path               string // the task's log
	size               int64  // the log's size at the prompt: a later prompt in the same task is another card
	prompt, output     string
	secret             bool
}

// commandInputID is a waiting task's card id: its conversation, its task and where in its output the prompt is.
func commandInputID(w agyWaitingTask) string {
	return agyinput.CommandID(w.conversation, w.task, w.size)
}

// inputOrchDeps binds the node-local process, pane and cache helpers the agy
// command-input orchestration in agentexec/agy needs. The node keeps all state
// and globals; only closures over n and its cache cross the port.
func (n *Node) inputOrchDeps() agy.InputOrchDeps {
	return agy.InputOrchDeps{
		AgentName:        agyAgent,
		NotDeliveredCode: notDelivered,
		AgentRows: func() []agy.InputOrchAgent {
			n.mu.Lock()
			defer n.mu.Unlock()
			rows := make([]agy.InputOrchAgent, 0, len(n.agents))
			for id, a := range n.agents {
				rows = append(rows, agy.InputOrchAgent{
					ID: id, Agent: a.Agent, Pane: a.PaneID, Cwd: a.Cwd, Status: a.AgentStatus,
				})
			}
			return rows
		},
		Agent: func(id string) (agy.InputOrchAgent, bool) {
			a, ok := n.agent(id)
			if !ok {
				return agy.InputOrchAgent{}, false
			}
			return agy.InputOrchAgent{
				ID: id, Agent: a.Agent, Pane: a.PaneID, Cwd: a.Cwd, Status: a.AgentStatus,
			}, true
		},
		Conversation:      n.agyConversation,
		ValidConversation: uuidRe.MatchString,
		RootFor:           n.agyRootFor,
		Messages: func(conversation, dir string, now time.Time) agy.InputOrchConv {
			c := n.cx.input.messages(conversation, dir, now)
			return agy.InputOrchConv{Ended: c.ended, Restart: c.restart}
		},
		QuietFor:      n.cx.input.quietFor,
		IsOver:        n.cx.input.isOver,
		MarkOver:      n.cx.input.markOver,
		Card:          n.cx.input.card,
		KeepCard:      n.cx.input.keepCard,
		CardTask:      n.cx.input.cardTask,
		Prune:         n.cx.input.prune,
		CachedScan:    n.cx.input.scan,
		SetScan:       n.cx.input.setScan,
		ScanKept:      n.agyPaneScanKept,
		PaneProcesses: n.paneProcesses,
		ProcessChildren: func(ctx context.Context) (map[int][]int, error) {
			procs, err := listProcs(ctx)
			if err != nil {
				return nil, err
			}
			return procChildren(procs), nil
		},
		ProcEnv:          func(pid int) map[string]string { return agyProcEnv(pid) },
		ProcessStartTime: procinfo.StartTime,
		Started:          n.cx.input.started,
		SetStarted:       n.cx.input.setStarted,
		Tasks: func(root, conversation string, now time.Time) agy.BackgroundTasks {
			if meta, ok := n.agyTranscriptMetaIn(root, conversation, now.UTC(), agyTranscriptPath); ok {
				return meta.background
			}
			return agy.BackgroundTasks{}
		},
		PaneTitle:        n.agyPaneTitle,
		CompanionDriving: n.agyCompanionDriving,
		Dismiss:          n.cx.dismiss,
		Logf:             n.logf,
		Refusal: func(code, message string, data json.RawMessage) error {
			var m map[string]any
			if len(data) > 0 {
				_ = json.Unmarshal(data, &m)
			}
			return refusal(code, message, m)
		},
		Unconfirmed: func(message string) error {
			data, _ := json.Marshal(map[string]any{"delivered": "unknown"})
			return &rpc.Error{Code: codeCommandInputUnconfirmed, Message: message, Data: data}
		},
	}
}

// commandInputCards are the cards of the commands waiting for input in agy panes, for the node's card list
// (syncCodexCards): one per task stopped at a prompt for agyInputQuiet. Cheap when nothing waits: a directory listing
// and a stat per recent task log.
func (n *Node) commandInputCards(ctx context.Context) []proto.Interaction {
	return agy.InputOrchCards(n.inputOrchDeps(), ctx)
}

// agyInputPanes are the live agy panes whose conversation the node knows, in id order.
func (n *Node) agyInputPanes() []agyInputPane {
	panes := agy.InputOrchPanes(n.inputOrchDeps())
	out := make([]agyInputPane, len(panes))
	for i, p := range panes {
		out[i] = agyInputPane{id: p.ID, pane: p.Pane, cwd: p.Cwd, conversation: p.Conversation}
	}
	return out
}

// agyWaiting are the tasks of p's conversation stopped at a prompt: a log written in the last day, by the agy that
// runs the pane now, whose output ends in a prompt (quiet: one that has not changed for agyInputQuiet) and that is not
// over (agyTaskWords.over). The card list (quiet) also reads the pane's processes: with no command of agy's running there,
// a task whose log was last written before that reading is over. Without quiet (an answer checking its card), the
// prompt only has to be there, and the answer reads the processes itself.
func (n *Node) agyWaiting(ctx context.Context, p agyInputPane, now time.Time, quiet bool) []agyWaitingTask {
	tasks := agy.InputOrchWaiting(n.inputOrchDeps(), ctx, agy.InputOrchPane{
		ID: p.id, Pane: p.pane, Cwd: p.cwd, Conversation: p.conversation,
	}, now, quiet)
	out := make([]agyWaitingTask, len(tasks))
	for i, w := range tasks {
		out[i] = agyWaitingTask{
			conversation: w.Conversation, task: w.Task, path: w.Path, size: w.Size,
			prompt: w.Prompt, output: w.Output, secret: w.Secret,
		}
	}
	return out
}

// agyTaskRe is a background task's name as agy gives it.
var agyTaskRe = agyinput.TaskRe

// newCommandInputCard is the card shape runtime-input cards share with agy command-input cards.
func newCommandInputCard(id, session, title, cwd, agent, label string, now time.Time, in proto.CommandInput) proto.Interaction {
	return agy.InputOrchNewCard(id, session, title, cwd, agent, label, now, in)
}

// commandInputAnswer types the owner's answer to a command-input card into its task (codexAnswer hands it over).
// Not now and a hand-back type nothing, and the same prompt is not asked again; a line goes only into the prompt the
// card was made from, or nothing is typed (prompt_changed). A task that waits for nothing any more (it ended, agy
// answered the prompt itself, or no command of agy's runs under the pane) types nothing either, and its card ends
// (command_input_gone). After the line went in, the same prompt is not asked again either: a command that echoes
// nothing still has it last until it prints more.
func (n *Node) commandInputAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	return agy.InputOrchAnswer(n.inputOrchDeps(), ctx, session, id, r)
}

// agyLS is an agy language server: where it listens, and the CSRF token it asks for.
type agyLS = agyinput.LS

// agyProcEnv reads the language server's two variables from a process's environment: nil when the environment cannot
// be read, empty when it names neither. Tests stand in for it.
var agyProcEnv = readAgyProcEnv

// agyPaneScan is a reading of the processes under a pane's agy.
type agyPaneScan = agyinput.PaneScan

// agyPaneScanKept is a reading of pane's processes for the card list, at most agyInputScanKeep old. A reading that
// failed counts as one that could not tell. The language server is not kept.
func (n *Node) agyPaneScanKept(ctx context.Context, pane string, now time.Time) agyPaneScan {
	return agy.InputOrchPaneScanKept(n.inputOrchDeps(), ctx, pane, now)
}

// readAgyProcEnv reads the two variables from pid's environment as it was started.
func readAgyProcEnv(pid int) map[string]string {
	return agy.InputOrchReadProcEnv(readProcEnviron, pid)
}

// loopbackAddress: addr is host:port with a loopback host.
func loopbackAddress(addr string) bool { return agyinput.LoopbackAddress(addr) }

const agyLSService = agyinput.LSService
const agyLSMethod = agyinput.LSMethod

func (n *Node) agyTerminalDirectSend(ctx context.Context, id, text string) error {
	return n.agyTerminalDirect(ctx, id, func(ls agyLS, ctx context.Context, conversation string) error {
		return ls.SendCascadeMessage(ctx, conversation, text)
	})
}

func (n *Node) agyTerminalDirectCancel(ctx context.Context, id string) error {
	return n.agyTerminalDirect(ctx, id, agyLS.CancelCascadeInvocation)
}

func (n *Node) agyTerminalDirectInteraction(ctx context.Context, id string, interaction json.RawMessage) error {
	return n.agyTerminalDirect(ctx, id, func(ls agyLS, ctx context.Context, conversation string) error {
		return ls.HandleCascadeInteraction(ctx, conversation, interaction)
	})
}

func (n *Node) agyTerminalDirect(ctx context.Context, id string, call func(agyLS, context.Context, string) error) error {
	return agy.InputOrchTerminalDirect(n.inputOrchDeps(), ctx, id, call)
}

// agyCompanionDriving: the Antigravity companion runs its own turn on conversation, or is within that turn's settle
// window: nothing from a terminal's language server may go into it then (agy_acp_active).
func (n *Node) agyCompanionDriving(conversation string) bool {
	runtimeID := agyAgent + "-" + conversation
	row, owner, listed := n.runtimes.rowOf(runtimeID)
	now := agyPresenceNow()
	return n.runtimes.agyCompanionOwnsWrite(conversation, now, now) ||
		(listed && n.isBuiltinAgyRuntime(owner) && agyRuntimeRowActive(row) && !n.runtimes.agyNativeRows()[runtimeID])
}

// errAgyUnconfirmed mirrors the leaf sentinel for root callers.
var errAgyUnconfirmed = agyinput.ErrUnconfirmed

// messages is what conversation's messages directory says of its tasks now: the files not read yet are read once.
func (s *agyInputs) messages(conversation, dir string, now time.Time) agyConvSeen {
	entries, _ := os.ReadDir(dir)
	s.mu.Lock()
	if s.convs == nil {
		s.convs = map[string]*agyConvSeen{}
	}
	c := s.convs[conversation]
	if c == nil {
		c = &agyConvSeen{read: map[string]bool{}, ended: map[string]bool{}}
		s.convs[conversation] = c
	}
	c.seen = now
	var unread []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && e.Type().IsRegular() && !c.read[e.Name()] {
			unread = append(unread, e.Name())
		}
	}
	s.mu.Unlock()
	notes := agy.InputOrchReadMessages(dir, conversation, unread)
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, m := range notes {
		c.read[name] = true
		if m.Task != "" {
			c.ended[m.Task] = true
		}
		if m.Restart.After(c.restart) {
			c.restart = m.Restart
		}
	}
	return agyConvSeen{ended: maps.Clone(c.ended), restart: c.restart}
}

// quietFor says whether the log at path has looked as it does (size, modification time) for agyInputQuiet.
func (s *agyInputs) quietFor(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]agyLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = agyLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.seen = now
	s.logs[path] = l
	return now.Sub(l.since) >= agyInputQuiet
}

// isOver says whether the log at path, looking as info, is of a task known to wait for nothing (markOver).
func (s *agyInputs) isOver(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.logs[path]
	if !ok || !l.over || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		return false
	}
	l.seen = now
	s.logs[path] = l
	return true
}

// markOver remembers that the task whose log is at path waits for nothing while its log looks as info.
func (s *agyInputs) markOver(path string, info os.FileInfo, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]agyLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = agyLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.over, l.seen = true, now
	s.logs[path] = l
}

func (s *agyInputs) scan(pane string, now time.Time) (agyPaneScan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.scans[pane]
	return sc, ok && now.Sub(sc.At()) < agyInputScanKeep
}

func (s *agyInputs) setScan(pane string, sc agyPaneScan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scans == nil {
		s.scans = map[string]agyPaneScan{}
	}
	s.scans[pane] = sc
}

// cardTask is the task card id was made for, "" when the card is not known (any more).
func (s *agyInputs) cardTask(id string) string {
	s.mu.Lock()
	c, ok := s.cards[id]
	s.mu.Unlock()
	if !ok {
		return ""
	}
	var in proto.CommandInput
	if json.Unmarshal(c.ix.ToolInput, &in) != nil || !agyTaskRe.MatchString(in.Task) {
		return ""
	}
	return in.Task
}

func (s *agyInputs) started(pane string, now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.starts[pane]
	return st.start, ok && now.Sub(st.at) < agyInputStartKeep
}

func (s *agyInputs) setStarted(pane string, start, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts == nil {
		s.starts = map[string]agyPaneStarted{}
	}
	s.starts[pane] = agyPaneStarted{start: start, at: now}
}

func (s *agyInputs) card(id string, now time.Time) (proto.Interaction, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cards[id]
	if ok {
		c.seen = now
		s.cards[id] = c
	}
	return c.ix, ok
}

func (s *agyInputs) keepCard(id string, ix proto.Interaction, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cards == nil {
		s.cards = map[string]agyInputCardAt{}
	}
	s.cards[id] = agyInputCardAt{ix: ix, seen: now}
}

// prune forgets what no reading looked at for a minute: logs, conversations, panes and cards that went away.
func (s *agyInputs) prune(now time.Time) {
	const keep = time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, l := range s.logs {
		if now.Sub(l.seen) > keep {
			delete(s.logs, k)
		}
	}
	for k, c := range s.convs {
		if now.Sub(c.seen) > keep {
			delete(s.convs, k)
		}
	}
	for k, st := range s.starts {
		if now.Sub(st.at) > keep {
			delete(s.starts, k)
		}
	}
	for k, sc := range s.scans {
		if now.Sub(sc.At()) > keep {
			delete(s.scans, k)
		}
	}
	for k, c := range s.cards {
		if now.Sub(c.seen) > keep {
			delete(s.cards, k)
		}
	}
}
