package supervisionpolicy

import (
	"context"
	"encoding/json"
	"strings"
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
	// finds its open or latest closed task, and snapshots the authority chain. found is false when the target cannot
	// be resolved or the agent never carried an assistant task, in which case the tool's own validation answers.
	AgentCallTarget(ctx context.Context, callerMachine, callerSession, machine, session string) (AgentCallTarget, bool)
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
	var args struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(call.args, &args); err != nil || strings.TrimSpace(args.SessionID) == "" {
		return ""
	}
	target, found := host.AgentCallTarget(ctx, call.machine, call.session, args.Machine, args.SessionID)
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
