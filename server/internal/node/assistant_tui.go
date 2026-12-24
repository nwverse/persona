package node

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Interactive Claude Code for assistant conversations (#10058, docs/assistant/assistant.md "Interactive Claude Code").
//
// With the assistant's claude_interactive setting on, the manager sends claude_interactive with every assistant.send
// (modelExecution.Interactive), and a Claude conversation's process is `personad assistant-tui` instead of `claude -p`.
// It runs the same launcher command with the same flags, less the print-mode ones, as interactive Claude Code in a
// private tmux server, and speaks to the node in the stream-json `claude -p` speaks (assistant_tui_bridge.go), so
// nothing else here changes. It reads its spec as the first line on its stdin (tuiSpec): the print-mode command is in
// it too, and a bridge whose interactive start fails runs that one in its place and says so first (a
// persona_tui_fallback line, tuiFallbackSubtype), so the message the node wrote is delivered either way and the switch
// is visible: in the node's log and in the conversation's execution report (assistantExecution's mode and mode_note).
//
// Permission mode and effort are start flags in an interactive process: a change resumes the conversation in a new
// process, as bypassPermissions always has (needsRestartForLocked, setAssistantModes). Guests, a meeting's room, a
// supervision round (--resume-session-at is print-only), a warm spare and Codex keep what they run on.

// Lines the bridge prints besides what claude -p prints: its interactive Claude Code is ready, or it gave up on it and
// runs claude -p instead.
const (
	tuiReadySubtype    = "persona_tui_ready"
	tuiFallbackSubtype = "persona_tui_fallback"
)

// Execution modes an assistant execution report names for a native Claude process.
const (
	executionModeInteractive = "interactive"
	executionModePrint       = "print"
)

// tuiSpec is what a bridge runs: the conversation, where its transcript may be, and its two commands.
type tuiSpec struct {
	Session    string   `json:"session"`
	Cwd        string   `json:"cwd"`
	ConfigDirs []string `json:"config_dirs"`
	Resume     bool     `json:"resume"`
	// AcceptBypass: the start asked for bypassPermissions, so Claude Code's confirmation of it is that same choice.
	AcceptBypass bool     `json:"accept_bypass"`
	TUI          []string `json:"tui"`
	Print        []string `json:"print"`
	// SubmitConfirm is the manager's tui_submit_confirm value for the bridge;
	// nil means the dual-evidence confirmation default (on), false rolls back.
	SubmitConfirm *bool  `json:"submit_confirm,omitempty"`
	InputJournal  string `json:"input_journal,omitempty"`
}

// withStartModes are a start's flags with the permission mode and effort it starts in, for a process that takes no
// control request to set them: an interactive one, and the print-mode one its bridge may run instead.
func withStartModes(args []string, mode, effort string) []string {
	return assistant.WithStartModes(args, mode, effort)
}

// tuiArgs are a print-mode start's flags as an interactive start's: without the print-only ones.
func tuiArgs(args []string) []string { return assistant.TUIArgs(args) }

// assistantTUICommand is the bridge's command for a conversation whose interactive start is tui and whose print-mode
// start is print (both from assistantCLICommand), and the spec line to write first on its stdin.
func (n *Node) assistantTUICommand(spec tuiSpec, tui, print *exec.Cmd) (*exec.Cmd, []byte) {
	spec.TUI, spec.Print = tui.Args, print.Args
	if spec.Cwd == "" {
		spec.Cwd = print.Dir
	}
	line, _ := json.Marshal(spec)
	cmd := exec.Command(n.bin, "assistant-tui")
	cmd.Dir, cmd.Env = print.Dir, print.Env
	return cmd, append(line, '\n')
}

// tuiCooldown keeps a node from trying an interactive start that just failed on every message: for tuiRetryAfter
// after a fallback, conversations start in print mode, and their execution report says why.
var tuiCooldown struct {
	sync.Mutex
	until  time.Time
	reason string
}

const tuiRetryAfter = 10 * time.Minute

// tuiCoolingDown is the reason the last interactive start fell back, while new starts wait before trying again.
func tuiCoolingDown(now time.Time) (string, bool) {
	tuiCooldown.Lock()
	defer tuiCooldown.Unlock()
	if now.Before(tuiCooldown.until) {
		return tuiCooldown.reason, true
	}
	return "", false
}

func noteTUIFallback(reason string, now time.Time) {
	tuiCooldown.Lock()
	tuiCooldown.until, tuiCooldown.reason = now.Add(tuiRetryAfter), reason
	tuiCooldown.Unlock()
}

// tuiWanted says whether a Claude start for these options runs interactive Claude Code, and when it was asked for but
// does not, why (shown in the execution report).
func tuiWanted(execution modelExecution, guest, spare bool, round spawnRound, mode string) (bool, string) {
	switch {
	case !execution.Interactive || guest || spare || round.anchor != "":
		return false, ""
	case mode == proto.ModePlan:
		return false, ""
	case runtime.GOOS == "windows":
		return false, "interactive Claude Code needs tmux, which this computer (Windows) does not have"
	}
	if reason, cooling := tuiCoolingDown(time.Now()); cooling {
		return false, reason
	}
	return true, ""
}

// tuiStartModes are the permission mode and effort a conversation's interactive process starts in: what
// syncAssistantModes would set by control request on a print-mode one.
func (n *Node) tuiStartModes(id, mode string, execution modelExecution) (string, string) {
	_, effort := n.modesOf(id)
	n.mu.Lock()
	if n.modes[id].Effort == effortAuto {
		effort = effortAuto
	}
	n.mu.Unlock()
	if execution.UseEffort {
		effort = execution.Effort
	}
	return nodekit.ComparableMode(mode), effort
}

// tuiFellBack records that p's bridge runs claude -p because its interactive Claude Code did not start: in the log, in
// p's execution report, and for the next starts (tuiCooldown).
func (n *Node) tuiFellBack(p *assistantProc, reason string) {
	if reason == "" {
		reason = "interactive Claude Code did not start"
	}
	p.mu.Lock()
	p.tuiNote = reason
	p.mu.Unlock()
	noteTUIFallback(reason, time.Now())
	n.logger.Printf("assistant %s: interactive Claude Code did not start (%s): running claude -p instead; interactive starts are tried again after %s",
		short(p.id), reason, tuiRetryAfter)
	n.notifySessionsSoon()
}

// tuiEffortStale: p is interactive Claude Code started at another effort than the conversation's now, so the next
// idle message resumes it in a new process (an interactive one takes no apply_flag_settings).
func (n *Node) tuiEffortStale(p *assistantProc, execution modelExecution) bool {
	p.mu.Lock()
	tui := p.agent == "claude" && p.tui && p.tuiNote == ""
	p.mu.Unlock()
	if !tui {
		return false
	}
	_, effort := n.tuiStartModes(p.id, "", execution)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.effortNeedsRestartLocked(effort)
}

// executionMode is how p runs for its execution report: "" when interactive was not asked for (or for Codex),
// "interactive", or "print" with why.
func (p *assistantProc) executionMode() (mode, note string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.agent != "claude" || !p.model.Interactive && !p.tui:
		return "", ""
	case p.tui && p.tuiNote == "":
		return executionModeInteractive, ""
	case p.tuiNote != "":
		return executionModePrint, p.tuiNote
	}
	return executionModePrint, "this conversation runs in print mode (a guest, a supervision round or plan mode)"
}

// tuiFallbackLine says line is the bridge's fallback notice ({"reason":…,"subtype":"persona_tui_fallback",…}).
func tuiFallbackLine(line []byte) bool {
	return bytes.Contains(line, []byte(`"subtype":"`+tuiFallbackSubtype+`"`))
}

// tuiOwnerInputKey carries the client_msg_id of a message a person's own app sent (the hub's recover_owner_input).
type tuiOwnerInputKey struct{}

// Only a task's run (TaskExecution tells the last input's kind, the origin every one's) and the background supervisor
// are Persona's as a whole. The owner writes in the other supervising roles, so there the sender decides.
func (st sessionState) tuiInputManaged() bool {
	return st.TaskID != "" || st.TaskExecution || st.Origin == "task" || st.SupervisionRole == assistantwire.SupervisionRoleBackground
}

func (n *Node) tuiOwnerInput(ctx context.Context, p *assistantProc, text string) string {
	id, _ := ctx.Value(tuiOwnerInputKey{}).(string)
	if id == "" || p.round || p.guest || p.visitor || p.origin == originInbox || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return ""
	}
	st, _ := n.state.get(p.id)
	if st.tuiInputManaged() {
		return ""
	}
	return id
}

func (n *Node) tuiInputPath(id string) string {
	if n.dir == "" || !validID(id) {
		return ""
	}
	return filepath.Join(n.dir, "claude-inputs", id+".json")
}

func (n *Node) stopTUIInputs(id string) error { return tuisubmit.StopInputs(n.tuiInputPath(id)) }

func (n *Node) recoverTUIInputsAfterConfig(ctx context.Context) {
	if n.dir == "" {
		return
	}
	if n.assistantConfigReady != nil {
		select {
		case <-n.assistantConfigReady:
		case <-ctx.Done():
			return
		}
	}
	tuisubmit.ForEachInputJournal(ctx, filepath.Join(n.dir, "claude-inputs"), func(id string) { n.recoverTUIInputs(ctx, id) })
}

func (n *Node) recoverTUIInputs(ctx context.Context, id string) {
	ctx = nodekit.StartContext(ctx)
	path := n.tuiInputPath(id)
	if path == "" || ctx.Err() != nil {
		return
	}
	if _, err := os.Lstat(path); err != nil {
		return
	}
	st, known := n.state.get(id)
	if !known || st.SegmentRetired || st.Visitor || st.Origin == originInbox || st.tuiInputManaged() {
		return
	}
	j, err := tuisubmit.OpenInputJournalContext(ctx, path)
	if err != nil {
		return // the resident bridge may still own it
	}
	if st.StopCause.UserStopped() {
		_ = n.stopTUIInputs(id)
	}
	retry, outcomes, err := j.Recover(ctx)
	_ = j.Close()
	if err != nil {
		return
	}
	if j.Quarantined() {
		n.warnTUIInputRecovery(id, nil)
	}
	if len(outcomes) != 0 {
		n.scheduleTUIInputReports(id)
	}
	if len(retry) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	if err := n.stopLoss.WaitReady(ctx); err != nil {
		return
	}
	launcher, execution, allowed := n.assistantModelDecision(ctx, id)
	if !allowed || !execution.OriginKnown || !execution.Interactive || execution.Visitor || execution.Origin == originInbox {
		return
	}
	execution.OriginDecisionRequired = true
	if _, err := n.assistantSend(ctx, id, "", launcher, "", nil, "", "", execution); err != nil {
		n.logf("assistant %s: could not restart Claude Code for pending input: %v", short(id), err)
	}
}

func (n *Node) scheduleTUIInputReports(session string) {
	tuisubmit.ScheduleInputReport(n.serveCtx, session)
}

func (n *Node) retryTUIInputReports(ctx context.Context) {
	if n.dir != "" {
		tuisubmit.RunInputReports(ctx, filepath.Join(n.dir, "claude-inputs"),
			func(ctx context.Context, proof devicewire.ModelInputReport) error {
				return n.peer.Call(ctx, "session.model_input", proof, nil)
			}, n.noteTUIInputReport)
	}
}

func (n *Node) noteTUIInputReport(session string, unconfirmed bool, err error) {
	if err != nil {
		n.logf("assistant %s: could not report pending message outcomes: %v", short(session), err)
	}
	if unconfirmed {
		n.rememberAssistantExitError(session, i18n.T(i18n.Default, "hub-send.model_input_unconfirmed"), "delivery_unknown", n.localSessionProc(session))
		n.notifySessionsSoon()
	}
}

func (n *Node) warnTUIInputRecovery(session string, p *assistantProc) {
	n.rememberAssistantExitError(session, i18n.T(i18n.Default, "hub-send.model_input_recovery_unavailable"), "delivery_unknown", p)
	n.notifySessionsSoon()
}
