package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
)

type workspaceRuntimeKey struct{}

func (n *Node) workspaceRuntime(h *runtimeConn, launcher string) bool {
	return h != nil && agy.IsBuiltinRuntimeLauncher(h.id(), launcher) && h.agent() == launcher && h.assistant() && !h.isDaemon() && !h.remoteAgent() && (n.isBuiltinAgyRuntime(h) || h.localAgyRuntime())
}

func (n *Node) segmentOps() nodeassistant.Segments {
	return nodeassistant.NewSegments(n.assistantExec(), &n.processes, n.recoveries(), n)
}

func (n *Node) assistantSegment(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return nil, errors.New("invalid segment parameters")
	}

	id, _ := p["session_id"].(string)
	epoch := nodeassistant.SegmentEpochParam(p["segment_epoch"])
	switch method {
	case "assistant.segment.retire":
		return n.segmentOps().Retire(ctx, n.state, id, epoch, nodeassistant.SegmentEpochParam(p["superseded_at_epoch"]))
	case "assistant.segment.restore":
		return n.segmentOps().Restore(ctx, n.state, id, epoch)
	}
	launcher, _ := p["launcher"].(string)
	if method != "assistant.segment.check" {
		if _, workspace := p["empty_prepare"]; workspace {
			h := n.assistantRuntime(launcher)
			if !n.workspaceRuntime(h, launcher) {
				return nil, errors.New("workspace runtime unavailable")
			}
			ctx = context.WithValue(ctx, workspaceRuntimeKey{}, h)
		}
		return n.segmentOps().Request(ctx, method, p, n.state, &n.echoes, n.handleMethod, n.guestPaths(nil).OwnerPath)
	}
	agent := ""
	runtime := n.assistantRuntime(launcher)
	if runtime == nil {
		if provider, known := n.managed.Launcher(launcher); n.ownSegments(launcher) {
			agent = launcher
		} else if known {
			agent = provider.AgentType()
		} else if !proto.IsExternalLauncher(launcher) {
			agent = n.segmentShellAgent(ctx, launcher)
			if _, ok := n.cli(agent).(segmentRuntime); ok {
				runtime = n.assistantRuntime(launcher) // the probe has found whose launcher it is
			}
		} else {
			var err error
			if agent, err = n.assistantAgent(ctx, launcher); err != nil {
				return nil, err
			}
		}
	}
	var backend nodeassistant.SegmentBackend
	if h := runtime; h != nil {
		h.mu.Lock()
		runtimeName := h.hello.Runtime
		agent = cmp.Or(h.hello.Agent, runtimeName)
		for _, l := range h.hello.Launchers {
			if l.Name == launcher && l.Agent != "" {
				agent = l.Agent
				break
			}
		}
		h.mu.Unlock()
		backend = nodeassistant.RuntimeSegment(agent, launcher, runtimeName, h.supervisionPolicy(), n.workspaceRuntime(runtime, launcher) && agent == launcher)
	} else {
		backend = nodeassistant.LocalSegment(agent, launcher, n.ownSegments(agent))
	}
	resume, _ := p["resume_session"].(string)
	return backend.Check(ctx, resume, func(id string) bool {
		r, ok := n.cli(agent).(segmentRuntime)
		return ok && r.resumesSegment(ctx, runtime, launcher, id)
	})
}

// preparesSegments is a CLI the node prepares and retires segments of in processes of its own.
type preparesSegments interface{ preparesSegments() }

func (claudeCLI) preparesSegments() {}
func (codexCLI) preparesSegments()  {}

func (n *Node) ownSegments(agent string) bool {
	_, ok := n.cli(agent).(preparesSegments)
	return ok && agent != ""
}

// segmentShellAgent is what a launcher runs that is neither a runtime's, managed nor external. Unlike assistantAgent an
// unrecognized name has none, so it is refused, while a Claude Code or Codex wrapper found in the shell or on PATH stays
// one to switch to when a probe fails or names no agent.
func (n *Node) segmentShellAgent(ctx context.Context, launcher string) string {
	argv := func() bool { _, ok := n.codexArgv(launcher); return ok }
	if argv() {
		return "codex"
	}
	if detail, _ := n.launcherConfig().ProbeCached(ctx, launcher, n.keptProbe); detail.Agent != "" {
		return detail.Agent
	}
	if !n.knownLauncher(ctx, launcher) {
		return ""
	}
	if argv() {
		return "codex"
	}
	return n.launcherConfig().AgentKind(launcher, "")
}

// segmentRuntime is a CLI behind a runtime that knows more of a conversation than the row it lists.
type segmentRuntime interface {
	// resumesSegment asks the runtime to load session id without sending input.
	resumesSegment(ctx context.Context, h *runtimeConn, launcher, id string) bool
	// segmentWork is a turn or background work of conversation id that its row does not show.
	segmentWork(h *runtimeConn, id string) (turn, background bool)
	// segmentSettled says a conversation listed with status is at rest, and the status to tell.
	segmentSettled(id, status string) (string, bool)
}

func (c agyCLI) resumesSegment(ctx context.Context, h *runtimeConn, launcher, id string) bool {
	return c.n.canResumeAgy(ctx, h, launcher, id)
}
func (c agyCLI) segmentWork(h *runtimeConn, id string) (turn, background bool) {
	return c.n.runtimes.agyTurnActive(h, id), c.n.agySwarmWorks(id)
}

// The Antigravity companion always marks live companion turns as working, and leaves finished turns unknown when summary
// metadata is behind or an idle ACP worker was reaped. With no active companion work and no external terminal holding the
// conversation, the session is at rest.
func (c agyCLI) segmentSettled(id, status string) (string, bool) {
	return nodeassistant.CompanionRest(status, func() bool { _, _, held := c.n.agyOpenIn(id); return held })
}

// emptySegments names the engine of a conversation prepared for its first message (segment_empty.go).
type emptySegments struct{ n *Node }

func (e emptySegments) SegmentRuntime(launcher string) bool {
	return e.n.assistantRuntime(launcher) != nil
}
func (e emptySegments) SegmentAgent(ctx context.Context, launcher string) (string, error) {
	return e.n.assistantAgent(ctx, launcher)
}

// reopenableSegment is id's record when it is a conversation segment_empty.go says still exists.
func (n *Node) reopenableSegment(ctx context.Context, id string) (record.View, bool, error) {
	if n.state == nil {
		return record.View{}, false, nil
	}
	st, _ := n.state.Get(id)
	ok, err := nodeassistant.EmptySegmentReopens(ctx, emptySegments{n}, nodeassistant.NewEmptySegment(st, validID(id)))
	return st, ok, err
}

func (n *Node) segmentHasInteraction(id string) bool {
	return n.hasPendingInteraction(id) || n.activeAskTable().Active(id)
}

func (n *Node) SegmentPending(id string) (interaction, compacting bool) {
	return n.segmentHasInteraction(id), n.runtimes.activeCompaction(id) != nil
}

func (n *Node) RefreshSegmentTasks(ctx context.Context, p *nodeassistant.Process) {
	refreshCodexTasks(ctx, p, true, false)
}
func (n *Node) SegmentRetired(ctx context.Context, id string) {
	n.cancelAssistantRecovery(id)
	go n.SendHeld(context.WithoutCancel(ctx), id)
}

func (n *Node) SegmentRuntime(id string) nodeassistant.W122SegmentRuntimeState {
	h, _, _ := n.runtimes.belongs(id)
	if h == nil {
		return nodeassistant.W122SegmentRuntimeState{}
	}
	row, listed := h.row(id)
	turn, background, settled := false, false, func(_, status string) (string, bool) { return status, steerrest.AtRest(status) }
	if r, ok := n.cli(h.agent()).(segmentRuntime); ok {
		turn, background = r.segmentWork(h, id)
		settled = r.segmentSettled
	}
	return nodeassistant.NewW122SegmentRuntimeState(row, turn, background, func() (string, bool) {
		if !listed {
			return "", false
		}
		return settled(id, row.Status)
	})
}
