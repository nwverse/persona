package supervisionpolicy

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/reqbody"
)

// AgentCall is the neutral shape of an agent_read/agent_send mcp.call the hub judges live (#41245). The via fold
// marker is deliberately absent: authorization does not depend on how the call reached the hub, only on its name,
// target and caller. Fields are read inside this package; the request adapter builds one from CallParams.
type AgentCall struct {
	machine   string
	session   string
	name      string
	args      json.RawMessage
	assistant bool
	guest     bool
}

// AgentTask is the task an agent is bound to, as the live ledger reports it. HasSupervision preserves the distinction
// between a nil supervision block (the chain has no task owner to revoke) and a recorded owner.
type AgentTask struct {
	id             string
	open           bool
	hasSupervision bool
	supervisor     string
}

// NewAgentTask snapshots one ledger task for the live call decision.
func NewAgentTask(id string, open, hasSupervision bool, supervisor string) AgentTask {
	return AgentTask{id: id, open: open, hasSupervision: hasSupervision, supervisor: supervisor}
}

// AgentCallTarget is the resolved target agent, its current task and the live authority chain over it. The root builds
// it through NewAgentCallTarget; only this package reads its facts.
type AgentCallTarget struct {
	machineID       string
	sessionID       string
	task            AgentTask
	main            bool
	background      bool
	governsSpace    bool
	supervisorAbove string
}

// NewAgentCallTarget snapshots a resolved agent and its authority chain.
func NewAgentCallTarget(machineID, sessionID string, task AgentTask, main, background, governsSpace bool, supervisorAbove string) AgentCallTarget {
	return AgentCallTarget{
		machineID: machineID, sessionID: sessionID, task: task, main: main,
		background: background, governsSpace: governsSpace, supervisorAbove: supervisorAbove,
	}
}

// AgentCallHost is the live task-ledger and authority seam for agent_read/agent_send calls. The root implements it
// over its to-do book and the existing supervision predicates; the component keeps the decision order and messages.
type AgentCallHost interface {
	// AgentCallTarget resolves the call's target aliases (applying the same custody filter the tool handler uses),
	// loads the task ledger, and finds its open or latest closed task, snapshotting the authority chain. found is
	// false with a nil error when the target cannot be resolved or the agent never carried an assistant task, in
	// which case the tool's own validation answers. A non-nil error means the ledger could not be read: the caller
	// must fail closed instead of treating the unknown binding as absent (#41737).
	AgentCallTarget(ctx context.Context, callerMachine, callerSession, machine, session string) (AgentCallTarget, bool, error)
}

// CallParams is the subset of a decoded mcp.call request the live gate reads.
type CallParams interface {
	SessionID() string
	Name() string
	Args() json.RawMessage
	Assistant() bool
	Guest() bool
}

// RefusalForCall builds the neutral call from a decoded request and judges it against host. It is the single entry
// for the mcp.call site, so the fold route's rewritten name/args are what get judged and the via marker is ignored.
func RefusalForCall(ctx context.Context, host AgentCallHost, machine string, p CallParams) string {
	return AgentCallRefusal(ctx, host, AgentCall{
		machine: machine, session: p.SessionID(), name: p.Name(), args: p.Args(),
		assistant: p.Assistant(), guest: p.Guest(),
	})
}

// CallRefusal is the Component entry the assistant root calls; its Host also implements AgentCallHost. A host without
// the seam answers "", leaving the tool's own validation to decide.
func (s *Component) CallRefusal(ctx context.Context, machine string, p CallParams) string {
	host, ok := s.host.(AgentCallHost)
	if !ok {
		return ""
	}
	return RefusalForCall(ctx, host, machine, p)
}

// agentCallNames are the agent-bound tools whose target is the agent of a supervised task. The task-mutating tools and
// supervision_finish keep their own ledger/state checks; this gate closes the read/message gap for a conversation that
// is no longer the current supervisor (#41245).
var agentCallNames = map[string]struct{}{
	"agent_read": {},
	"agent_send": {},
}

// ledgerUnavailableRefusal fails closed when the task ledger cannot be read: an unknown binding must never look like
// "no task", otherwise a former supervisor could read or message a closed agent during a cold start or store outage.
const ledgerUnavailableRefusal = "The task ledger is temporarily unavailable, so this agent call could not be authorized; try again shortly."

// agentCallTargetArgs returns exactly the machine/session the tool handler resolves for a gated call. agent_read
// shares the execution layer's deprecated id alias and key normalization; agent_send has no id alias and standard
// JSON matching already accepts case variants. An unparseable or targetless payload is left for the tool's own
// validation to reject, since no target can be authorized (#41737).
func agentCallTargetArgs(call AgentCall) (machine, sessionID string, known bool) {
	switch call.name {
	case "agent_read":
		machine, sessionID, err := reqbody.DecodeAgentReadTarget(call.args)
		if err != nil {
			return "", "", false
		}
		return machine, sessionID, strings.TrimSpace(sessionID) != ""
	case "agent_send":
		var args struct {
			Machine   string `json:"machine"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(call.args, &args); err != nil {
			return "", "", false
		}
		return args.Machine, args.SessionID, strings.TrimSpace(args.SessionID) != ""
	default:
		return "", "", false
	}
}

// AgentCallRefusal rechecks the caller's authority over the agent an agent_read/agent_send call targets using the
// current task ledger. It is the single seam for both direct tool names and calls unpacked from persona_tool_call:
// the fold route has already rewritten the call's name and args by the time mcp.call runs, and the via marker never
// participates in authorization. It returns "" when the call may proceed or when the tool's own validation should
// answer (missing target, unresolvable agent, no task binding).
func AgentCallRefusal(ctx context.Context, host AgentCallHost, call AgentCall) string {
	if !call.assistant || call.guest || call.session == "" {
		return ""
	}
	if _, ok := agentCallNames[call.name]; !ok {
		return ""
	}
	machine, sessionID, known := agentCallTargetArgs(call)
	if !known {
		return ""
	}
	target, found, err := host.AgentCallTarget(ctx, call.machine, call.session, machine, sessionID)
	if err != nil {
		return ledgerUnavailableRefusal
	}
	if !found {
		return ""
	}
	if agentCallAuthorized(call.session, target) {
		return ""
	}
	if target.task.open {
		return "This agent works for a task another conversation now supervises; its current supervisor, the main conversation or the space lead may read and message it."
	}
	return "The task this agent ran for has ended; its former supervisor may no longer read or message it. Continue in the owner's chat or start a new task."
}

// agentCallAuthorized names the live authority chain for a task's agent: main, the current supervisor while the task
// is open, the background supervisor, a space governor or the leader above the task. A closed task keeps the chain
// (main/leaders/space leads) but not the former supervisor.
func agentCallAuthorized(self string, t AgentCallTarget) bool {
	if t.main {
		return true
	}
	if !t.task.hasSupervision {
		return true
	}
	if t.task.open && t.task.supervisor == self {
		return true
	}
	if t.background || t.governsSpace {
		return true
	}
	return t.supervisorAbove != "" && t.supervisorAbove == self
}
