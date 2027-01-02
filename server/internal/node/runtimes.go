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

// RuntimeProtocol is the runtime wire's version, answered to runtime.hello; it grows only for changes old runtimes misread.
const RuntimeProtocol = 1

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

// acceptHello keeps what h says about itself and chooses its agent by it. Whether h is a daemon's is known by then: it is
// set when the connection is made. Callers hold h.mu.

// agentTraits are the traits of the agent that a hello names, else of its runtime id. here is whether it connected to
// this node's socket: where it runs and what it lists are traits of the agent chosen.

// a start naming host agy may also go to a companion of another id

// traits are those of the agent h runs; before its hello those of a plain runtime.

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

// runtimeIDRe: runtime ids and the session ids a runtime may use. Wider than validID (DSH names them session-<uuid>), never a path.

// runtimeHello is what a runtime says about itself first.

// Runtime is the runtime's id ("dsh"): its sessions' default agent and space kind.

// Name is what the apps call it ("DSH"): its sessions' agent_label, the text of errors about them. Default: Runtime.

// Agent is the agent its sessions run, when it is not the runtime itself (a runtime hosting Claude Code).

// Instance identifies the process behind the connection (the SDK makes one per runtime); a reconnect says the same
// while another process with the same runtime id is refused (runtime_conflict). Empty from older runtimes.

// DataDir is the CLI data directory the runtime runs its agent with (the agy companion dir); it distinguishes an
// external agy companion on its own account from another (localAgyAccount). Empty from older/non-CLI runtimes.

// Launcher, when set, is offered in the new-session form; session.start with it goes to this runtime.

// LauncherModel is what the form shows next to the launcher (e.g. the runtime's default model).

// Launchers are more form entries, each with its agent and models (a multi-agent runtime such as Paseo); runtime.launchers replaces them later.

// HostPIDs names local desktop host processes (e.g. Antigravity Desktop language_server) managed as siblings so child tools/shells pass OS-lineage A2A verification.

// Package is the code the node can keep up to date (runtimepkg; docs/integrations/runtimes.md "Auto-update"); a different hash offers an update.

// Steer: session.send accepts steer: true to steer a running turn mid-turn instead of queueing.

// session.input types one line into a particular waiting command

// Assistant: its launcher may run the Persona assistant (assistant_runtime.go; docs/integrations/runtimes.md "Assistant").

// RemoteAgent: the assistant runtime runs remotely (cloud API / extension backend) without local filesystem
// tools; node exposes memory_read/memory_write MCP tools and enforces confirm-writes posture.

// StandingMemory: local runtime reads MEMORY.md into its per-session system layer.

// TaskInstructions: session.start accepts task_instructions on a dedicated system-rule channel.

// SupervisionPolicy: manager-owned supervision_instructions on its own policy channel (separate from user
// messages) on start/send; a nonempty policy it cannot apply fails closed (#11173).

// SupervisionPolicyRotates: a changed policy moves to a new native session with no model-side context (OpenCode
// 2.x keeps only creation-time instructions); node resends full context plus compaction recovery.

// OpeningRecord: takes the opening parameter beside supervision_instructions (nodeassistant.RuntimeOpening).

// InboxPolicy: the built-in companion enforces Persona Inbox origin attestation/isolation before tools/turns on origin:inbox.

// GuestIsolation: verified runtime enforces Guest isolation (stripped tools, isolated setup, strict MCP allowlist,
// clean teardown) for guest conversations such as meeting.room (#20011). Opt-in; default false.

// RouterIsolation: runtime enforces router session isolation (empty builtin_tools, default permission_mode,
// and explicit router_isolated confirmation on session.start/session.send). Opt-in; default false.

// AssistantEnvironment: the local runtime applies the generic Assistant env (session-scoped gate proxy
// addresses, never Auth credentials/raw sockets) only to dedicated Assistant workers and replacements.

// ChannelScope reports whether the runtime isolates ACP pools by channel.scope without superseding peers.

// Execution reports the actual per-session execution environment via session.execution.

// Modes: the phone's permission mode and effort for its sessions go to it (session.modes).

// Model permits session.modes model changes. Models provides live launchers.models discovery.

// Check performs the launcher availability probe in the runtime's authenticated context.

// Resume: session.start with resume takes a Claude session it does not have over, under that id (the machine's engine continuing it, runtimecontrol.go).

// KeepAlways: it keeps no session rule and asks the hub to remember "Always allow" (#3974), so permission cards that
// offer always get the node key; a runtime with its own rule (opencode/Paseo) does not say it.

// Seen: session.seen goes to it when the user saw one of its sessions in Persona (#6299) to clear its own unread mark.

// Archive: session.archive/unarchive go to it for its reversible archive (archive.go).

// Readonly: a plan-mode session.start starts read-only or is refused readonly_unsupported; never falls back to a writable provider (#3238).

// SameKind: starts run only its own launchers (#8140); an unknown agent_type is refused launcher_kind_missing instead of
// another kind, and a missing launcher returns as shell_launcher as before (Cindy; runtimes_samekind.go).

// Workspaces: it keeps/pushes workspaces and makes worktrees (runtime.workspaces; workspace.prepare/create; runtimeworkspaces.go).

// History: sessions.history goes to it (its driver listHistory) for active and inactive sessions in a window (sessions_history.go).

// BinaryUpdate: runtime.binary_update replaces the CLI binary path in place so new sessions use it while active turns finish on old workers (#21106).

// VerifySession: session.verify checks on demand whether a session is active, closing the Turn-1 polling gap and revoking archived/deleted sessions immediately.

// ResolveCall: session.resolve_call correlates an active tool call to one live session when MCP _meta/OS env is unavailable; fails closed on zero/multiple matches.

// W7 driver.* namespace (invoke/usage/checkpoint/restore)

// CodexClaims are the Codex app-server instances the runtime serves itself, which the node leaves to it
// (codex_instance_claims.go): a runtime on the socket's, never a daemon's.

// optional W7 driver descriptor block

// runtimeConn is one connected runtime.

// per-runtime foreground read/watch priority over bulk backfill

// drop ends the connection (RuntimeHost.serve's); nil in tests that make connections by hand.

// hello with this connection's own driver, set with it under runtimeRegistry.mu and mu
// what its conversations' MCP servers advertise (mcp_tools_changes.go)
// runtime.hello arrived
// its last runtime.sessions
// incremented on each runtime.sessions delivery; guards stale local cache clears
// observedModes suppresses unchanged observed_mode reports, read only by this connection's event loop.

// sessionsListed is true once this connection has pushed its first runtime.sessions list.
// Before that arrives (for example while a freshly started runtime scans disk), absence from
// runtimeRegistry.owner/known cannot prove a runtime session is gone.

// drivenTold: sessions this connection was told the hub started through another runtime (runtime.driven).

// What its list said beyond the rows the apps see: the terminal pane a session runs in (pane_id: the extension of a
// pi in a herdr pane, pi.go), how the terminal engine resumes one it lists offline (resume_argv), the Claude
// session whose transcript holds a session's conversation (transcript: a runtime running Claude Code through its
// SDK, Paseo; runtimetranscript.go), the Codex thread a session's conversation is (codex_thread: a runtime running
// Codex, Paseo; runtimecodex.go), the Antigravity conversation a session runs (agy_conversation: a runtime running
// Antigravity CLI, Paseo; runtimeagy.go), and the Claude sessions that conversation ran in before it
// (earlier_transcripts: a T3 Code thread whose provider thread was replaced; runtimetranscript.go).

// held: the background tasks it still holds for a session whose conversation is a transcript, once its turn is over
// (background_held: a T3 Code thread after Stop, #31310; runtimetranscript.go).

// stopCauses are stop causes observed for runtime-owned sessions Persona did not start. They stay on this
// connection: such sessions have no node session record (see record.Store), and a reconnect loses this observation.

// closed tracks sessions whose session.close RPC already succeeded on this connection until a post-close
// runtime.sessions snapshot removes or marks them offline/archived (bridging debounced or in-flight pre-close lists).

// pendingPlanModes records approved plan target modes awaiting post-apply mode.set confirmation from the runtime.

// agyPaneBackground holds running tasks projected for a live terminal when the ACP row hides them.

// agyNative: the rows whose conversation Persona neither started nor continued, as the last list said
// (agy_native, agyexited.go). An older companion says nothing, and none is.

// inputWaits is bound to this connection, guarded by runtimeRegistry.mu.

// workspaces are its own workspaces as its last runtime.workspaces said (caps.workspaces, runtimeworkspaces.go);
// workspacesSaid marks that it said them, so a workspace missing now is gone.

// pools are its worker pools as its last runtime.pools said (runtimeunlisted.go).

// daemon is its id in daemons.json when the node dialed it (daemons.go), "" for a socket runtime.

// builtinAgy is true only when registerRuntime verified this conn matches the built-in Antigravity companion it spawned (agybridge.go).

// localAgy is true only when registerRuntime verified this external agy companion is, for model.run, the node's own
// local agy sign-in (localAgyAccount), so model.run may answer for its launcher with the node's agy.

// updateOnly is true when an outdated external agy companion advertising a self-updatable package completed an
// update-only hello without registering: it may fetch updatePackage via runtime.package while events are ignored and other RPCs refused.

// pid is the process at the other end of the socket; 0 when unknown (daemon link, Orca bridge, non-disclosing system).
// An assistant runtime vouches for descendants' MCP servers (mcpAssistantOf); hostPIDs records verified sibling desktop PIDs.

// pid and its parents, as it connected
// the process at the other end of the runtime socket runs as this node's user

// live worker PID -> session ID (reported via runtime.session_pids)
// OS start identity per session worker PID (anti-reuse)
// superseded is true once a newer runtime.hello of the same runtime replaced this conn as stale (guarded by runtimeRegistry.mu).

// what hello chose (agentTraits), stored with it
// Per-connection ordered runtime.hub delivery state (guarded by h.mu). hubHolders counts in-flight hellos gating
// notifications between registerRuntime and the hello-reply write (rpc.AfterReply), so hub events never precede the reply.

// true while this connection's drainHubNotifications goroutine is active
// true once hello reply or a runtime.hub push recorded hubLastConnected/hubLastEpoch
// last connected state delivered to this runtime (hello reply or runtime.hub)
// RuntimeHost.hubEpoch of that last delivered state
// highest RuntimeHost.hubSeq applied to this connection
// RuntimeHost.hubEpoch of hubTargetSeq
// RuntimeHost connected state of hubTargetSeq
// connection closed/removed; stop delivering runtime.hub
// true while this connection's drainKeepNotifications goroutine is active
// last keepSeq delivered to this runtime (hello reply or runtime.keep)
// highest keepSeq queued for this connection
// kept session list for keepTargetSeq

// Serial is this connection's unique registry serial.

// Peer is this connection's RPC peer.

// hubDraining reports whether this connection's hub notification goroutine is still active.

// attestedWorkerPID returns the attested worker PID for session id, if any.

// isDaemon: the node dialed it (a daemon in daemons.json), it did not connect to the socket.

// id is the runtime's id ("" before hello).

// isUpdateOnly reports whether this connection completed an update-only hello without registering as an active runtime.

// packageAccess returns the registered runtime id (if ready) and any update-only package/runtime grant.

// supportsBinaryUpdate reports whether the runtime can switch new workers to an updated CLI binary live.

// supportsVerifySession reports whether the runtime answers session.verify for on-demand liveness checks.

// supportsResolveCall reports whether the runtime answers session.resolve_call for live-step attribution.

// closes says whether it can close a session.

// agent is the agent its sessions run.

// helloLauncher is the launcher its hello offers for the new-session form ("" when it names none).

// listedSessions reports whether this runtime connection has pushed at least one runtime.sessions snapshot.

// assistant: the runtime runs the Persona assistant's conversations (caps.assistant).

// remoteAgent: the runtime runs assistant conversations remotely without local filesystem access (caps.assistant && caps.remote_agent).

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

// supervisionPolicy: the runtime runs assistant conversations and accepts supervision_instructions on its own policy
// channel (caps.assistant && caps.supervision_policy).

// supervisionPolicyRotates reports whether h starts a new native session when a conversation's policy changes.

// inboxPolicyLocked reports whether h is a verified built-in Antigravity companion that satisfies Persona's full Inbox
// isolation policy trust boundary. Callers hold h.mu.

// inboxPolicy reports whether the runtime is a verified built-in Antigravity companion that satisfies Persona's full
// Inbox isolation policy trust boundary (caps.inbox_policy).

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
		status := n.runtimeHost.companions.AgyStatus()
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

// guestIsolationLocked reports whether h is a verified built-in companion that satisfies Persona's Guest isolation
// policy trust boundary (caps.guest_isolation). Callers hold h.mu.

// guestIsolation reports whether the runtime satisfies Persona's Guest isolation trust boundary (caps.guest_isolation).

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
		status := n.runtimeHost.companions.AgyStatus()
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

// assistantEnvironment permits local, dedicated-worker runtimes to opt into the generic Assistant environment
// (with session-scoped local gate proxy addresses for Auth-backed / relayed gates). A daemon or remote-agent
// runtime can run off-machine or without local filesystem access, where local command paths and local proxy
// addresses must not be sent.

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

// enforcesReadonly: a session dispatched read-only is held to it on this connection.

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
