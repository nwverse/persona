package node

// Runtimes (docs/integrations/runtimes.md; wire in docs/protocol/protocol.md "Runtime ↔ node"): agent runtimes without
// a terminal that keep their own sessions — DSH's Web plugin first (docs/integrations/dsh.md) — connect to
// ~/.persona/runtime.sock and feed sessions, status and interactions into this node. They are not internal/host
// engines (which own panes): a runtime has no panes, reports its own sessions/content and runs beside the machine's
// engine. Every runtime speaks one protocol, so a new one needs no code here. The wire is hub↔node JSON lines
// (internal/rpc) on a long-lived conn: the runtime pushes session lists, watched items and live text and asks the
// phone via interaction.create; the node sends every session.* call for a session it lists. Hub and apps see ordinary
// sessions and interactions.

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RuntimeSocketPath is where runtimes reach the node.
func RuntimeSocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "runtime.sock")
}

// runtimeCallTimeout bounds one node → runtime call; a history page of a long session is the slow one.
var runtimeCallTimeout = 30 * time.Second

// runtimeSendCallTimeout bounds a call to h that may have to start the session's agent first.
func runtimeSendCallTimeout(h *runtimeowner.Conn) time.Duration {
	return cmp.Or(h.Traits().ColdCall, runtimeCallTimeout)
}

// runtimeAgent is what the agent behind a connection does otherwise than the runtime protocol says. The connection's
// hello settles it (agentBehind), so a call on the connection asks this and never which agent it is.
type runtimeAgent interface {
	// launcher is the launcher of the connection's own that runs one it does not offer; false when none does.
	launcher(n *Node, name string) (string, bool)
	// modelEffort is the model and effort the agent takes for the ones picked.
	modelEffort(n *Node, launcher, model, effort string) (string, string)
	// readonlyOffer is the sandbox the hello reply hands over for read-only sessions; false when there can be none.
	readonlyOffer(n *Node) ([]string, bool)
	// startOptions adds to session.start's params what the agent takes beside the protocol's own, for session (or the one
	// the start names or continues).
	startOptions(ctx context.Context, n *Node, h *runtimeowner.Conn, p runtimeStartParams, session string, readonly bool, params map[string]any) (startAccount, error)
	// recordStart keeps what the agent itself forgets of a session it started.
	recordStart(n *Node, h *runtimeowner.Conn, s *proto.Session, p runtimeStartParams, start recordwire.AcceptedStart)
	// limitTurn adds to req the account a session runs on and what keeps it from writing.
	limitTurn(ctx context.Context, n *Node, h *runtimeowner.Conn, session, launcher string, req *agentexec.SendRequest, forceRO, setChannel bool) error
	// compose adds to a message what the agent has to be told of the session with each one. model: the one picked for it.
	compose(n *Node, h *runtimeowner.Conn, session, model string, req *agentexec.SendRequest)
	// describe adds to a session's info what its row, or the node, knows beside the runtime protocol.
	describe(n *Node, h *runtimeowner.Conn, id string, row *proto.Session, conv, rootDir string, summary *proto.SwarmSummary, info map[string]any)
	// refusedAuto: err says that the agent has no auto mode here.
	refusedAuto(err error) bool
	// keepsText: a session's live text does not go to the hub now.
	keepsText(n *Node, h *runtimeowner.Conn, session string) bool
	// callError is err as the manager reads it: older agents do not say that nothing was delivered.
	callError(err error, launcher string) error
	// listed looks at the rows of a list the connection pushed.
	listed(n *Node, h *runtimeowner.Conn, rows []proto.Session)
}

// agentPolicy is which agent's ways a connection goes by (agentBehind).

// runtimeTraits are the facts about an agent that a call decides by. The zero value is a runtime that has none of them.

// bounds a call that may start the agent first; 0: runtimeCallTimeout
// a sandbox of the node's keeps its read-only sessions from writing
// it runs a visitor's session in isolation or not at all
// a start in auto mode may run in bypass instead, and says so
// it starts in this computer's directories and lists the conversations its CLI keeps here
// the start host it serves beside its own runtime id
// the companion owns the active prompt: a follow-up steers natively without an interrupt
// it takes an Orchestrator model
// the node has it compact an idle session before the next message
// it answers a mode change with the mode the session is in, which the node keeps
// the node applies the mode an approved plan asked for
// its sessions' MCP tools are looked up before a turn
// the node marks its stopped sessions until their next message
// sending a queued message now ends that mark too
// it holds the main conversation to a write profile of the node's

// startAccount is the account a start runs on: scope and session name its lease until the runtime says its session's id.
type startAccount struct {
	scope, session string
	sandboxed      bool // the session cannot write
}

// agentBehind is what the agent h runs does otherwise than the protocol says. h's hello chose which one (agentTraits); the
// choice is a value of the connection, and what it stands for is stateless and kept here.
func agentBehind(h *runtimeowner.Conn) runtimeAgent {
	switch h.Traits().Policy {
	case runtimeowner.PolicyAgy:
		return agyRuntime{}
	case runtimeowner.PolicyCursor:
		return cursorRuntime{}
	}
	return plainRuntime{}
}

// plainRuntime is a runtime the protocol says everything about.
type plainRuntime struct{}

func (plainRuntime) launcher(_ *Node, name string) (string, bool) { return name, false }
func (plainRuntime) modelEffort(_ *Node, _, model, effort string) (string, string) {
	return model, effort
}
func (plainRuntime) readonlyOffer(*Node) ([]string, bool)                                      { return nil, true }
func (plainRuntime) callError(err error, _ string) error                                       { return err }
func (plainRuntime) listed(*Node, *runtimeowner.Conn, []proto.Session)                         {}
func (plainRuntime) compose(*Node, *runtimeowner.Conn, string, string, *agentexec.SendRequest) {}
func (plainRuntime) describe(*Node, *runtimeowner.Conn, string, *proto.Session, string, string, *proto.SwarmSummary, map[string]any) {
}
func (plainRuntime) refusedAuto(error) bool                           { return false }
func (plainRuntime) keepsText(*Node, *runtimeowner.Conn, string) bool { return false }
func (plainRuntime) recordStart(*Node, *runtimeowner.Conn, *proto.Session, runtimeStartParams, recordwire.AcceptedStart) {
}

func (plainRuntime) startOptions(_ context.Context, _ *Node, h *runtimeowner.Conn, p runtimeStartParams, _ string, _ bool, _ map[string]any) (startAccount, error) {
	if !p.Orchestrator.Empty() {
		return startAccount{}, errRuntimeUnsupported(h.Label(), "Orchestrator")
	}
	return startAccount{}, nil
}

func (plainRuntime) limitTurn(ctx context.Context, _ *Node, _ *runtimeowner.Conn, _, _ string, req *agentexec.SendRequest, forceRO, _ bool) error {
	if forceRO {
		req.EnforceReadonly = true
	}
	_, err := runtimeextras.AgyNativeMigrateChannel(ctx, false, false, nil)
	return err
}

// RemoteSession reports whether session carries the remote-assistant confirm-writes posture, using durable
// session state, gate proxy marks, and registry records (including ambiguous ownership and startup state load) so
// disconnects or ownership changes never clear the boundary.
func (n *Node) RemoteSession(session string) bool {
	if n == nil || session == "" {
		return false
	}
	id := session
	if parent, _, ok := runtimeowner.SplitRuntimeChild(session); ok {
		id = parent
	}
	if gp := n.commands.Proxies().Existing(); gp.RemoteSession(id) || (id != session && gp.RemoteSession(session)) {
		return true
	}
	if n.state != nil {
		for _, candidate := range []string{id, session} {
			if st, ok := n.state.Get(candidate); ok {
				if st.RemoteAgent() {
					return true
				}
				if st.Launcher() != "" {
					if h := n.assistantRuntime(st.Launcher()); h != nil && h.RemoteAgent() {
						return true
					}
				}
			}
			if candidate == session {
				break
			}
		}
	}
	if n.runtimes != nil && n.runtimes.IsRemoteSession(session) {
		return true
	}
	if n.state != nil && n.state.IsLoading() && runtimeowner.SessionID(id) {
		return true
	}
	return false
}

// runtimeSupportsInbox reports whether h is the node's verified built-in Antigravity companion advertising full
// Inbox origin attestation and isolation policy support. External runtimes, daemons, remote agents, and older
// companions without caps.inbox_policy are refused.
func (n *Node) runtimeSupportsInbox(h *runtimeowner.Conn) bool {
	if n == nil || !n.isBuiltinAgyRuntime(h) || !h.InboxPolicy() {
		return false
	}
	if n.runtimeHost != nil {
		at := h.Facts()
		inst := at.Hello().Instance
		peer := at.PID()
		status := n.runtimeHost.Companions().AgyStatus()
		cur := status.Instance()
		if cur == "" || cur != inst {
			return false
		}
		if spawned := status.PID(); spawned > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			if peer <= 0 || (peer != spawned && !toolgate.StrictDescendant(peer, spawned, parentPID)) {
				return false
			}
		}
	}
	return true
}

// runtimeSupportsGuest reports whether h is an attested runtime advertising full Guest isolation support
// (caps.guest_isolation). External runtimes, daemons, remote agents, and older companions are refused fail-closed.
func (n *Node) runtimeSupportsGuest(h *runtimeowner.Conn) bool {
	if n == nil || !n.isBuiltinAgyRuntime(h) || !h.GuestIsolation() {
		return false
	}
	if n.runtimeHost != nil {
		at := h.Facts()
		inst := at.Hello().Instance
		peer := at.PID()
		status := n.runtimeHost.Companions().AgyStatus()
		cur := status.Instance()
		if cur == "" || cur != inst {
			return false
		}
		if spawned := status.PID(); spawned > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			if peer <= 0 || (peer != spawned && !toolgate.StrictDescendant(peer, spawned, parentPID)) {
				return false
			}
		}
	}
	return true
}

func (n *Node) runtimeSupportsEnforcedReadonly(h *runtimeowner.Conn) bool {
	return h != nil && h.SupportsEnforcedReadonlyMode(true)
}

func (n *Node) runtimeSupportsEnforcedReadonlyForLauncher(h *runtimeowner.Conn, launcher string) bool {
	if n == nil || h == nil {
		return false
	}
	return h.SupportsEnforcedReadonlyForLauncher(n.ownLauncherOf(h, launcher))
}

// ownLauncherOf is h's own launcher that runs name, "" for its main one.
func (n *Node) ownLauncherOf(h *runtimeowner.Conn, name string) string {
	if name != "" {
		name, _ = agentBehind(h).launcher(n, name)
	}
	return name
}

// limitTurnParams is the agent's limitTurn for a request that is not a message.
func (n *Node) limitTurnParams(ctx context.Context, h *runtimeowner.Conn, sid, launcher string, params map[string]any, forceRO, setChannel bool) error {
	req := runtimeextras.TurnLimits(params)
	err := agentBehind(h).limitTurn(ctx, n, h, sid, launcher, &req, forceRO, setChannel)
	runtimeextras.PutTurnLimits(params, req)
	return err
}

// label is what the apps call the runtime.

// Bounds on what one runtime row may carry about the work it left running.
const (
	maxRuntimeSubagents  = 50
	maxRuntimeBackground = 50
	maxRuntimeTaskText   = 500
	maxRuntimeLastText   = 200
)

// runtimePreviews reads the previous snapshot only if a row or child reports nothing but
// the botmux sentinel. Ordinary snapshots need no index or extra lock.

func runtimeBackground(source []proto.BackgroundTask, limit int, agy bool) []proto.BackgroundTask {
	return runtimeextras.BackgroundTasks(source, limit, agy)
}

// resumeArgv is how the terminal engine resumes session id, as this runtime said; nil when it did not.

// row is this runtime's row for session id.

// rowLocked looks up a session while the caller holds h.mu.

// listLen is how many rows its last runtime.sessions kept.
