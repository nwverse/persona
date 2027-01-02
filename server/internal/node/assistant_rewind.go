package node

import (
	"cmp"
	"context"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// rewindAssistant handles session.rewind for headless Assistant conversations. The caller holds n.execution().Writes().Take(id).
func (n *Node) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	guest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	if err := o.request().Check(st, guest, n.sessionFlags().Visitor(id), n.assistantOrigin(id) == originInbox); err != nil {
		return nil, err
	}
	if n.runtimeAssistant(id) {
		return n.rewindRuntimeAssistant(ctx, id, o)
	}
	rewinder, ok := n.cli(n.assistantConversationAgent(ctx, id, st)).(assistantRewinder)
	if !ok {
		return nil, nodeassistant.UnsupportedRewind()
	}
	return rewinder.rewindAssistant(ctx, id, o)
}

// assistantRewinder is a CLI whose conversations can be rewound while they run as processes of the node's own.
type assistantRewinder interface {
	rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error)
	// rewindsRow says whether a listed row of the node's can be rewound, and whether to any point of it. It never waits.
	rewindsRow(s *proto.Session, st record.View, pass *listRound) (supported, anyPoint bool)
}

// A planner accepts a stable item id for a read-only preview.
type rewindPlanner interface{ plansRewind() }

func (claudeCLI) plansRewind() {}

func (n *Node) rewindRuntimeAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	s, h, ok := n.runtimes.RowOf(id)
	if !ok {
		var label string
		h, label, _ = n.runtimes.Belongs(id)
		if h == nil {
			return nil, n.runtimeAway(ctx, label)
		}
	}
	supported := h.Facts().Hello().Caps.Rewind
	if err := o.request().CheckRuntime(s, true, supported, strings.Contains(id, stream.SubagentSep), n.runtimes.Compacting(id)); err != nil {
		return nil, err
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	roGen, roCapGen := h.CurrentProfileGen(), h.CurrentCapGen()
	rewindRO, roErr := n.readonlyActionGate(ctx, h, id, roGen, roCapGen, false, false, nil, st.Launcher(), false)
	if roErr != nil {
		return nil, roErr
	}
	cwd := n.runtimeAssistantCwd(id, "", st)
	params := o.runtimeParams(id, RestoreConversation)
	params["assistant"] = true
	if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
		params["env"] = env
	}
	cctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	if rewindRO {
		if _, err := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, true, false, params, st.Launcher(), true); err != nil {
			return nil, err
		}
	} else if err := n.limitTurnParams(cctx, h, id, st.Launcher(), params, false, true); err != nil {
		return nil, err
	}
	if h.WriteSupport().Confines() && st.IsMain() && st.RuntimeAssistant() && st.Origin() != originInbox && st.Guest() == nil {
		if err := n.applyRuntimeWriteProfile(cctx, h, id, cwd, st, params); err != nil {
			return nil, err
		}
	}
	res, err := n.callRuntimeRewind(cctx, h, id, params, roGen, roCapGen, rewindRO, st.Launcher())
	if err != nil {
		return nil, err
	}
	n.ResetRewindContext(id, false)
	return res, nil
}

func (n *Node) assistantConversationAgent(ctx context.Context, id string, st record.View) string {
	p := n.processes.Session(id)
	if p != nil && p.StartedWith().Agent != "" {
		return p.StartedWith().Agent
	}
	if a := n.conversationAgent(id); a != "" {
		return a
	}
	if st.Launcher() != "" {
		if a, err := n.assistantAgent(ctx, st.Launcher()); err == nil && a != "" {
			return a
		}
	}
	return "claude"
}

func (n *Node) rewinds() nodeassistant.Rewinds {
	return n.seat().Rewinds(n.state, n.processes.Recoveries(), n.assistantExec(), settleFor(), keeperStopGrace, keeperKillWait)
}

func (n *Node) RewindActivity(p *nodeassistant.Process) bool {
	return n.hasRunningSubagent(p.ID()) || n.flow.InFlight(p.ID())
}

func (n *Node) FreshClaudeVersion(ctx context.Context) string {
	return n.claudeV.last.Fresh(ctx, claudeVersionOf)
}

func (n *Node) RewindDirectory(f *transcript.File) string {
	return sessionexec.AssistantProjectOf(n.home, filepath.Base(filepath.Dir(f.Where())))
}

// ResetRewindContext makes the next input carry a full snapshot. Only
// Claude keeps a warm copy of the prompt.
func (n *Node) ResetRewindContext(id string, clearWarm bool) {
	if clearWarm {
		n.forgetCacheWarm(id)
	}
	n.processes.ForgetTurnContext(id)
}

func (c claudeCLI) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	n := c.n
	defer n.assistantExec().Life().Take(id)()
	cut, err := n.rewinds().Claude(ctx, id, o.request(), n)
	if err != nil {
		return nil, err
	}
	mu := n.output().Lock(id)
	mu.Lock()
	f, span, ok := cut.Apply()
	if ok {
		n.applyRewound(id, f, span)
	}
	mu.Unlock()
	n.emitDelta(id, "")
	n.notifySessionsSoon()
	return cut.Answer(span, func(f *transcript.File, items []proto.Item) {
		_, _ = n.toolViews.attach(id, items, false, f), n.ttft.annotate(id, items, false)
	}), nil
}

func (n *Node) prepareClaudePendingRewind(ctx context.Context, id string, p *nodeassistant.Process) (spawnRound, bool, string, string, error) {
	anchor, fresh, backup, original, err := n.rewinds().PrepareClaude(ctx, id, p, n, n.TranscriptPath)
	if err == nil && fresh && original != "" {
		n.mu.Lock()
		n.localTranscripts.Paths().Delete(id)
		n.transcriptMetaCache.Metas().Delete(original)
		n.localTranscripts.Files().Delete(id)
		n.mu.Unlock()
		sessionlist.ForgetOfflineScan()
	}
	return spawnRound{anchor: anchor, rewind: anchor != ""}, fresh, backup, original, err
}

func (n *Node) restorePendingRewindReset(id, origPath, backupPath string) {
	if nodeassistant.RestoreReset(origPath, backupPath) {
		n.mu.Lock()
		n.localTranscripts.Paths().Delete(id)
		n.localTranscripts.Files().Delete(id)
		n.mu.Unlock()
	}
}

func (n *Node) ApplyPersistedRewind(id string, f *transcript.File) {
	if nodeassistant.ApplyPersistedRewind(n.state, id, f) {
		path := f.Where()
		n.mu.Lock()
		n.metadata().RewindLocked(path, f)
		n.mu.Unlock()
	}
}

func (n *Node) guestRewindForbidden(id, cwd string, st record.View, pass *listRound) bool {
	if st.Guest() != nil || st.GuestKind() != "" || n.guestPaths(pass).RoomFor(st.GuestKind(), st.Cwd()) {
		return true
	}
	isGuest, _, _, _, _ := n.guests(pass).Lookup(id, cmp.Or(cwd, st.Cwd()), false)
	return isGuest
}

func (n *Node) assistantRewindForbidden(id, cwd string, st record.View, pass *listRound) bool {
	if st.SegmentRetired() || st.Origin() == originInbox || n.assistantOrigin(id) == originInbox {
		return true
	}
	return n.guestRewindForbidden(id, cwd, st, pass)
}

// rewindsRow goes by the version of the live process, the cached one of the CLI or the transcript's (it never shells out
// during listing).
func (c claudeCLI) rewindsRow(s *proto.Session, st record.View, pass *listRound) (supported, anyPoint bool) {
	n, id := c.n, s.SessionID
	if n.assistantRewindForbidden(id, s.Cwd, st, pass) {
		return false, false
	}
	version := ""
	if p := n.processes.Session(id); p != nil && p.Alive() {
		version, _, _ = p.RewindState()
	}
	if version == "" {
		version = n.claudeV.cached()
	}
	if version == "" {
		if path := n.transcriptPathIn(id, pass); path != "" {
			n.mu.Lock()
			version = n.transcriptMetaCache.Metas().Value(path).Tail().Version
			n.mu.Unlock()
		}
	}
	return nodeassistant.ClaudeRewindCaps(version, n.execution().LosesRewinds())
}

// assistantRewindCaps sets rewind/edit_in_place capabilities on headless Assistant rows during decorateIn (#18238).
func (n *Node) assistantRewindCaps(s *proto.Session, st record.View, pass *listRound) {
	if s.PaneID != "" || s.SourceKind != "" || !n.isAssistantSessionIn(s.SessionID, pass) {
		return
	}
	supported, anyPoint := false, false
	if rewinder, ok := n.cli(s.Agent).(assistantRewinder); ok {
		supported, anyPoint = rewinder.rewindsRow(s, st, pass)
	}
	nodeassistant.DecorateRewind(n.assistantExec(), s, st, supported, anyPoint)
}

// runtimeRewindCaps narrows rewind capabilities on runtime rows in sessions.go so listed capabilities
// match rewind/rewindAssistant rules without mutating shared capabilities pointers from normalizeRuntimeSessions.
func (n *Node) runtimeRewindCaps(s *proto.Session, st record.View, isAssistant bool, pass *listRound) {
	if s == nil || s.Capabilities == nil {
		return
	}
	assistantRow := isAssistant || (st.RuntimeAssistant() && st.Pane() == "") || (identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent())
	disableRewind := false
	if assistantRow {
		disableRewind = s.IsSubagent || s.Archived || n.assistantRewindForbidden(s.SessionID, s.Cwd, st, pass)
	} else {
		disableRewind = n.guestRewindForbidden(s.SessionID, s.Cwd, st, pass)
	}
	s.Capabilities = runtimeextras.NarrowRewind(s.Capabilities, disableRewind, assistantRow)
}

// sessionBranchSubtree returns the items of one abandoned Claude JSONL subtree (session.branch_subtree RPC).
func (n *Node) sessionBranchSubtree(id, rootUUID string, foldWork bool) (map[string]any, error) {
	subtree, err := nodeassistant.BranchSubtree(n, id, rootUUID, foldWork)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"root_uuid": subtree.RootUUID(),
		"items":     subtree.Items(),
		"partial":   subtree.Partial(),
	}, nil
}

// persistedRewindLines returns rewound line UUIDs for a transcript path when a persisted rewind survived restart
// before n.file(id) was explicitly opened.
func (n *Node) persistedRewindLines(path string) []string {
	if n.state == nil {
		return nil
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if !validID(id) {
		return nil
	}
	st, ok := n.state.Get(id)
	if !ok || !st.HasRewound() {
		return nil
	}
	f, err := n.files().Load(id)
	if err != nil {
		return nil
	}
	return f.RewoundLines()
}

// SendHeld gives conversation id the messages a rewind took back, in order: the first starts it again from the rewind point, the
// others wait in Claude Code's queue as before. Every send comes through here first (admitAssistant), so a newer message waits for
// them. It ends with n's connection, whatever ctx is. While any is left to send it says so, and tries them again by itself.
func (n *Node) SendHeld(ctx context.Context, id string) error {
	return n.assistantExec().ReplayHeld(ctx, n.serveCtx, n.state, n.peer, id, n.TranscriptPath, n)
}

// DeliverHeld re-enters admission with the original client identity and skill owner.
func (n *Node) DeliverHeld(ctx context.Context, id string, m assistantwire.RewindHeld) error {
	launcher, execution, err := n.recoveryExecution(ctx, id)
	if err = cmp.Or(ctx.Err(), err); err != nil { // its time is up, or it cannot start now
		return err
	}
	ctx = context.WithValue(runtimeextras.WithInput(ctx, runtimeextras.InputNamed(string(m.ClientMsgID), m.OnceID), runtimeextras.WithClientMsgID), taskInputKey{}, true) // it may name files, as it did
	if m.Supervision {
		ctx = sessionassistant.WithSupervision(ctx)
	}
	_, err = n.admitAssistant(localext.WithOwner(ctx, m.SkillOwner), assistantMessage{id: id, launcher: launcher, text: m.Text, images: m.Images}, execution)
	return err
}

// previewRewind answers session.rewind_preview. It is a method of its own, not a flag of session.rewind, so that a node
// that does not know it refuses instead of rewinding. It changes nothing and takes no lock.
func (n *Node) previewRewind(ctx context.Context, id, target string) (assistantwire.RewindPreview, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return assistantwire.RewindPreview{}, err
	}
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(id)
	}
	refused := n.execution().LosesRewinds() || !n.isAssistantSession(id) || n.runtimeAssistant(id) || n.sessionFlags().Visitor(id) || st.Visitor() ||
		n.assistantRewindForbidden(id, st.Cwd(), st, nil)
	var planner rewindPlanner
	if !refused {
		planner, _ = n.cli(n.assistantConversationAgent(ctx, id, st)).(rewindPlanner)
	}
	if planner == nil {
		return assistantwire.RewindPreview{}, rewindError(rewindUnsupported, "This conversation does not support rewinding to this point.")
	}
	f, err := n.files().Open(id)
	if err != nil {
		return assistantwire.RewindPreview{}, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	n.output().Refresh(id, f) // the lines it reads are pushed, not lost to the clients watching
	p := n.processes.Session(id)
	return nodeassistant.RewindTo(target, "", 0, nil).Preview(f, p, p != nil && p.Alive() && n.RewindActivity(p))
}

func init() {
	register(&nodeBindings, assistantwire.DeviceSessionRewindPreview, func(n *Node, t *Methods) {
		BindSession(t, assistantwire.DeviceSessionRewindPreview, func(ctx context.Context, a Admission, p assistantwire.RewindPreviewParams) (assistantwire.RewindPreview, error) {
			return n.previewRewind(ctx, a.SessionID(), string(p.TargetItemID))
		})
	})
}
