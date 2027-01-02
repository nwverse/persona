package runtimeowner

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// builtinCompanionLocked is the one word on whether h is the companion this node started, on which a guest's isolation,
// an Inbox conversation and model.run rest: admit verified it, for this runtime id and on the socket. Callers hold h.mu.
func (h *Conn) builtinCompanionLocked() bool {
	return h != nil && h.builtinAgy && h.daemon == "" && h.hello.Runtime == agyRuntimeID
}

func (at Facts) BuiltinCompanion() bool {
	return at.builtinAgy && at.daemon == "" && at.hello.Runtime == agyRuntimeID
}

// GrantUpdateOnly lets an active unregistered connection fetch the update of hello's package.
func (b *Directory) GrantUpdateOnly(h *Conn, hello runtimewire.Hello) bool {
	if b == nil || h == nil || hello.Package == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready {
		return false
	}
	h.updateOnly, h.updatePackage, h.updateRuntime = true, hello.Package.Name, hello.Runtime
	return true
}

// waitAgyIdle waits until no call to the companion is pending and agyWorking is false, the companion's connection
// ends, or ctx does: the external-runtime handoff bounds it by its yield grace, so background work that runs longer is
// cut then, as a long turn is.
func (h *Conn) WaitAgyIdle(ctx context.Context) {
	if h.peer.WaitPending(ctx) != nil {
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for h.AgyWorking() {
		select {
		case <-ctx.Done():
			return
		case <-h.peer.Done():
			return
		case <-tick.C:
		}
	}
}

// agyBusy: the companion has a session at work, or the node waits on a call to it (a start, a check), without waiting.
func (h *Conn) AgyBusy() bool {
	return h.peer.Pending() > 0 || h.AgyWorking()
}

func (h *Conn) SuspendCalls() {
	if h != nil && h.peer != nil {
		h.peer.SuspendCalls()
	}
}

// agyWorking: one of the companion's sessions has a turn in flight, or its turn ended while finite background work it
// started still runs in the companion's `agy acp` (agyFiniteBackground, #17200): stopping the companion now would cut
// either one.
func (h *Conn) AgyWorking() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return panebind.CompanionWorking(h.sessions)
}

func IsAgyDesktopSessionID(sessionID string) bool {
	return runtimeextras.IsAgyDesktopSessionID(sessionID, uuidRe.MatchString)
}

// IsAgyDesktopRuntimeHello reports whether hello is an Antigravity Desktop companion runtime.
func IsAgyDesktopRuntimeHello(hello runtimewire.Hello) bool {
	return hello.Runtime == agyDesktopRuntimeID || hello.Agent == agyDesktopRuntimeID
}

func (h *Conn) IsAgyDesktopRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && IsAgyDesktopRuntimeHello(h.hello)
}

func (h *Conn) AgyDataDir() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.daemon != "" || h.hello.Caps.RemoteAgent {
		return ""
	}
	return agyswarm.CleanDataDir(h.hello.DataDir)
}

// Only the local Antigravity companion receives account settings discovered in the login shell.
func (b *Directory) DiscoveredAgyAssistant() *Conn {
	h := b.LauncherRuntime(agyAgent)
	if h == nil || h.ID() != agyAgent || h.Agent() != agyAgent || h.IsDaemon() || h.RemoteAgent() || !h.Assistant() {
		return nil
	}
	return h
}

// runtimeSessionID: id is shaped like a runtime's conversation. Claude's and Codex's ids are uuids (validID); a
// runtime's are its own (DSH: session-<uuid>).
func SessionID(id string) bool { return id != "" && !validID(id) && ValidID(id) }

// sender is h's own driver, for a message.
func (h *Conn) Sender() agentexec.Sender {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello.Driver()
}

// closer is h's own driver, for a close.
func (h *Conn) Closer() agentexec.Closer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello.Driver()
}

func (h *Conn) IsAgyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime == agyRuntimeID || h.hello.Agent == agyAgent ||
		h.hello.Runtime == agyDesktopRuntimeID || h.hello.Agent == agyDesktopRuntimeID
}

func IsKiroRuntimeHello(hello runtimewire.Hello) bool { return hello.Runtime == kiroRuntimeID }

func (h *Conn) IsKiroRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && IsKiroRuntimeHello(h.hello)
}

// Drives: rt is still its runtime's connection and driver, looked up before this, is rt's own.
func (b *Directory) Drives(rt *Conn, driver agentexec.ModelInvoker) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byRuntime(rt.ID()) == rt && driver == agentexec.ModelInvoker(rt.driverHello.Driver())
}

// localAgyRuntime: h is a ready external agy companion verified to be the node's own local agy sign-in when it said
// hello (RuntimeHost.localAgyAccount).
func (h *Conn) LocalAgyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.localAgy
}

// IsOpencodeRuntimeHello reports whether hello is an opencode companion or active opencode serve plugin.
func IsOpencodeRuntimeHello(hello runtimewire.Hello) bool {
	return hello.Runtime == opencodeRuntimeID ||
		strings.HasPrefix(hello.Runtime, opencodeRuntimeID+"-") ||
		hello.Agent == opencodeAgent
}

func (h *Conn) IsOpencodeRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && IsOpencodeRuntimeHello(h.hello)
}

func (h *Conn) CanPreparePiVisitor(launcher string) bool {
	return launcher == "pi-web" && h.Agent() == piAgent && h.ID() == "pi-files" && !h.RemoteAgent() && !h.IsDaemon()
}

// readonlyBinding is what the records of ids, a session and those it takes restrictions from, hold them to together.
func ReadonlyBinding(records *record.Store, ids ...string) (runtimeID string, persistedSandbox, dispatch bool, cwd string, conflict bool) {
	return runtimeextras.AggregateReadonlyBindings(ids, func(id string) (string, bool, bool, string, bool) {
		st, ok := records.Get(id)
		return st.EnforceReadonlyRuntime(), st.EnforceReadonlyOSSandbox(), st.DispatchReadonly(), st.Cwd(), ok
	})
}

// rowLookup returns nil for a nil host so callers skip runtime-row resolution exactly as before.
func (h *Conn) RowLookup() func(string) (proto.Session, bool) {
	if h == nil {
		return nil
	}
	return h.Row
}

// trustedSessions are session id and the parents that this node itself knows it has.
func TrustedSessions(records *record.Store, id string) []string {
	st, _ := records.Get(id)
	return runtimeextras.CollectTrustedSandboxSessionIDs(id, records != nil, st.ParentSessionID(), ValidID)
}

func ReadonlyLauncher(records *record.Store, ids []string) string {
	return runtimeextras.FirstReadonlyLauncher(ids, func(id string) (string, bool) { st, ok := records.Get(id); return st.Launcher(), ok })
}

func (h *Conn) AgySandboxSent() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agySandboxSent
}

// LauncherList returns an isolated copy of every launcher h offers: hello's launcher, then its launchers.
func (h *Conn) LauncherList() []runtimewire.Launcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw := h.launcherListLocked()
	out := make([]runtimewire.Launcher, len(raw))
	for i, l := range raw {
		out[i] = l.Clone()
	}
	return out
}

func (h *Conn) launcherListLocked() []runtimewire.Launcher {
	var out []runtimewire.Launcher
	if h.hello.Launcher != "" {
		entry := runtimewire.Launcher{Name: h.hello.Launcher, Model: h.hello.LauncherModel}
		for _, l := range h.hello.Launchers {
			if l.Name == h.hello.Launcher {
				entry = l
				if h.hello.LauncherModel != "" {
					entry.Model = h.hello.LauncherModel
				}
				break
			}
		}
		out = append(out, entry)
	}
	for _, l := range h.hello.Launchers {
		if l.Name != h.hello.Launcher {
			out = append(out, l)
		}
	}
	return out
}

// LauncherNamed returns an isolated copy of h's launcher of that name.
func (h *Conn) LauncherNamed(name string) (runtimewire.Launcher, bool) {
	for _, l := range h.LauncherList() {
		if l.Name == name {
			return l, true
		}
	}
	return runtimewire.Launcher{}, false
}

// SetLaunchers replaces h's launchers and reports whether the update was accepted.
// Unchanged launcher lists are accepted without incrementing capGen so in-flight
// read-only starts and forks are not invalidated by duplicate advertisements.
func (b *Directory) SetLaunchers(h *Conn, list []runtimewire.Launcher) bool {
	if b == nil || h == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	if !h.ready {
		h.mu.Unlock()
		return false
	}
	if launchersEqual(h.hello.Launchers, list) {
		h.mu.Unlock()
		return true
	}
	cloned := make([]runtimewire.Launcher, len(list))
	for i, l := range list {
		cloned[i] = l.Clone()
	}
	h.hello.Launchers = cloned
	h.capGen++
	h.mu.Unlock()
	return true
}

func launchersEqual(a, b []runtimewire.Launcher) bool {
	return slices.EqualFunc(a, b, launcherEqual)
}

func launcherEqual(a, b runtimewire.Launcher) bool {
	return a.Name == b.Name &&
		a.Model == b.Model &&
		a.Agent == b.Agent &&
		a.PromptOptional == b.PromptOptional &&
		a.AutoAccept == b.AutoAccept &&
		a.DisplayName == b.DisplayName &&
		a.PermissionModes == b.PermissionModes &&
		a.AssistantFor == b.AssistantFor &&
		slices.EqualFunc(a.Models, b.Models, agentModelEqual)
}

func agentModelEqual(a, b proto.AgentModel) bool {
	return a.OwnedBy == b.OwnedBy &&
		a.ID == b.ID &&
		a.Name == b.Name &&
		a.Description == b.Description &&
		a.ContextWindow == b.ContextWindow &&
		a.Resolved == b.Resolved &&
		a.ResolvedOffered == b.ResolvedOffered &&
		a.Default == b.Default &&
		a.DefaultEffort == b.DefaultEffort &&
		a.Custom == b.Custom &&
		a.NoEffort == b.NoEffort &&
		a.EdgeTier == b.EdgeTier &&
		slices.Equal(a.Efforts, b.Efforts) &&
		slices.Equal(a.EffortOptions, b.EffortOptions) &&
		slices.Equal(a.ServiceTiers, b.ServiceTiers) &&
		slices.Equal(a.Aliases, b.Aliases) &&
		maps.Equal(a.EffortModels, b.EffortModels) &&
		modelPriceEqual(a.Price, b.Price) &&
		orchestratorSpecEqual(a.Orchestrator, b.Orchestrator)
}

func float64Equal(a, b float64) bool {
	return a == b || (math.IsNaN(a) && math.IsNaN(b))
}

func float64PtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return float64Equal(*a, *b)
}

func modelPriceEqual(a, b *proto.ModelPrice) bool {
	if a == nil || b == nil {
		return a == b
	}
	return float64Equal(a.Input, b.Input) &&
		float64Equal(a.Output, b.Output) &&
		float64PtrEqual(a.CacheRead, b.CacheRead) &&
		float64PtrEqual(a.CacheWrite, b.CacheWrite) &&
		float64PtrEqual(a.CacheWrite1h, b.CacheWrite1h)
}

func orchestratorSpecEqual(a, b *proto.OrchestratorSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// EngineRuntime returns the runtime behind an engine, or an empty ID for terminal hosts.
func EngineRuntime(kind string) string {
	if IsEngine(kind) {
		return kind
	}
	return ""
}

func IsEngine(kind string) bool { return slices.Contains(EngineKinds(), kind) }

// EngineKinds returns a fresh list in catalog order.
func EngineKinds() []string {
	return []string{proto.EngineCindy, proto.EnginePaseo, proto.EngineT3Code}
}

// StartedAs reports whether spawned is the process behind h or runs under it.
func (h *Conn) StartedAs(spawned int) bool {
	h.mu.Lock()
	peer := h.pid
	h.mu.Unlock()
	return spawned <= 0 || peer <= 0 || peer == spawned || toolgate.StrictDescendant(peer, spawned, parentPID)
}

// acceptHello keeps what h says about itself and chooses its agent by it. Callers hold h.mu.
func (h *Conn) acceptHello(hello runtimewire.Hello) {
	cloned := hello.Clone()
	h.hello, h.agentTraits = cloned, AgentTraits(cloned, h.daemon == "")
	h.helloGen++
}

// AgentTraits are the traits of the agent that a hello names, else of its runtime id.
func AgentTraits(hello runtimewire.Hello, here bool) runtimewire.Traits {
	t := runtimewire.Traits{LocalStore: hello.Runtime == agyRuntimeID, StopMarks: here && IsAgyDesktopRuntimeHello(hello)}
	switch cmp.Or(hello.Agent, hello.Runtime) {
	case agyAgent:
		t.Policy = PolicyAgy
		t.ColdCall, t.ReadonlySandbox, t.IsolatesVisitors, t.AutoMayBypass = agyRuntimeColdCallTimeout, true, true, true
		t.Orchestrator, t.IdleCompacts, t.ConfirmsModes, t.PlansHere = true, true, true, true
		t.MCPAhead, t.StopMarks, t.SendNowUnmarks, t.WriteProfile = true, true, true, true
		t.CompanionSteer = true
		if strings.TrimSpace(hello.CompanionSource) != "" {
			t.CompanionHost = proto.HostAgy
		}
	case cursorAgent:
		t.Policy, t.ConfirmsModes = PolicyCursor, true
	}
	return t
}

// Traits are those of the agent h runs; before its hello those of a plain runtime.
func (h *Conn) Traits() runtimewire.Traits {
	if h == nil {
		return runtimewire.Traits{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agentTraits
}

func ValidID(id string) bool { return idPattern.MatchString(id) }

// idPattern matches runtime ids and the session ids a runtime may use.
var idPattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// Conn is one connected runtime.
type Conn struct {
	serial    int
	peer      *rpc.Peer
	readSched runtimereg.ReadGate // per-runtime foreground read/watch priority over bulk backfill

	mu sync.Mutex
	// drop ends the connection (RuntimeHost.serve's); nil in tests that make connections by hand.
	drop        func()
	hello       runtimewire.Hello
	driverHello remotedriver.NodeHello    // hello with this connection's own driver, set with it under runtimeRegistry.mu and mu
	toolLists   nodeassistant.ListedTools // what its conversations' MCP servers advertise (mcp_tools_changes.go)
	ready       bool                      // runtime.hello arrived
	sessions    []proto.Session           // its last runtime.sessions
	sessionsGen atomic.Uint64             // incremented on each runtime.sessions delivery; guards stale local cache clears
	// observedModes suppresses unchanged observed_mode reports, read only by this connection's event loop.
	observedModes runtimeextras.ModeBaseline
	// sessionsListed is true once this connection has pushed its first runtime.sessions list.
	// Before that arrives (for example while a freshly started runtime scans disk), absence from
	// runtimeRegistry.owner/known cannot prove a runtime session is gone.
	sessionsListed   bool
	assistantPIDs    map[string]int
	assistantProcIDs map[string]osproc.ProcIdentity
	attestedPIDs     map[string]attestedWorker
	// drivenTold: sessions this connection was told the hub started through another runtime (runtime.driven).
	drivenTold map[string]bool
	// What its list said beyond the rows the apps see: the terminal pane a session runs in (pane_id: the extension of a
	// pi in a herdr pane, pi.go), how the terminal engine resumes one it lists offline (resume_argv), the Claude
	// session whose transcript holds a session's conversation (transcript: a runtime running Claude Code through its
	// SDK, Paseo; runtimetranscript.go), the Codex thread a session's conversation is (codex_thread: a runtime running
	// Codex, Paseo; runtimecodex.go), the Antigravity conversation a session runs (agy_conversation: a runtime running
	// Antigravity CLI, Paseo; runtimeagy.go), and the Claude sessions that conversation ran in before it
	// (earlier_transcripts: a T3 Code thread whose provider thread was replaced; runtimetranscript.go).
	panes       map[string]string
	resume      map[string][]string
	transcripts map[string]string
	earlier     map[string][]string
	// held: the background tasks it still holds for a session whose conversation is a transcript, once its turn is over
	// (background_held: a T3 Code thread after Stop, #31310; runtimetranscript.go).
	held map[string][]string
	// stopCauses are stop causes observed for runtime-owned sessions Persona did not start. They stay on this
	// connection: such sessions have no node session record (see record.Store), and a reconnect loses this observation.
	stopCauses map[string]proto.StopCause
	// closed tracks sessions whose session.close RPC already succeeded on this connection until a post-close
	// runtime.sessions snapshot removes or marks them offline/archived (bridging debounced or in-flight pre-close lists).
	closed   map[string]bool
	closeGen map[string]uint64
	// pendingPlanModes records approved plan target modes awaiting post-apply mode.set confirmation from the runtime.
	pendingPlanModes map[string]runtimewire.PendingPlanMode
	codexThreads     map[string]string
	agyConversations map[string]string
	// agyPaneBackground holds running tasks projected for a live terminal when the ACP row hides them.
	agyPaneBackground map[string][]proto.BackgroundTask
	// agyNative: the rows whose conversation Persona neither started nor continued, as the last list said
	// (agy_native, agyexited.go). An older companion says nothing, and none is.
	agyNative    map[string]bool
	agyACPActive map[string]bool
	agyACPPIDs   map[string]int
	agyPreviews  map[string]agyPreview
	// inputWaits is bound to this connection, guarded by runtimeRegistry.mu.
	inputWaits map[runtimewire.InputKey]*InputWait
	// workspaces are its own workspaces as its last runtime.workspaces said (caps.workspaces, runtimeworkspaces.go);
	// workspacesSaid marks that it said them, so a workspace missing now is gone.
	workspaces     []Workspace
	workspacesSaid bool
	// pools are its worker pools as its last runtime.pools said (runtimeunlisted.go).
	pools []runtimereg.PoolReport
	// daemon is its id in daemons.json when the node dialed it (daemons.go), "" for a socket runtime.
	daemon string
	// builtinAgy is true only when registerRuntime verified this conn matches the built-in Antigravity companion it spawned (agybridge.go).
	builtinAgy bool
	// localAgy is true only when registerRuntime verified this external agy companion is, for model.run, the node's own
	// local agy sign-in (localAgyAccount), so model.run may answer for its launcher with the node's agy.
	localAgy bool
	// updateOnly is true when an outdated external agy companion advertising a self-updatable package completed an
	// update-only hello without registering: it may fetch updatePackage via runtime.package while events are ignored and other RPCs refused.
	updateOnly    bool
	updatePackage string
	updateRuntime string
	writes        nodeassistant.RuntimeWrites
	// pid is the process at the other end of the socket; 0 when unknown (daemon link, Orca bridge, non-disclosing system).
	// An assistant runtime vouches for descendants' MCP servers (mcpAssistantOf); hostPIDs records verified sibling desktop PIDs.
	pid            int
	procID         osproc.ProcIdentity
	proc           nodekit.RuntimeProcess // pid and its parents, as it connected
	sameUser       bool                   // the process at the other end of the runtime socket runs as this node's user
	hostPIDs       []int
	hostProcIDs    map[int]osproc.ProcIdentity
	sessionPIDs    map[int]string              // live worker PID -> session ID (reported via runtime.session_pids)
	sessionProcIDs map[int]osproc.ProcIdentity // OS start identity per session worker PID (anti-reuse)
	// Guarded by Directory.mu. Both replacement and retirement revoke authority.
	retiredLeases                                     []string
	superseded                                        bool
	acceptedAt                                        time.Time
	profileGen                                        uint64
	helloGen                                          uint64
	agySandboxSent, helloReplied, enforceReadonlySent bool
	capGen                                            uint64
	agentTraits                                       runtimewire.Traits // what hello chose (agentTraits), stored with it
	// Per-connection ordered runtime.hub delivery state (guarded by h.mu). hubHolders counts in-flight hellos gating
	// notifications between registerRuntime and the hello-reply write (rpc.AfterReply), so hub events never precede the reply.
	hubHolders       int
	hubNotifying     bool     // true while this connection's drainHubNotifications goroutine is active
	hubStateInit     bool     // true once hello reply or a runtime.hub push recorded hubLastConnected/hubLastEpoch
	hubLastConnected bool     // last connected state delivered to this runtime (hello reply or runtime.hub)
	hubLastEpoch     uint64   // RuntimeHost.hubEpoch of that last delivered state
	hubTargetSeq     uint64   // highest RuntimeHost.hubSeq applied to this connection
	hubTargetEpoch   uint64   // RuntimeHost.hubEpoch of hubTargetSeq
	hubTargetConn    bool     // RuntimeHost connected state of hubTargetSeq
	hubClosed        bool     // connection closed/removed; stop delivering runtime.hub
	keepNotifying    bool     // true while this connection's drainKeepNotifications goroutine is active
	keepLastSeq      uint64   // last keepSeq delivered to this runtime (hello reply or runtime.keep)
	keepTargetSeq    uint64   // highest keepSeq queued for this connection
	keepTarget       []string // kept session list for keepTargetSeq
	liveness         *runtimeextras.RuntimeProbeRunner
}

// Serial is this connection's unique registry serial.
func (h *Conn) Serial() int {
	if h == nil {
		return 0
	}
	return h.serial
}

// Peer is this connection's RPC peer.
func (h *Conn) Peer() *rpc.Peer {
	if h == nil {
		return nil
	}
	return h.peer
}

// hubDraining reports whether this connection's hub notification goroutine is still active.
func (h *Conn) HubDraining() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hubNotifying
}

// attestedWorkerPID returns the attested worker PID for session id, if any.
func (h *Conn) AttestedWorkerPID(id string) (int, bool) {
	if h == nil {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w, ok := h.attestedPIDs[id]
	return w.pid, ok && w.pid > 0
}

func (h *Conn) Quarantined() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	r := h.liveness
	h.mu.Unlock()
	return r != nil && r.Quarantined()
}

func (h *Conn) StartLiveness(ctx context.Context, runner *runtimeextras.RuntimeProbeRunner) {
	h.mu.Lock()
	prev := h.liveness
	if h.hubClosed {
		h.liveness = nil
		h.mu.Unlock()
		prev.Stop()
		return
	}
	h.liveness = runner
	h.mu.Unlock()
	prev.Stop()
	runner.Start(ctx)
}

func (h *Conn) stopLiveness() {
	h.mu.Lock()
	r := h.liveness
	h.liveness = nil
	h.mu.Unlock()
	r.Stop()
}

// isDaemon: the node dialed it (a daemon in daemons.json), it did not connect to the socket.
func (h *Conn) IsDaemon() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon != ""
}

// id is the runtime's id ("" before hello).
func (h *Conn) ID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime
}

// isUpdateOnly reports whether this connection completed an update-only hello without registering as an active runtime.
func (h *Conn) IsUpdateOnly() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateOnly
}

// packageAccess returns the registered runtime id (if ready) and any update-only package/runtime grant.
func (h *Conn) PackageAccess() (runtimeID, updatePackage, updateRuntime string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime, h.updatePackage, h.updateRuntime
}

// supportsBinaryUpdate reports whether the runtime can switch new workers to an updated CLI binary live.
func (h *Conn) SupportsBinaryUpdate() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.BinaryUpdate
}

// supportsVerifySession reports whether the runtime answers session.verify for on-demand liveness checks.
func (h *Conn) SupportsVerifySession() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.VerifySession
}

func (h *Conn) SupportsProbeOwner() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.VerifySession && h.hello.Caps.ProbeOwner
}

func (h *Conn) ProfileGeneration() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen
}

// supportsResolveCall reports whether the runtime answers session.resolve_call for live-step attribution.
func (h *Conn) SupportsResolveCall() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready && h.daemon == "" && h.hello.Caps.ResolveCall
}

// closes says whether it can close a session.
func (h *Conn) Closes() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Close
}

// agent is the agent its sessions run.
func (h *Conn) Agent() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Agent != "" {
		return h.hello.Agent
	}
	return h.hello.Runtime
}

// helloLauncher is the launcher its hello offers for the new-session form ("" when it names none).
func (h *Conn) HelloLauncher() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Launcher
}

// listedSessions reports whether this runtime connection has pushed at least one runtime.sessions snapshot.
func (h *Conn) ListedSessions() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessionsListed
}

// assistant: the runtime runs the Persona assistant's conversations (caps.assistant).
func (h *Conn) Assistant() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant
}

// remoteAgent: the runtime runs assistant conversations remotely without local filesystem access (caps.assistant && caps.remote_agent).
func (h *Conn) RemoteAgent() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
}

func (h *Conn) StandingMemory() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.StandingMemory && !h.hello.Caps.RemoteAgent
}

func (h *Conn) SupportsTaskInstructions() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Start && h.hello.Caps.TaskInstructions
}

// supervisionPolicy: the runtime runs assistant conversations and accepts supervision_instructions on its own policy
// channel (caps.assistant && caps.supervision_policy).
func (h *Conn) SupervisionPolicy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy
}

func (h *Conn) OpeningRecord() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy && h.hello.Caps.OpeningRecord
}

// supervisionPolicyRotates reports whether h starts a new native session when a conversation's policy changes.
func (h *Conn) SupervisionPolicyRotates() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.SupervisionPolicy && h.hello.Caps.SupervisionPolicyRotates
}

func (h *Conn) RouterIsolation() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.RouterIsolation
}

// inboxPolicyLocked reports whether h is a verified built-in Antigravity companion that satisfies Persona's full Inbox
// isolation policy trust boundary. Callers hold h.mu.
func (h *Conn) inboxPolicyLocked() bool {
	return h.builtinCompanionLocked() && h.hello.Caps.Assistant && h.hello.Caps.InboxPolicy && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
}

// inboxPolicy reports whether the runtime is a verified built-in Antigravity companion that satisfies Persona's full
// Inbox isolation policy trust boundary (caps.inbox_policy).
func (h *Conn) InboxPolicy() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inboxPolicyLocked()
}

type attestedWorker struct {
	pid    int
	procID osproc.ProcIdentity
}

// guestIsolationLocked reports whether h is a verified built-in companion that satisfies Persona's Guest isolation
// policy trust boundary (caps.guest_isolation). Callers hold h.mu.
func (h *Conn) guestIsolationLocked() bool {
	return h.builtinCompanionLocked() && h.hello.Caps.Assistant && h.hello.Caps.GuestIsolation && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent
}

// guestIsolation reports whether the runtime satisfies Persona's Guest isolation trust boundary (caps.guest_isolation).
func (h *Conn) GuestIsolation() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.guestIsolationLocked()
}

// assistantEnvironment permits local, dedicated-worker runtimes to opt into the generic Assistant environment
// (with session-scoped local gate proxy addresses for Auth-backed / relayed gates). A daemon or remote-agent
// runtime can run off-machine or without local filesystem access, where local command paths and local proxy
// addresses must not be sent.
func (h *Conn) AssistantEnvironment() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Assistant && h.hello.Caps.AssistantEnvironment && !h.hello.Caps.RemoteAgent && h.daemon == ""
}

func (h *Conn) externalEnforcedReadonlyRuntimeLocked() bool {
	if h == nil {
		return false
	}
	engine := IsEngine(h.hello.Runtime)
	return runtimeextras.IsExternalEnforcedReadonlyRuntime(h.hello.Runtime, h.hello.Agent, engine)
}

func (h *Conn) ExternalEnforcedReadonlyRuntime() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.externalEnforcedReadonlyRuntimeLocked()
}

func (h *Conn) supportsEnforcedReadonlyLocked(launcherAgent string) bool {
	return h.supportsEnforcedReadonlyModeLocked(launcherAgent, true)
}

func (h *Conn) supportsEnforcedReadonlyModeLocked(launcherAgent string, checkNegotiated bool) bool {
	if h == nil {
		return false
	}
	engine := IsEngine(h.hello.Runtime)
	return runtimeextras.SupportsNegotiatedEnforcedReadonly(h.hello.Runtime, h.hello.Agent, launcherAgent, h.daemon, h.hello.Caps.RemoteAgent, h.hello.Caps.EnforceReadonly, engine, writeboundary.AgyReadonlySandboxSupported(), checkNegotiated && h.helloReplied, h.enforceReadonlySent, h.agySandboxSent)
}

func (h *Conn) supportsEnforcedReadonlyLockedForLauncher(launcher string) bool {
	if h == nil {
		return false
	}
	if launcher = cmp.Or(launcher, h.hello.Launcher); launcher == "" {
		return false
	}
	list := h.launcherListLocked()
	return runtimeextras.LauncherSupports(launcher, len(list), func(i int) (string, string) { return list[i].Name, list[i].Agent }, h.supportsEnforcedReadonlyLocked)
}

func (h *Conn) SupportsEnforcedReadonlyMode(checkNegotiated bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.supportsEnforcedReadonlyModeLocked("", checkNegotiated)
}

// enforcesReadonly: a session dispatched read-only is held to it on this connection.
func (h *Conn) EnforcesReadonly() bool {
	return h.Traits().ReadonlySandbox || h.ExternalEnforcedReadonlyRuntime()
}

func (h *Conn) LauncherIdentity(launcher string) (agent string, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	connAgent := cmp.Or(h.hello.Agent, h.hello.Runtime)
	list := h.launcherListLocked()
	return runtimeextras.LauncherIdentity(launcher, connAgent, h.hello.Runtime, h.hello.Launcher, len(list), func(i int) (string, string) {
		l := list[i]
		return l.Name, cmp.Or(l.Agent, connAgent)
	})
}

func (h *Conn) CurrentCapGen() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.capGen
}

func (h *Conn) SupportsChannelScope() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.ChannelScope
}

func (b *Directory) SupportsEnforcedReadonly(agent string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	var conns []*Conn
	for _, h := range b.conns {
		if !h.superseded {
			conns = append(conns, h)
		}
	}
	b.mu.Unlock()
	return slices.ContainsFunc(conns, func(h *Conn) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.ready && h.hello.Agent == agent && h.supportsEnforcedReadonlyLocked("")
	})
}

// label is what the apps call the runtime.
func (h *Conn) Label() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Name != "" {
		return h.hello.Name
	}
	return h.hello.Runtime
}

func SplitRuntimeChild(id string) (parent, child string, ok bool) {
	return runtimeextras.SplitChild(id, ValidID)
}

// runtimePreviews reads the previous snapshot only if a row or child reports nothing but
// the botmux sentinel. Ordinary snapshots need no index or extra lock.
func (h *Conn) RuntimePreviews() func(id, text string) string {
	var previous map[string]string
	return func(id, text string) string {
		clean := transcript.WithoutBotmuxSentinel(text)
		if clean != "" || text == "" {
			return clean
		}
		if previous == nil {
			h.mu.Lock()
			previous = runtimeextras.PreviewTextIndex(h.sessions)
			h.mu.Unlock()
		}
		return previous[id]
	}
}

// PreviousUpdated computes previous updated_at timestamps for zero-updated rows without copying h.sessions.
func (h *Conn) PreviousUpdated(hasZeroUpdated bool) map[string]time.Time {
	if h == nil || !hasZeroUpdated {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return runtimeextras.PreviousUpdated(h.sessions, hasZeroUpdated)
}

// ResumeArgv returns an isolated copy of how the terminal engine resumes session id.
func (h *Conn) ResumeArgv(id string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.resume[id])
}

// Row returns an isolated copy of this runtime's row for session id.
func (h *Conn) Row(id string) (proto.Session, bool) {
	if h == nil {
		return proto.Session{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	row, ok := h.rowLocked(id)
	if !ok {
		return proto.Session{}, false
	}
	return cloneSession(row), true
}

func (h *Conn) SetStopCause(id string, cause proto.StopCause) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopCauses == nil {
		h.stopCauses = map[string]proto.StopCause{}
	}
	h.stopCauses[id] = cause
}

// StopFacts captures the row and termination evidence at one point in time.
func (h *Conn) StopFacts(id string) (row proto.Session, rowOK, listed, closed bool, cause proto.StopCause, hasCause bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, rowOK = h.rowLocked(id)
	cause, hasCause = h.stopCauses[id]
	return cloneSession(row), rowOK, h.sessionsListed, h.closed[id], cause, hasCause
}

func (h *Conn) StopCause(id string) (proto.StopCause, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cause, ok := h.stopCauses[id]
	return cause, ok
}

func (h *Conn) ClearStopCause(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.stopCauses, id)
}

func (h *Conn) IsClosed(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed[id]
}

const pendingPlanModeTTL = 5 * time.Minute

func (h *Conn) NotePendingPlanMode(id, requested string, actor *proto.ModeActor) {
	if h == nil || id == "" || requested == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pendingPlanModes == nil {
		h.pendingPlanModes = map[string]runtimewire.PendingPlanMode{}
	}
	h.pendingPlanModes[id] = runtimewire.PendingPlanMode{Requested: requested, Actor: actor, At: time.Now()}
}

func (h *Conn) TakePendingPlanMode(id string) (runtimewire.PendingPlanMode, bool) {
	if h == nil || id == "" {
		return runtimewire.PendingPlanMode{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.pendingPlanModes[id]
	delete(h.pendingPlanModes, id)
	if !ok || time.Since(p.At) > pendingPlanModeTTL {
		return runtimewire.PendingPlanMode{}, false
	}
	return p, true
}

func (h *Conn) ClearPendingPlanMode(id string) {
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.pendingPlanModes, id)
}

// rowLocked looks up a session while the caller holds h.mu.
func (h *Conn) rowLocked(id string) (proto.Session, bool) {
	for _, s := range h.sessions {
		if s.SessionID == id {
			return s, true
		}
	}
	return proto.Session{}, false
}

// listLen is how many rows its last runtime.sessions kept.
func (h *Conn) ListLen() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}

func (h *Conn) SessionsCopy() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneSessions(h.sessions)
}

// runtimeHandoverWait bounds the wait for the runtime that takes a handed-over session.
const HandoverWait = 45 * time.Second

// companionAgent: the node runs agent beside its terminal CLI, in a companion whose runtime id and start host are the
// agent's name. Only a built-in agent has one: what a runtime says of itself does not count.
func CompanionAgent(agent string) bool {
	d, ok := agentdesc.DescriptorForFamily(agent)
	return ok && string(d.Identity.Family) == agent && d.Dispatch.Companion
}

func (h *Conn) EnforcedReadonlyMode(launcher string) string {
	l, _ := h.LauncherNamed(cmp.Or(launcher, h.HelloLauncher()))
	return secgate.EnforcedReadonlyMode(h.Agent(), l.PermissionModes)
}

func RouteID(runtimeID, sessionID string) proto.SessionRouteID {
	if runtimeID == "" {
		return proto.SessionRouteID(sessionID)
	}
	return proto.SessionRouteID(runtimeID + "/" + sessionID)
}

func (h *Conn) DeferColdAgyInput(ctx context.Context, id string, direct, recoverable bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, listed := h.rowLocked(id)
	return listed && nodeassistant.DeferColdAgyInput(ctx, direct, recoverable, row, h.agyACPActive)
}

func (h *Conn) WriteSupport() nodeassistant.WriteSupport {
	if h == nil {
		return nodeassistant.WriteSupport{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.hello.Caps
	return nodeassistant.ObserveWrites(cmp.Or(h.hello.Agent, h.hello.Runtime), h.daemon, c.RemoteAgent, c.Assistant && c.AssistantEnvironment, c.AssistantWriteBoundary, c.AssistantWriteProfiles, h.ready)
}

func (b *Directory) WriteProfilesConnected() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if b.readyMemberLocked(h) && h.WriteSupport().CanRefresh() {
			return true
		}
	}
	return false
}

func (h *Conn) Confinement(id string) string { return h.writes.Key(id) }

func (h *Conn) ApplyWriteProfile(params map[string]any, id string, p writeboundary.RuntimeProfile) {
	h.writes.Apply(params, id, p, h.WriteSupport())
}

// SyncWriteProfile checks the runtime's own confinement report independently
// of host PID attribution. An in-process runtime has no attributable peer PID.
func (b *Directory) SyncWriteProfile(h *Conn, snapshot execpolicy.Snapshot, pids map[string]int, reported map[string]bool, profiles map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.readyMemberLocked(h) {
		h.writes.Sync(h.WriteSupport(), snapshot, pids, reported, profiles, SessionID)
	}
}

func (h *Conn) RefreshWriteProfile(w nodeassistant.Writes, cfg proto.AssistantWriteBoundary, generation int64, id, cwd string, dirs func() []string) (map[string]any, error) {
	return w.Refresh(&h.writes, h.WriteSupport(), cfg, generation, id, cwd, dirs)
}

func (h *Conn) WritesStarted(id string, p writeboundary.RuntimeProfile, main, agy bool) {
	h.writes.Started(id, p, main, agy)
}

func (h *Conn) WritesSending(id string, p writeboundary.RuntimeProfile, main, agy bool) {
	h.writes.Sending(id, p, main, agy)
}

func (h *Conn) WritesSent(id string, p writeboundary.RuntimeProfile, main, agy, queued, steer bool) {
	h.writes.Sent(id, p, main, agy, queued, steer)
}

func (h *Conn) WritesAbandoned(id string) { h.writes.Abandoned(id) }
