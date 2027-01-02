package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const effortAuto = modelpool.EffortAuto

var processArgv = doctor.ProcessArgv

func claudeCanBypass(pid int) bool { return modelpool.ProcessCanBypass(pid, processArgv) }

func validModes(mode, effort string) error {
	if err := modelpool.ValidateModeEffort(mode, effort); err != nil {
		return sessionexec.Refusal("bad_request", err.Error(), map[string]any{"delivered": "none"})
	}
	return nil
}
func validModesFor(launcher, mode, effort string) error {
	return modelpool.ValidateModesForAgent(string(agentexec.FamilyForName(launcher)), mode, effort)
}
func (n *Node) validAssistantModes(ctx context.Context, launcher, mode, effort string) error {
	return modelpool.ValidateAssistantModes(ctx, launcher, mode, effort, assistantValidationPort{n})
}
func (n *Node) validAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	return modelpool.ValidateAssistantSessionModes(ctx, id, mode, effort, assistantValidationPort{n})
}

type assistantValidationPort struct{ n *Node }

func (p assistantValidationPort) ValidModes(mode, effort string) error {
	return validModes(mode, effort)
}
func (p assistantValidationPort) AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return p.n.assistantAgent(ctx, launcher)
}
func (p assistantValidationPort) LauncherAgentType(name string) string {
	return string(agentexec.FamilyForName(name))
}
func (p assistantValidationPort) SessionProc(id string) (string, bool, bool) {
	status := p.n.Assistants().Status(id)
	return status.Agent, status.Alive, status.Registered
}
func (p assistantValidationPort) StateLauncher(id string) string {
	if p.n.state == nil {
		return ""
	}
	if st, ok := p.n.state.Get(id); ok {
		return st.Launcher()
	}
	return ""
}
func (p assistantValidationPort) ConversationAgent(id string) string {
	return p.n.conversationAgent(id)
}

// claudeGatewayDefaultMode returns proto.ModeDefault when a fresh Claude Code start with no explicit permission mode
// talks to a non-Anthropic gateway without a configured auto-mode classifier server and without a non-auto
// permissions.defaultMode. Newer Claude Code releases otherwise default to auto mode, where every tool call fails with
// no classifier verdict behind a model gateway.
func (n *Node) claudeGatewayDefaultMode(ctx context.Context, launcher, cwd, configDir string, managed proto.ManagedLauncher, managedHere bool) string {
	if dir := n.claudeStartDir.Load(); configDir == "" && dir != nil && *dir != "" {
		configDir = proto.ExpandHome(*dir, n.home)
	}
	var probe mprobe.Probe
	var args []string
	if managedHere {
		if !agentexec.IsClaudeAgentType(managed.AgentType()) {
			return ""
		}
		args, configDir = managed.Args, cmp.Or(configDir, launchers.ManagedSettingsEnv(managed)["CLAUDE_CONFIG_DIR"])
	} else {
		if launcher != "" && !agentexec.IsClaudeAgentType(launcher) {
			if agent := string(agentexec.FamilyForName(launcher)); agent != "" && !agentexec.IsClaudeAgentType(agent) {
				return ""
			}
			if p, err := n.keptProbe(ctx, launcher); err == nil {
				probe, args, configDir = p, p.Args, cmp.Or(configDir, p.Env["CLAUDE_CONFIG_DIR"])
			}
		}
		configDir = cmp.Or(configDir, os.Getenv("CLAUDE_CONFIG_DIR"))
	}
	if claude.ArgsPermissionMode(args) != "" {
		return ""
	}
	if configDir == "" && n.home != "" {
		configDir = filepath.Join(n.home, ".claude")
	}
	own := launchers.SettingsArg(args)
	endpoint := modelswitch.ManagedBaseURL(managed)
	if !managedHere {
		endpoint, _ = claudeEndpoint(probe, own, configDir, cwd, n.home)
	}
	anthropic := modelswitch.AnthropicEndpoint(endpoint)
	classifier, mode := "", ""
	if !anthropic {
		set := false
		if managedHere {
			for _, kv := range modelswitch.LauncherEnvVars(managed.Env) {
				if kv[0] == modelpool.AutoModeServerEnv {
					classifier, set = kv[1], true
				}
			}
		}
		if !set {
			classifier = claudeEffectiveEnv(probe, own, configDir, cwd, n.home, modelpool.AutoModeServerEnv)
		}
		mode = n.claudeSettingsDefaultMode(args, cwd, configDir)
	}
	return modelpool.GatewayDefaultMode(anthropic, classifier, mode)
}

// claudeSettingsDefaultMode reads permissions.defaultMode from the settings a Claude Code started with args takes.
func (n *Node) claudeSettingsDefaultMode(args []string, cwd, configDir string) string {
	return claude.SettingsDefaultMode(claudeManagedSettingsFiles(),
		[][]string{secgate.ClaudeManagedSettingsDirs, secgate.ClaudeLinuxManagedSettingsDirs}, args, cwd, configDir, n.home)
}
func (n *Node) setAutoDegraded(id string, degraded bool) {
	if id == "" {
		return
	}
	n.mu.Lock()
	n.settings.SetDegraded(id, degraded)
	n.mu.Unlock()
	if n.state != nil {
		n.state.SetAutoDegraded(id, degraded)
	}
}
func (n *Node) autoDegradedOf(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	on, set := n.settings.Degraded(id)
	n.mu.Unlock()
	if set {
		return on
	}
	if n.state != nil {
		if st, found := n.state.Get(id); found {
			return st.AutoDegraded()
		}
	}
	return false
}

// setRuntimeModeAck records the mode runtime connection h confirmed for a session, "" for none. The late word of a
// connection the session no longer belongs to cannot take back what another one confirmed; a reconnected runtime's new
// connection can, before it lists the session too.
func (n *Node) setRuntimeModeAck(id string, h *runtimeowner.Conn, mode string) {
	seen := n.runtimeModeAckOf(id)
	if mode == "" && !seen.By(nil) && !seen.By(h) {
		if current, _, _ := n.runtimes.Belongs(id); current != nil && current != h {
			return
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.SettleAck(id, seen, modelpool.NewConfirmation(mode, h))
}
func (n *Node) runtimeModeAckOf(id string) modelpool.Confirmation {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.settings.Ack(id)
}

// clearModesOnReadonlyBind drops stale mode ack/cache after a bind so a delayed event cannot resurrect bypass.
func (n *Node) clearModesOnReadonlyBind(id string, h *runtimeowner.Conn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.ClearOnReadonlyBind(id, runtimeextras.ClearWritableMode)
}
func (n *Node) noteModes(id, mode, effort string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.noteModesLocked(id, mode, effort)
}
func (n *Node) noteModesLocked(id, mode, effort string) {
	n.settings.Note(id, mode, effort, time.Now())
}

// agyModeView reads the agy-relevant mode record under the settings lock.
func (n *Node) agyModeView(id string) (agy.SwitchOrchMode, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v, has := n.settings.View(id)
	return v.Agy(), has
}

// agyPrevEffort reads the persisted effort override under the settings lock.
func (n *Node) agyPrevEffort(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.settings.Effort(id)
}

// noteAgySwitch commits a model/effort switch into the mode record.
func (n *Node) noteAgySwitch(id, model, from, effortModel, effort string, setEffort bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.NoteAgy(id, model, from, effortModel, effort, setEffort, time.Now())
}
func (n *Node) writeModes(id, cwd, mode, effort string, explicit, modelEffort bool) {
	if n.state == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	var prevMode string
	if mode == proto.ModePlan {
		prevMode, _ = n.modesOf(id)
	}
	if cwd == "" {
		if _, ok := n.state.Get(id); !ok {
			cwd = n.sessionCwd(id)
		}
	}
	n.state.SaveModes(id, cwd, mode, effort, prevMode, explicit, modelEffort)
}
func claudeResumeRecord(st record.View) bool {
	return modelpool.IsClaudeResumeRecord(st.AppModeExplicit(), st.Pane(), st.Launcher(), string(agentexec.FamilyForName(st.Launcher())), st.ExternalResume())
}
func (n *Node) currentModes(id string, m metadata.Meta) (mode, effort string) {
	return n.currentModesWithEffort(id, m, "", time.Time{})
}
func (n *Node) currentModesWithEffort(id string, m metadata.Meta, confirmed string, observedAt time.Time) (mode, effort string) {
	appMode, appEffort := "", ""
	resumeRecord, appModeAfterTranscript := false, false
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			appMode, appEffort = st.AppMode(), st.AppEffort()
			resumeRecord = claudeResumeRecord(st)
			appModeAfterTranscript = st.AppModeAt() > 0 && time.Unix(0, st.AppModeAt()).After(m.Tail().ModeAt)
		}
	}
	var memoryMode, memoryEffort string
	var memoryModeAt, memoryEffortAt time.Time
	n.mu.Lock()
	memoryMode, memoryEffort, memoryModeAt, memoryEffortAt = n.settings.ModeEffort(id)
	n.mu.Unlock()
	return modelpool.MergeModes(modelpool.NewModeMerge(
		m.Tail().Mode, m.Tail().Effort, m.Tail().Sandbox, m.Tail().ModeAt, m.Tail().EffortAt, n.isAssistantSession(id),
		appMode, appEffort, resumeRecord, appModeAfterTranscript,
		memoryMode, memoryEffort, memoryModeAt, memoryEffortAt,
		confirmed, observedAt, n.isDispatchReadonly(id),
	))
}
func (n *Node) modesOf(id string) (mode, effort string) {
	m, a := n.metaOf(id), n.panes.View().Agent(id)
	if a.Agent == "claude" && a.PaneID != "" {
		confirmed, at := n.books().Picks().EffortSnapshot(id, a.PaneID)
		if !at.IsZero() {
			return n.currentModesWithEffort(id, m, confirmed, at)
		}
		return n.currentModes(id, m)
	}
	if observed, pid := n.ccPlugins.ObservedEffort(id, time.Now()); pid != 0 {
		if c, ok := n.outsideClaude(id); ok && c.pid == pid && n.outsideSource(c) == proto.SourceClaudeDesktop {
			return n.currentModesWithEffort(id, m, observed.Level, time.UnixMilli(observed.AtMS))
		}
	}
	return n.currentModes(id, m)
}
func (n *Node) setModes(ctx context.Context, id, mode, effort string) error {
	return n.updateModes(ctx, id, mode, effort, nil, nil, nil)
}
func (n *Node) updateModes(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string) error {
	return n.updateModesWithInput(ctx, id, mode, effort, pending, changed, appliedKind, nil)
}

// conversationEditor is this node to the assistant's pending setting edits (sessionexec/assistant).
type conversationEditor struct{ n *Node }

func (e conversationEditor) EditAgent(ctx context.Context, id string) string {
	st, _ := e.n.state.Get(id)
	return e.n.assistantConversationAgent(ctx, id, st)
}
func (e conversationEditor) ReportModeRestart(id, mode, outcome, reason string) {
	e.n.reportModeRestart(id, mode, outcome, reason)
}
func (e conversationEditor) NotifySessions() { e.n.notifySessions() }

func (n *Node) flushConversationEdit(ctx context.Context, id string) error {
	return n.assistantExec().FlushConversationEdit(ctx, conversationEditor{n}, id)
}

func (n *Node) settleConversationEdit(p *nodeassistant.Process) {
	if err := n.assistantExec().SettleConversationEdit(conversationEditor{n}, p.ID(), func() { n.settleSoon(p) }); err != nil {
		n.logf("assistant %s: deferred settings refused: %v", short(p.ID()), err)
	}
}

func (n *Node) conversationEditBlocked(id string, p *nodeassistant.Process) bool {
	if n.segmentHasInteraction(id) {
		return true
	}
	n.mu.Lock()
	blocked := n.flow.InFlight(id) || n.processes.Recoveries().Of(id) != nil
	n.mu.Unlock()
	if blocked || p == nil {
		return blocked
	}
	blocked = p.EditBlocked()
	return blocked || p.StartedWith().Agent == "claude" && n.hasRunningSubagent(id)
}

// Called with Writes held. Never put a future mode into AppMode: approval,
// source authority and write-boundary checks read it during the current turn.
func (c conversationEditor) ApplyConversationEdit(ctx context.Context, id, mode, effort string) (string, error) {
	n := c.n
	st, _ := n.state.Get(id)
	if st.SegmentRetired() || st.IsSubagent() || st.Guest() != nil || st.GuestKind() != "" || st.RuntimeAssistant() || st.Origin() == originInbox || st.DispatchReadonly() && mode != "" || n.assistantOrigin(id) == originInbox {
		return "", sessionexec.Refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), map[string]any{"delivered": "none"})
	}
	if err := n.validAssistantSessionModes(ctx, id, mode, effort); err != nil {
		return "", err
	}
	p := n.localSessionProc(id)
	edit := nodeassistant.NewSettingsEdit(id, p, mode, effort, n.conversationAgent(id))
	return edit.AtBoundary(ctx, c, n.assistantExec().Life(), conversationRuntime{n, p, mode, st})
}

// conversationRuntime pins the process selected under the settings lock.
// A replacement cannot inherit a control request sent to the previous process.
type conversationRuntime struct {
	n    *Node
	proc *nodeassistant.Process
	mode string // the permission mode the edit asks for, "" for none
	st   record.View
}

func (r conversationRuntime) BarsCodexMode(ctx context.Context, execution modelswitch.Execution) bool {
	return r.mode == proto.ModeBypass && codex.ModeIsReadOnly(r.st.AppMode()) || r.n.codexMainBarred(ctx, execution, r.st, r.proc)
}

// EditBlocked does not count Codex's background terminals as work, unless the mode needs a new process: that one
// would kill them, and until then every send would be refused (nodeassistant.ErrOriginBusy).
func (r conversationRuntime) EditBlocked(id string) bool {
	p := r.proc
	r.n.mu.Lock()
	same := p == r.n.processes.Session(id)
	r.n.mu.Unlock()
	if !same {
		return true
	}
	if p != nil && p.OnlyTerminalsHold(r.mode) {
		p = nil // only what the conversation itself waits for is left to ask
	}
	return r.n.conversationEditBlocked(id, p)
}

func (r conversationRuntime) RetryEdit() {
	if r.proc != nil && r.proc.Alive() {
		r.n.settleSoon(r.proc)
	}
}

// The rest is this node to a change of an assistant conversation's settings (nodeassistant.SettingsHost).

func (c conversationEditor) WantedModes(id string, p *nodeassistant.Process) (mode, effort string) {
	n := c.n
	if p != nil {
		n = ownerOf(p, n)
	}
	mode, effort = n.modesOf(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.settings.Effort(id) == effortAuto {
		effort = effortAuto // the level in the transcript is what auto came to, not a new choice
	}
	return mode, effort
}

func (c conversationEditor) CheckGuest(p *nodeassistant.Process, mode string) (bool, error) {
	guest, _, _, _, _ := ownerOf(p, c.n).guests(nil).Resolve(p.ID(), p.StartedWith().Cwd)
	if guest && mode != "" && mode != proto.ModeDefault {
		return true, assistantguest.ErrAgent
	}
	return guest, nil
}

func (c conversationEditor) KeepConfirmed(p *nodeassistant.Process, mode, effort string, explicit bool) bool {
	n, id := ownerOf(p, c.n), p.ID()
	n.mu.Lock()
	if now := n.processes.Session(id); now != nil && now != p {
		n.mu.Unlock()
		return false
	}
	n.noteModesLocked(id, mode, effort)
	n.mu.Unlock()
	n.writeModes(id, p.StartedWith().Cwd, mode, effort, explicit, true)
	return true
}

func (c conversationEditor) KeepModes(id, mode, effort string, explicit bool) {
	c.n.noteModes(id, mode, effort)
	c.n.writeModes(id, "", mode, effort, explicit, true)
}

func (c conversationEditor) PreservePlanThen(id, before, mode string) {
	c.n.state.PreservePlanThen(id, before, mode)
}

func (c conversationEditor) SetAutoDegraded(id string, degraded bool) {
	c.n.setAutoDegraded(id, degraded)
}

func (c conversationEditor) ApplyCodexPick(ctx context.Context, id, mode, effort string) error {
	return c.n.checkCodexAssistantPick(ctx, id, mode, effort)
}

func (c conversationEditor) StopIdle(id string, p *nodeassistant.Process, inLife bool) (stopped, replaced bool) {
	if !inLife {
		unlock, ok := c.n.assistantExec().Life().TryTake(id)
		if !ok {
			return false, c.n.localSessionProc(id) != p
		}
		defer unlock()
	}
	if c.n.stopIdleAssistant(id, p) {
		c.n.forgetCacheWarm(id)
		return true, false
	}
	return false, c.n.localSessionProc(id) != p
}

func (c conversationEditor) EffortFingerprint(p *nodeassistant.Process, launcher string, model modelswitch.Execution) string {
	return ownerOf(p, c.n).executionFingerprint(launcher, executionOf(p, model))
}

func (c conversationEditor) NotifySettings(p *nodeassistant.Process) {
	if p == nil {
		c.n.notifySessions()
		return
	}
	ownerOf(p, c.n).notifySessions()
}

// modesEdit is one request to change session id's mode, effort or both, and where its caller learns the outcome.
type modesEdit struct {
	id, mode, effort string
	pending, changed *bool
	applied          *string // when the pick takes effect: "restart", "resume", "queued" ("" for now)
	queued           *recordwire.QueuedModel
}

func (e *modesEdit) markChanged() {
	if e.changed != nil {
		*e.changed = true
	}
}
func (e *modesEdit) appliedAs(kind string) {
	if e.applied != nil {
		*e.applied = kind
	}
}

func (n *Node) updateModesWithInput(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string, queued *recordwire.QueuedModel) error {
	if mode == "" && effort == "" {
		return nil
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	e := &modesEdit{id, mode, effort, pending, changed, appliedKind, queued}
	guest, room, kind, tools, cwd := n.guests(nil).Resolve(id, "")
	if guest {
		if strings.Contains(id, stream.SubagentSep) {
			return fmt.Errorf("guest subagent sessions do not support mode changes")
		}
		if sessionassistant.CheckGuestToolsForKind(kind, tools) != nil {
			if room {
				return assistantguest.ErrRoomRecord
			}
			return assistantguest.ErrAgent
		}
		if mode != "" && mode != "default" {
			return fmt.Errorf("guest sessions only support default permission mode")
		}
		policy := assistantguest.Policy(kind, tools, cwd)
		return n.updateAssistantModes(ctx, e, &policy, room)
	}
	if n.isAssistantSession(id) {
		return n.updateAssistantModes(ctx, e, nil, false)
	}
	if err := n.switching().Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	// A Codex thread on its app-server takes Codex's efforts, checked against its model (codex_effort.go).
	if c, t, ok := n.codexPool.EffortThreadCtx(ctx, id); ok {
		wait, err := n.codexPool.SetSettings(ctx, id, c, t, "", mode, effort)
		if err == nil && !wait {
			e.markChanged()
		}
		return err
	}
	return n.updateTerminalModes(ctx, e)
}

// inboxModes is a CLI with modes an Inbox conversation may not run in.
type inboxModes interface {
	refuseInboxMode(mode string) error
}

func (traexCLI) refuseInboxMode(mode string) error {
	if mode == proto.ModePlan {
		return sessionexec.Refusal(proto.CodeModesUnsupported, "TRAE CLI Inbox does not support plan mode", nil)
	}
	return nil
}
func (agyCLI) refuseInboxMode(mode string) error {
	if mode == proto.ModePlan || mode == "auto" {
		return fmt.Errorf("Antigravity Inbox does not support %s mode", mode)
	}
	return nil
}

// updateAssistantModes changes the settings of an assistant conversation, or of a guest's (guest is its policy).
func (n *Node) updateAssistantModes(ctx context.Context, e *modesEdit, guest *agentexec.GuestPolicy, room bool) error {
	id, mode, effort := e.id, e.mode, e.effort
	if err := n.validAssistantSessionModes(ctx, id, mode, effort); err != nil {
		return err
	}
	inbox := guest == nil && n.assistantOrigin(id) == originInbox
	// User edits share the input queue with headless sends. Internal launcher
	// restoration already owns its lifecycle and has no delivery receipt.
	if e.applied != nil && guest == nil && !inbox && !n.runtimeAssistant(id) {
		kind, err := n.assistantExec().EditConversationModes(ctx, conversationEditor{n}, id, mode, effort)
		if err != nil {
			return err
		}
		if kind != "" {
			e.appliedAs(kind)
			if e.pending != nil && kind == "queued" && effort != "" {
				*e.pending = true
			}
			e.markChanged()
			return nil
		}
	}
	agent := n.conversationAgent(id)
	if c, ok := n.cli(agent).(inboxModes); ok && inbox {
		if err := c.refuseInboxMode(mode); err != nil {
			return err
		}
	}
	if inbox && n.runtimeAssistant(id) {
		if err := (agyCLI{}).refuseInboxMode(mode); err != nil {
			return err
		}
	}
	hosted := n.runtimeAssistant(id) || guest != nil && (runtimeowner.SessionID(id) || n.runtimes.OwnerOf(id) != nil)
	if p := n.localSessionProc(id); !hosted || p.TakesSettings() {
		if guest != nil {
			agent = ""
		}
		// The caller has the conversation to itself, as a launcher switch does.
		err := nodeassistant.NewSettingsEdit(id, p, mode, effort, agent).AtOnce(ctx, conversationEditor{n})
		if err == nil {
			e.markChanged()
		}
		return err
	}
	prevMode := n.modeBeforePlan(id, mode)
	mode, autoDegraded, err := n.updateRuntimeModes(ctx, id, mode, effort, guest, room, inbox)
	if err != nil {
		return err
	}
	n.state.PreservePlanThen(id, prevMode, mode)
	n.noteModes(id, mode, effort)
	n.writeModes(id, "", mode, effort, true, true)
	if autoDegraded || e.mode != "" {
		n.setAutoDegraded(id, autoDegraded)
	}
	n.notifySessions()
	e.markChanged()
	return nil
}

// modeBeforePlan is the mode a pick of plan mode leaves, "" for any other pick.
func (n *Node) modeBeforePlan(id, mode string) (prev string) {
	if mode == proto.ModePlan {
		prev, _ = n.modesOf(id)
	}
	return prev
}

// updateRuntimeModes asks the runtime that hosts session id for the change. It returns the mode to record, "" for
// none, and whether the runtime took Full access in place of auto. A runtime that is away or did not answer changes
// nothing about an ordinary conversation's pick: its next message carries it.
func (n *Node) updateRuntimeModes(ctx context.Context, id, mode, effort string, guest *agentexec.GuestPolicy, room, inbox bool) (applied string, degraded bool, err error) {
	readonly := func() bool { return guest == nil && n.isReadonlyProtected(nil, id) }
	requested := mode
	h, label, _ := n.runtimes.Belongs(id)
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	if h == nil && (inbox || guest != nil) {
		return "", false, n.runtimeAway(ctx, cmp.Or(label, st.Launcher()))
	}
	if mode != "" && readonly() {
		return "", false, modelpool.ReadonlyModesRefused(ctx)
	}
	if h != nil {
		if mode, degraded, err = n.askRuntimeModes(ctx, h, st, id, mode, effort, guest, room, inbox); err != nil {
			return "", false, err
		}
	}
	if (requested != "" || mode != "" && mode != proto.ModeDefault) && readonly() {
		return "", false, modelpool.ReadonlyModesRefused(ctx)
	}
	return mode, degraded, nil
}

func (n *Node) askRuntimeModes(ctx context.Context, h *runtimeowner.Conn, st record.View, id, mode, effort string, guest *agentexec.GuestPolicy, room, inbox bool) (applied string, degraded bool, err error) {
	if guest != nil && !n.runtimeSupportsGuest(h) {
		return "", false, assistantguest.ErrAgent
	}
	if inbox && !n.runtimeSupportsInbox(h) {
		return "", false, sessionexec.Refusal("launcher_incompatible", i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
			map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"})
	}
	params := map[string]any{"session_id": id, "permission_mode": mode, "effort": effort, "assistant": true}
	var cwd string
	if guest != nil {
		if err := n.guestPaths(nil).ValidateRuntimePolicy(room, string(guest.Kind), guest.Tools, guest.Cwd); err != nil {
			return "", false, err
		}
		guest.Kind, cwd = agentexec.GuestPolicyKind(sessionassistant.GuestRuntimeKind(string(guest.Kind))), guest.Cwd
		params["permission_mode"] = "default"
		if env := n.guestEnvForRuntime(h); env != nil {
			params["env"] = env
		}
	} else {
		cwd = n.runtimeAssistantCwd(id, "", st)
		if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
			params["env"] = env
		}
	}
	_, enforceRO, _, err := n.readonlyCallGate(ctx, h, id, record.View{}, h.CurrentProfileGen(), h.CurrentCapGen(), false, params["permission_mode"].(string), false, true)
	if err != nil {
		return "", false, err
	}
	if err := n.limitTurnParams(ctx, h, id, st.Launcher(), params, enforceRO, true); err != nil {
		return "", false, err
	}
	if inbox {
		token := randHex(16)
		defer n.runtimes.AbortOriginStart(n.runtimes.BeginOriginStart(h, token, originInbox, st.Launcher(), cwd, id))
		params["origin"], params["origin_token"], params["inbox_policy"] = originInbox, token, n.inboxRuntimePolicy(cwd)
	}
	var started *runtimereg.PendingToken[*runtimeowner.Conn]
	if guest != nil {
		token := randHex(16)
		started = n.runtimes.BeginGuestStart(h, token, string(guest.Kind), guest.Tools, st.Launcher(), cwd, st.GuestRoomID(), id)
		defer n.runtimes.AbortGuestStart(started)
		params["guest_policy"], params["guest_token"] = guest, token
	}
	if mode != "" {
		n.setRuntimeModeAck(id, h, "") // a switch in flight confirms nothing until the runtime answers (#25843)
	}
	reply, enforced, err := n.callSessionModes(ctx, h, params)
	if err != nil && !inbox && guest == nil && mode == "auto" && h.Traits().AutoMayBypass && agentBehind(h).refusedAuto(err) {
		params["permission_mode"] = proto.ModeBypass
		if reply, enforced, err = n.callSessionModes(ctx, h, params); err == nil {
			reply = cmp.Or(reply, proto.ModeBypass)
		}
	}
	if guest != nil && err != nil {
		if attested, ok := n.runtimes.AbortGuestStartIfUnattested(started); ok && attested != "" {
			n.closeUnattestedRuntimeSession(ctx, h, attested)
		}
		return "", false, err
	}
	if err != nil && (inbox || runtimeextras.RPCCode(err) == "readonly_unsupported" || runtimeextras.RPCCode(err) == proto.CodeModesUnsupported) {
		return "", false, err
	}
	if guest != nil && modelpool.GuestModeEscalation(reply) {
		n.state.RevokeGuest(id, string(guest.Kind), "")
		n.closeUnattestedRuntimeSession(ctx, h, id)
		return "", false, errors.New("guest runtime session escalated permission mode")
	}
	if guest == nil && n.isReadonlyProtected(nil, id) {
		// An unchanged reply confirms the lock. Never cache it as a new mode.
		h.ClearPendingPlanMode(id)
		n.setRuntimeModeAck(id, h, "")
		if !modelpool.ReadonlyModesReplyAllowed(mode, reply, enforced) {
			return "", false, modelpool.ReadonlyModesRefused(ctx)
		}
		return "", false, nil
	}
	if err != nil {
		return mode, false, nil
	}
	mode, degraded = modelpool.ReconcileRuntimeMode(reply, mode, mode, inbox, guest != nil)
	if mode != "" {
		h.ClearPendingPlanMode(id)
		if guest == nil {
			n.setRuntimeModeAck(id, h, mode) // what the runtime answered it applies (#25843)
		}
	}
	return mode, degraded, nil
}

func (n *Node) callSessionModes(ctx context.Context, h *runtimeowner.Conn, params map[string]any) (reply, enforced string, err error) {
	id, mode := params["session_id"].(string), params["permission_mode"].(string)
	wire := rawMap(rawJSON(params))
	enforce, _ := wire["enforce_readonly"].(bool)
	sandbox, _ := wire["readonly_sandbox"].([]any)
	_, enforce, st, err := n.readonlyCallGate(ctx, h, id, record.View{}, 0, 0, enforce || len(sandbox) > 0, mode, true, true)
	if err != nil {
		return "", "", err
	}
	if owner := n.runtimes.OwnerOf(id); enforce && owner != nil && owner != h {
		return "", "", termflow.ReadonlyStartUnsupported()
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(h))
	defer cancel()
	var res struct {
		PermissionMode string `json:"permission_mode"`
	}
	enforced = h.EnforcedReadonlyMode(st.Launcher())
	err = h.Peer().Call(ctx, "session.modes", params, &res)
	return res.PermissionMode, enforced, err
}

// updateTerminalModes changes the settings of an ordinary session: a Claude Code in a terminal, a plugin's session or
// one that has stopped.
func (n *Node) updateTerminalModes(ctx context.Context, e *modesEdit) error {
	id, mode, effort := e.id, e.mode, e.effort
	if err := validModes(mode, effort); err != nil {
		return err
	}
	if mode != "" && n.isReadonlyProtected(nil, id) {
		return modelpool.ReadonlyModesRefused(ctx)
	}
	if n.identityReader().Path(id) != "" || n.traexPath(id) != "" { // not driven through an app-server: no way to set either
		return sessionexec.Refusal("modes_unsupported", "Codex / TRAE CLI 的会话不支持在手机上改权限模式和思考强度", nil)
	}
	if e.queued == nil && mode == "" {
		if handled, err := n.ccPluginSetSettings(ctx, id, "", effort); handled {
			if err == nil {
				n.noteModes(id, "", effort)
				n.notifySessions()
				e.markChanged()
			}
			return err
		}
	}
	if e.queued == nil {
		unlock, err := n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
		if err != nil {
			return err
		}
		defer unlock()
		defer n.books().Picks().Input().Take(id)()
	}
	applied := false // an earlier part of the request took effect: a later failure is a partial one
	fail := func(err error) error {
		if applied {
			return partialModesErr(err)
		}
		return err
	}
	if mode == proto.ModeBypass {
		restarts, answered, err := n.bypassByRestart(ctx, e)
		if err != nil || answered {
			return err
		}
		if restarts {
			applied, mode = true, ""
			if effort == "" {
				e.markChanged()
				return nil
			}
		}
	} else if mode != "" {
		now, _ := n.modesOf(id)
		applied = n.switching().CallOffRestart(id, mode, now)
	}
	pane, err := n.terminalRoutes().PaneFor(ctx, id)
	if !applied && (err != nil || n.paneProcessStopped(ctx, id, pane)) {
		if answered, err := n.saveForResume(ctx, e); err != nil || answered {
			return err
		}
	}
	if err != nil {
		return fail(n.noPaneForModes(id))
	}
	if mode != "" && e.queued == nil {
		kind, err := n.terminalEdits().DeferTerminalMode(ctx, id, pane, mode, applied)
		if err != nil {
			return err
		}
		if kind != "" {
			e.appliedAs(kind)
			applied, mode = true, ""
		}
	}
	if mode != "" {
		prevMode := n.modeBeforePlan(id, mode)
		stopDriving := n.driveModes(id)
		pressed, err := n.drivePermission(ctx, id, pane, mode)
		stopDriving()
		applied = applied || pressed
		if err != nil {
			return fail(err)
		}
		n.state.PreservePlanThen(id, prevMode, mode)
		n.noteModes(id, mode, "")
		n.FollowClaudeResumeMode(id, mode, true) // a herdr restore resumes it in the owner's pick (#18250)
	}
	if effort != "" {
		if e.queued != nil {
			if _, err := n.terminalEdits().InputReady(ctx, id, pane, e.queued); err != nil {
				return err
			}
		}
		if c, ok := n.outsideClaude(id); ok && c.Status == "waiting" { // a dialog holds it, not a turn (as a send to it is refused)
			return fail(sessionexec.Refusal(screen.DialogOpen, termflow.DialogMessage, nil))
		} else if ok && c.Status == "busy" {
			return fail(sessionexec.Refusal("agent_busy", "Agent 正在工作，这一轮结束后再改思考强度", nil))
		}
		if err := n.terminalEdits().SetTerminalEffort(ctx, id, pane, effort, e.pending, e.queued != nil); err != nil {
			return fail(err)
		}
		applied = true
	}
	if applied {
		e.markChanged()
	}
	if e.queued == nil {
		n.notifySessions()
	}
	return nil
}

// bypassByRestart takes a pick of Allow All for a claude that has no bypass flag: no key reaches it, so it is
// restarted in it once its turn is over (sessionexec/switchflow, #6476). With restarts and answered false the pick goes on
// as any other; answered says the session had stopped and keeps it for its next Resume.
func (n *Node) bypassByRestart(ctx context.Context, e *modesEdit) (restarts, answered bool, err error) {
	canBypass, known := n.canBypassKnownIn(nil, e.id, nil)
	if canBypass {
		return false, false, nil
	}
	if err := n.switching().Restartable(ctx, e.id); err != nil {
		switch code := runtimeextras.RPCCode(err); {
		case code == proto.CodeModesOnComputer:
			return false, false, err
		case known && code != proto.CodeModesNotRunning:
			// We confirmed the running claude process has no bypass flag and cannot be restarted automatically;
			// do not press shift+tab blindly through the cycle.
			return false, false, sessionexec.Refusal(proto.CodeModesBypassUnavailable, "「全部放行」只能在新开 Agent 时选，运行中切不过去", nil)
		}
		return false, false, nil // not running: kept for its next Resume, or refused with modes_not_running
	}
	if !known {
		if canBypass, _ = n.canBypassKnownIn(ctx, e.id, nil); canBypass {
			return false, false, nil
		}
	}
	if err := n.switching().QueueRestart(ctx, e.id, e.mode, modelpool.ErrRestartProcessUnknown); err != nil {
		if errors.Is(err, modelpool.ErrRestartProcessUnknown) {
			if pane, paneErr := n.terminalRoutes().PaneFor(ctx, e.id); paneErr == nil && n.paneProcessStopped(ctx, e.id, pane) {
				if answered, saveErr := n.saveForResume(ctx, e); saveErr != nil || answered {
					return false, answered, saveErr
				}
			}
		}
		return false, false, err
	}
	e.appliedAs("restart")
	return true, false, nil
}

// saveForResume keeps the request for the next Resume of a Claude Code that has stopped, and says whether it did.
func (n *Node) saveForResume(ctx context.Context, e *modesEdit) (bool, error) {
	saved, changed, err := n.saveStoppedClaudeSettings(ctx, e.id, "", e.mode, e.effort)
	if saved && err == nil {
		e.appliedAs("resume")
		if changed {
			e.markChanged()
		}
	}
	return saved, err
}

func (n *Node) stoppedClaudeLauncherOK(launcher string) bool {
	if launcher == "" {
		return true
	}
	if desktopLauncher(launcher) {
		return false
	}
	if h, _ := n.startRuntime(launcher); h != nil {
		return false
	}
	if l, ok := n.managed.Launcher(launcher); ok {
		a := l.AgentType()
		return a == "" || a == "claude"
	}
	return string(agentexec.FamilyForName(launcher)) == "claude"
}

// saveStoppedClaudeSettings records permission_mode, model and/or effort picks on a stopped Claude Code terminal
// session so they take effect on its next Resume or send-triggered start.
func (n *Node) saveStoppedClaudeSettings(ctx context.Context, id, model, mode, effort string) (saved, changed bool, err error) {
	model = strings.TrimSpace(model)
	notOrdinary := func() bool {
		guest, _, _, _, _ := n.guests(nil).Resolve(id, "")
		return guest || n.isAssistantSession(id) || n.runtimeAssistant(id)
	}
	if !validID(id) || model == "" && mode == "" && effort == "" || notOrdinary() {
		return false, false, nil
	}
	if _, outside := n.outsideClaude(id); outside || n.externalCodex(id) || n.identityReader().Path(id) != "" || n.traexPath(id) != "" {
		return false, false, nil
	}
	if h, _, known := n.runtimes.Belongs(id); h != nil || known {
		return false, false, nil
	}
	if err := n.switching().Refusal(id); err != nil || n.state == nil {
		return false, false, err
	}
	if err := n.awaitStateLoaded(ctx); err != nil || notOrdinary() {
		return false, false, err
	}
	st, had := n.state.Get(id)
	if had && !n.stoppedClaudeLauncherOK(st.Launcher()) || st.Launcher() == "" && n.TranscriptPath(id) == "" {
		return false, false, nil
	}
	if mode != "" || effort != "" {
		if err := validModes(mode, effort); err != nil {
			return false, false, err
		}
	}
	storedModel, err := n.stoppedModel(ctx, st.Launcher(), model)
	if err != nil {
		return false, false, err
	}
	prevMode, prevEffort := n.modesOf(id)
	changed = modelpool.NewStoppedChoice(prevMode, prevEffort, n.pickedModel(id), st.Model()).ChangedBy(mode, effort, model, storedModel)
	modeAt, cwd := time.Now().UnixNano(), ""
	if !had {
		if cwd = n.sessionCwd(id); cwd == "" {
			cwd = n.metaOf(id).Tail().Cwd
		}
	}
	if !n.state.SaveStoppedChoice(id, cwd, had, recordwire.StoppedChoice{Mode: mode, PrevMode: prevMode, Effort: effort, RequestedModel: model, StoredModel: storedModel, ModeAt: modeAt}) && had {
		return false, false, nil
	}
	n.books().Switches().Restarts().Drop(id)
	if mode != "" || effort != "" {
		n.noteModes(id, mode, effort)
	}
	if storedModel != "" {
		n.noteModel(id, storedModel, n.transcriptModel(id))
	} else if model != "" {
		n.mu.Lock()
		n.settings.ClearModelPick(id)
		n.mu.Unlock()
	}
	if mode != "" && had {
		n.FollowClaudeResumeMode(id, mode, true)
	}
	sessionlist.ForgetOfflineScan()
	n.notifySessions()
	n.logf("session %s: not running; recorded mode=%q effort=%q model=%q to apply on next start", id, mode, effort, model)
	return true, changed, nil
}

// stoppedModel is the model to record for a pick on a stopped session of launcher, "" for the launcher's default.
func (n *Node) stoppedModel(ctx context.Context, launcher, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	if _, err := modelswitch.ModelCommand(model); err != nil || modelswitch.IsDefaultAlias(model) {
		return "", err
	}
	if launcher == "" {
		return model, nil
	}
	resolved, err := n.launcherConfig().ResolveClaudeModelArg(ctx, launcher, model)
	if err != nil || resolved == "" {
		return "", err
	}
	_, err = modelswitch.ModelCommand(resolved)
	return resolved, err
}

func partialModesErr(err error) error {
	return modelpool.PartialModesErr(err, sessionexec.DeliveredUnknown, termflow.NotDelivered)
}
func (n *Node) noPaneForModes(id string) error {
	if _, outside := n.outsideClaude(id); outside {
		return sessionexec.Refusal(proto.CodeModesOnComputer, i18n.T(i18n.Default, "rpc-errors.modes_on_computer"), nil)
	}
	return sessionexec.Refusal(proto.CodeModesNotRunning, i18n.T(i18n.Default, "rpc-errors.modes_not_running"), nil)
}
func tuiMode(screen string) string { return modelpool.TuiMode(screen) }

type boxState struct {
	text           string // the box's text as shown ("" for none)
	draft          bool   // nothing may be typed into the box: its text is typed, or may be
	seen           bool   // the box was found on a read with colors (nothing hides it)
	plain, unclear bool
}

func (n *Node) claudeBox(ctx context.Context, pane string, probe bool) (boxState, error) {
	if !n.plainScreen(pane) {
		if s, err := n.ReadPaneANSI(ctx, pane, "visible", 60); err == nil {
			if in := screen.ClaudeInput(s); in.Box {
				return boxState{text: in.Text, draft: in.Draft, seen: true}, nil
			}
		}
	}
	plain, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return boxState{}, err
	}
	text, shown := inputbox.Text(plain)
	if shown && inputbox.Empty(text) {
		return boxState{text: text}, nil
	}
	if !probe || !n.plainScreen(pane) { // a herdr box is probed for a message only (checkPaneReady)
		return boxState{text: text, draft: true, plain: true}, nil
	}
	b, _ := n.probedBox(ctx, pane, text)
	return b, nil
}
func (n *Node) probedBox(ctx context.Context, pane, text string) (boxState, error) {
	switch v, probed, err := n.probeClaudeBox(ctx, pane, text); {
	case !probed:
		return boxState{text: text, draft: true, plain: true}, nil
	case err != nil:
		return boxState{text: text, draft: true, unclear: true}, err
	case v == inputbox.Suggestion():
		return boxState{text: text}, nil
	case v == inputbox.Draft():
		return boxState{text: text, draft: true}, nil
	}
	return boxState{text: text, draft: true, unclear: true}, nil
}
func (b boxState) box() modelpool.Box {
	return modelpool.NewBox(b.text, b.draft, b.seen, b.plain, b.unclear)
}

func (n *Node) terminalAwaitingInput(id string) bool {
	return n.WaitsForInput(id) || n.hasPendingInteraction(id)
}
