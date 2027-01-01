package runtimeowner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var ErrAttestedSessionConflict = errors.New("session_id is already owned by a runtime")

var ErrOriginTokenRevoked = errors.New("origin_token was revoked during attestation")

// Directory owns the node's runtime connections and their session claims.
type Directory struct {
	mu       sync.Mutex
	roModeMu sync.Mutex // serializes read-only bind cleanup against delayed mode commits; order: roModeMu -> mu/b.mu
	serial   int
	conns    map[int]*Conn
	// Only a node-directed start can bind protected command input to a session.
	inputBindings map[string]*InputBinding
	// owner: session id -> the runtime listing it (the newest connection wins when two list the same id).
	owner     map[string]*Conn
	processes nodekit.SessionProcesses // where each listed session runs, recorded before the list is seen
	underWay  nodekit.StartsUnderWay
	// watches is the serving hub connection's book of watched sessions, replaced under mu (renewWatches). A Node goes
	// through hubWatches, which does not hand it the book of the connection that replaced its own.
	watches atomic.Pointer[runtimereg.Watches]
	// known: session id -> the runtime that listed it or said it has it, kept after it leaves the list. A runtime
	// lists only its recent sessions (DSH: the latest 80 of thousands), but an older one is still its own: calls
	// about it go to that runtime, never to the terminal host as a Claude session to resume (that sent a DSH
	// session's message to herdr, on a machine without herdr).
	known map[string]knownSession
	// remoteSessions latches session IDs ever associated with a remote assistant runtime (caps.assistant &&
	// caps.remote_agent) so disconnects or ownership changes never drop the confirm-writes posture.
	remoteSessions map[string]struct{}
	// unclaimed: ids no connected runtime had when asked, until when not to ask again, and what the runtime whose own
	// id it is answered then (runtimeFor).
	unclaimed map[string]unclaimedID
	// unlisted: runtime id -> the Claude transcripts it names as sessions of its own that it does not list, kept a
	// while after it left (runtimeunlisted.go).
	unlisted map[string]runtimereg.Unlisted
	// away: runtime id -> the rows of its last list whose conversation is a Claude transcript here, listed as not
	// running for a while after it left (runtimeaway.go).
	away       map[string]runtimereg.Away
	codexHomes runtimereg.CodexHomeRetention
	// forkLines caches each Claude transcript's fork lineage by path (runtimeunlisted.go).
	forkLines *runtimereg.ForkLineCache
	// rejoins: when the runtime socket opened and when each built-in companion the node relaunches last left, to tell
	// a runtime that is coming back from one that is away (runtimeextras.Rejoins). Set when made, then only read.
	rejoins *runtimeextras.Rejoins
	// codexClaims: runtime id -> the Codex app-server instances it serves itself, which the node does not attach to,
	// kept for codexclaims.Keep after it left (codex_instance_claims.go).
	codexClaims map[string]codexClaimsOf
	cards       *resident.CardTimes // when each card that waits was first asked for, over a restart of the node too
	// logf reports what an operator should fix (a launcher two runtimes offer); nil: nowhere. warned: said once each.
	logf   func(format string, args ...any)
	warned map[string]bool
	// hostOff says a runtime is an engine host the serving node does not enable (Node.engineHostOff, set by attach):
	// its launchers are neither listed nor started. nil: every runtime may offer launchers.
	hostOff func(runtime string) bool
	// started: sessions the hub started through a runtime (session.start), by session id: the runtime that started
	// it and when. Another runtime that comes to run one (pi's companion starts sessions in pi-web) is told the hub
	// drove it (runtime.driven), so its cards go to the phone first as the starter's would.
	started     map[string]startedSession
	compactions nodeassistant.RuntimeCompactions[*Conn]
	// agyWork: per-conversation Antigravity companion driving state, so the non-Linux presence fallback distinguishes
	// the companion's own turns and settling transcript exports from an external terminal agy (#14561).
	agyWork map[string]*agy.WorkTurn
	// lastInstance: runtime id -> most recent non-empty hello.Instance, used to distinguish same-instance reconnects
	// (whose persistent Assistant workers stay alive) from restarts/preemptions by a different instance.
	lastInstance map[string]string
	// lastDataDir: runtime id -> most recent cleaned non-empty DataDir, used to detect profile switches across reconnects.
	lastDataDir map[string]string
	// originStarts holds single-use pending origin attestation tokens registered by sendRuntimeInput before
	// invoking session.start or session.send on a verified built-in companion.
	originStarts map[string]*runtimereg.PendingToken[*Conn]
	// originEpoch tracks per-session monotonic revocation epochs so an in-flight attestSessionOrigin that
	// consumed a token before a concurrent demotion/close/interrupt cannot bind attestedPIDs after revocation.
	originEpoch     map[string]uint64
	originRevokeSeq uint64
	// timing holds the clock, handover/remove waits, and optional host-PID verifier; zero values use defaults.
	timing Timing
	// guestStarts holds single-use pending guest isolation attestation tokens registered before starting or sending
	// a guest/meeting.room conversation on a verified guest-isolated runtime (#20011).
	guestStarts map[string]*runtimereg.PendingToken[*Conn]
	// closedWorkers retains still-alive worker OS PIDs across soft clears (omission, hub detach, companion
	// reconnect) and hard revocations (clearAttestedWorker, clearAttestedWorkerPID, demoteAttestedWorker, bind
	// overwrite) so a closing/revoked worker cannot impersonate Owner Assistant or bypass guestCaller while its
	// OS process is still alive. Keyed by worker PID; guarded by b.mu.
	closedWorkers map[int]closedAssistantWorker
	// initialListGen increments on every runtime's first runtime.sessions delivery; guarded by b.mu.
	initialListGen       uint64
	lastFirstListed      string
	desktopMembershipRev uint64
	roStarts             *runtimebind.Windows // read-only starts under way and what the failed ones left; guarded by b.mu
}

const (
	// maxPendingOriginStarts caps concurrent unconsumed originStarts entries to bound memory and lock scans.
	MaxPendingOriginStarts = 256
)

// startedSession is who started a session for the hub, and when (runtimeRegistry.started).
type startedSession struct {
	runtime string
	at      time.Time
}

// drivenFor is how long after its start a session counts as driven from the hub (the runtime SDK's PHONE_DRIVEN_FOR).
const drivenFor = 6 * time.Hour

// maxStarted bounds runtimeRegistry.started; the oldest go first.
const maxStarted = 256

// noteStarted records that h started session id for the hub. Callers hold b.mu.
func (b *Directory) noteStarted(h *Conn, id string, now time.Time) {
	if b.started == nil {
		b.started = map[string]startedSession{}
	}
	b.started[id] = startedSession{runtime: h.hello.Runtime, at: now}
	for len(b.started) > maxStarted {
		oldest, at := "", now
		for k, v := range b.started {
			if !v.at.After(at) {
				oldest, at = k, v.at
			}
		}
		delete(b.started, oldest)
	}
}

// knownSession is the runtime a session belongs to, by the runtime's id (a reconnect is the same runtime).
type knownSession struct {
	Runtime, Label string
	RemoteAgent    bool
	ConnSerial     int
	ProfileGen     uint64
	At             time.Time
}

// unclaimedID is an id no connected runtime had (runtimeRegistry.unclaimed): until when it is not asked about again,
// and the not-found of the runtime whose own id it is, when that one said so (nil otherwise).
type unclaimedID struct {
	until time.Time
	gone  error
}

// maxKnown bounds the remembered sessions; the oldest go first.
const maxKnown = 8192

func New() *Directory {
	return NewFor(resident.NewCardTimes(""), nil)
}

// NewFor constructs a Directory that keeps card timings in cards and reports operator notices to logf.
func NewFor(cards *resident.CardTimes, logf func(format string, args ...any)) *Directory {
	return NewWith(cards, logf, Timing{})
}

func NewWith(cards *resident.CardTimes, logf func(format string, args ...any), timing Timing) *Directory {
	if cards == nil {
		cards = resident.NewCardTimes("")
	}
	b := &Directory{conns: map[int]*Conn{}, owner: map[string]*Conn{}, known: map[string]knownSession{}, remoteSessions: map[string]struct{}{}, unclaimed: map[string]unclaimedID{}, warned: map[string]bool{}, lastInstance: map[string]string{}, lastDataDir: map[string]string{}, originStarts: map[string]*runtimereg.PendingToken[*Conn]{}, guestStarts: map[string]*runtimereg.PendingToken[*Conn]{}, timing: timing, cards: cards, logf: logf, forkLines: runtimereg.NewForkLineCache(4000), roStarts: runtimebind.New(SplitRuntimeChild)}
	b.rejoins = runtimeextras.NewRejoins(b.Clock())
	b.RenewWatches()
	return b
}

func (b *Directory) Clock() time.Time {
	if b != nil && b.timing.now != nil {
		return b.timing.now()
	}
	return time.Now()
}

func (b *Directory) ForkLineCache() *runtimereg.ForkLineCache {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.forkLines == nil {
		b.forkLines = runtimereg.NewForkLineCache(4000)
	}
	return b.forkLines
}

// setHostOff replaces how launcher ownership excludes engine runtimes the serving node does not enable.
func (b *Directory) SetHostOff(off func(runtime string) bool) {
	b.mu.Lock()
	b.hostOff = off
	b.mu.Unlock()
}

// warnOnce logs a message once per key. Callers hold b.mu.
func (b *Directory) warnOnce(key, format string, args ...any) {
	if b.logf == nil || b.warned[key] {
		return
	}
	b.warned[key] = true
	b.logf(format, args...)
}

// withShell merges runtime launchers with the login shell's, replacing only discovered CLI fallbacks. An explicit
// shell definition keeps its name (runtimeStart), so the form lists it once. Where the start's host is an
// engine runtime that runs only its own launchers, its list is its own and it runs its provider of the name
// (engineHostLaunchers, runtimeOfIn; runtimes_samekind.go). Logged once per name.
func (b *Directory) WithShell(runtime, shell []proto.Launcher) []proto.Launcher {
	out := runtimereg.MergeShellLaunchers(runtime, shell)
	// MergeShellLaunchers kept the shell slice's backing array semantics; the
	// warning path below needs the same name index, so rebuild it.
	var agyRuntime *proto.Launcher
	for _, launcher := range runtime {
		if CompanionAgent(launcher.Source) && launcher.Name == launcher.Source && launcher.Agent == launcher.Source && launcher.Assistant && b.DiscoveredAgyAssistant() != nil {
			cp := launcher
			agyRuntime = &cp
		}
	}
	for _, l := range runtimeextras.ShellLauncherConflicts(runtime, shell) {
		b.mu.Lock()
		b.warnOnce("shell launcher "+l.Name, "runtime %s: launcher %q has the name of a launcher in the login shell, which a start in a terminal host "+"runs instead; a start whose host is %s runs its own", l.Source, l.Name, l.Source)
		b.mu.Unlock()
	}
	runtimeextras.ApplyAgyShellAssistantMetadata(out, agyRuntime, launchers.HasDiscoveredAgyWrapperEnv)
	return out
}

func ShellLauncherNames() map[string]bool {
	list := mprobe.DefaultDiscovery.List()
	return runtimeextras.ShellLauncherNames(len(list), func(i int) (string, bool) {
		l := list[i]
		return l.Name, l.RuntimeFallback
	})
}

// hello records h's runtime.hello unless another process holds the same runtime id. A ready connection with that id
// and another instance is a second process configured alike: refused with runtime_conflict (one of them needs another
// id). One with the same instance is this process's earlier connection — it reconnected before the node saw the old
// socket close — returned as stale for the caller to close. A runtime that sends no instance (an older SDK) is let in
// as before: the newest connection answers for the id.
//
// The ids in daemons.json (reserved) are the daemons' (daemons.go): a runtime on the socket may not take one, and a
// daemon whose id a runtime on the socket already has stays out until that one leaves (it is dialed again). A daemon's
// link says hello with the config's id and an instance of its own, so its next connection is its own again.
func (b *Directory) Hello(h *Conn, hello runtimewire.Hello, reserved func(string) bool, preempt func(was runtimewire.Hello, daemon bool) bool) (stale []*Conn, err error) {
	stale, _, err = b.RegisterHello(h, hello, reserved, preempt)
	return stale, err
}

func (b *Directory) RegisterHello(h *Conn, hello runtimewire.Hello, reserved func(string) bool, preempt func(was runtimewire.Hello, daemon bool) bool) (stale []*Conn, replacedSessions []string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: "runtime connection is no longer active"}
	}
	h.mu.Lock()
	daemon, proc := h.daemon, h.proc
	h.mu.Unlock()
	switch {
	case daemon != "" && hello.Runtime != daemon:
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("daemon %s said hello as %q", daemon, hello.Runtime)}
	case daemon == "" && reserved != nil && reserved(hello.Runtime):
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("runtime id %q is reserved by a daemon in daemons.json; give this runtime another id", hello.Runtime)}
	}
	prevInstance := b.lastInstance[hello.Runtime]
	prevDataDir := b.lastDataDir[hello.Runtime]
	cleanHelloDir := ""
	if d := strings.TrimSpace(hello.DataDir); d != "" {
		cleanHelloDir = filepath.Clean(d)
	}
	staleDirChanged := false
	for _, o := range b.conns {
		if o == h || !b.memberLocked(o) {
			continue
		}
		o.mu.Lock()
		same := o.ready && o.hello.Runtime == hello.Runtime
		said, instance := o.hello, o.hello.Instance
		oDir := strings.TrimSpace(o.hello.DataDir)
		onSocket, was, agent := o.daemon == "", o.proc, o.hello.Agent
		o.mu.Unlock()
		if !same {
			continue
		}
		proc = proc.InPlaceOf(was, agent, hello.Runtime)
		if daemon != "" && onSocket {
			return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("runtime id %q is in use by a runtime on this machine's socket", hello.Runtime)}
		}
		if preempt != nil && preempt(said.Clone(), !onSocket) {
			if instance != "" {
				prevInstance = instance
			}
			if oDir != "" && cleanHelloDir != "" && filepath.Clean(oDir) != cleanHelloDir {
				staleDirChanged = true
			}
			stale = append(stale, o)
			continue
		}
		if instance == "" || hello.Instance == "" {
			continue
		}
		if instance != hello.Instance {
			return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: fmt.Sprintf("another process is connected to this node as runtime %q", hello.Runtime)}
		}
		if oDir != "" && cleanHelloDir != "" && filepath.Clean(oDir) != cleanHelloDir {
			staleDirChanged = true
		}
		stale = append(stale, o)
	}
	// The admission callbacks can overlap a peer closing. Commit no changes
	// to existing owners if the new connection ended during arbitration.
	if h.Ended() {
		return nil, nil, &rpc.Error{Code: "runtime_conflict", Message: "runtime connection is no longer active"}
	}
	instChanged := prevInstance != "" && hello.Instance != "" && prevInstance != hello.Instance
	dirChanged := staleDirChanged || (prevDataDir != "" && cleanHelloDir != "" && prevDataDir != cleanHelloDir)
	isDeskHello := IsAgyDesktopRuntimeHello(hello)
	drop := map[string]struct{}{}
	if instChanged || dirChanged {
		for _, o := range stale {
			for sid, owner := range b.owner {
				if owner == o {
					drop[sid] = struct{}{}
				}
			}
		}
		for sid, k := range b.known {
			if k.Runtime == hello.Runtime {
				if owner := b.owner[sid]; owner == nil || slices.Contains(stale, owner) {
					drop[sid] = struct{}{}
					if isDeskHello || dirChanged {
						delete(b.known, sid)
					}
				}
			}
		}
	}
	if isDeskHello {
		liveRT := map[string]bool{hello.Runtime: true}
		for _, o := range b.conns {
			if o == h || !b.memberLocked(o) || slices.Contains(stale, o) {
				continue
			}
			o.mu.Lock()
			if o.ready && o.hello.Runtime != "" {
				liveRT[o.hello.Runtime] = true
			}
			o.mu.Unlock()
		}
		for sid, k := range b.known {
			if k.Runtime == hello.Runtime && (b.owner[sid] == nil || slices.Contains(stale, b.owner[sid]) || k.ConnSerial != h.serial) {
				delete(b.known, sid)
			} else if IsAgyDesktopSessionID(sid) && b.owner[sid] == nil && !liveRT[k.Runtime] {
				drop[sid] = struct{}{}
				delete(b.known, sid)
			}
		}
	}
	if len(drop) > 0 {
		replacedSessions = make([]string, 0, len(drop))
		for sid := range drop {
			replacedSessions = append(replacedSessions, sid)
		}
	}
	for _, o := range stale {
		o.superseded = true
		b.drainConnWorkersLocked(o)
	}
	if hello.Instance != "" {
		if b.lastInstance == nil {
			b.lastInstance = map[string]string{}
		}
		b.lastInstance[hello.Runtime] = hello.Instance
	}
	if cleanHelloDir != "" {
		if b.lastDataDir == nil {
			b.lastDataDir = map[string]string{}
		}
		b.lastDataDir[hello.Runtime] = cleanHelloDir
	}
	b.drainConnWorkersLocked(h)
	h.mu.Lock()
	h.acceptHello(hello)
	h.ready, h.proc = true, proc
	h.updateOnly, h.updatePackage, h.updateRuntime = false, "", ""
	if h.daemon == "" {
		h.hostPIDs = cleanHostPIDs(hello.HostPIDs)
		h.hostProcIDs = b.identifyHostPIDs(h.hostPIDs, nil)
	}
	h.driverHello = remotedriver.NewNodeHello(h.peer, hello.Runtime, hello.Agent, hello.Name, hello.Caps.Start, hello.Caps.Send, hello.Caps.Interrupt, hello.Caps.Close, hello.Caps.DriverSPI, hello.Driver, h.serial)
	h.capGen++
	h.mu.Unlock()
	if IsAgyDesktopRuntimeHello(hello) {
		for sid := range b.unclaimed {
			if IsAgyDesktopSessionID(sid) {
				delete(b.unclaimed, sid)
			}
		}
	}
	if IsAgyDesktopRuntimeHello(hello) || len(stale) > 0 {
		b.desktopMembershipRev++
	}
	if len(stale) > 0 {
		b.recomputeOwners()
	}
	return stale, replacedSessions, nil
}

func (b *Directory) ActiveInstance(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.byRuntime(id)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	inst := h.hello.Instance
	h.mu.Unlock()
	return inst, true
}

func (b *Directory) UnownedSessions(sessions []string) []string {
	if len(sessions) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(sessions))
	for _, sid := range sessions {
		if sid != "" && b.owner[sid] == nil {
			out = append(out, sid)
		}
	}
	return out
}

// markRemoteLocked latches id (or its parent for a subagent) as having belonged to a remote assistant runtime.
// Callers hold b.mu.
func (b *Directory) markRemoteLocked(id string) {
	if id == "" {
		return
	}
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	if b.remoteSessions == nil {
		b.remoteSessions = map[string]struct{}{}
	}
	b.remoteSessions[id] = struct{}{}
	if k, ok := b.known[id]; ok {
		k.RemoteAgent = true
		b.known[id] = k
	}
}

func (b *Directory) MarkRemote(id string) {
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	b.markRemoteLocked(id)
	b.mu.Unlock()
}

// remember records that id belongs to h's runtime. Callers hold b.mu and h.mu.
func (b *Directory) remember(h *Conn, id string, now time.Time) {
	label := cmp.Or(h.hello.Name, h.hello.Runtime)
	isRemote := b.known[id].RemoteAgent || (h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent)
	if _, latched := b.remoteSessions[id]; latched {
		isRemote = true
	}
	if isRemote {
		b.markRemoteLocked(id)
	}
	b.known[id] = knownSession{Runtime: h.hello.Runtime, Label: label, RemoteAgent: isRemote, ConnSerial: h.serial, ProfileGen: h.profileGen, At: now}
	delete(b.unclaimed, id)
	if len(b.known) > maxKnown {
		oldest := make([]string, 0, len(b.known))
		for k := range b.known {
			oldest = append(oldest, k)
		}
		sort.Slice(oldest, func(i, j int) bool { return b.known[oldest[i]].At.Before(b.known[oldest[j]].At) })
		for _, k := range oldest[:len(oldest)-maxKnown*3/4] {
			delete(b.known, k)
			b.compactions.ForgetSettled(k)
		}
	}
}

// byRuntime is the newest ready connection of the runtime with this id, nil when it is not connected. Callers hold b.mu.
func (b *Directory) byRuntime(rt string) *Conn {
	var best *Conn
	for _, h := range b.conns {
		if !b.readyMemberLocked(h) {
			continue
		}
		h.mu.Lock()
		ok := h.hello.Runtime == rt
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best
}

// Connected reports whether a runtime that said hello as rt is connected now.
func (b *Directory) Connected(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byRuntime(rt) != nil
}

// belongs is the runtime a session belongs to: the connection listing it, else the connected runtime that listed it
// before; known: it belongs to a runtime (connected or not), with that runtime's name. A subagent of a runtime's
// session ("<parent>@<child>", splitRuntimeChild) belongs to the parent's runtime, which answers for it.
//
// A session its runtime no longer lists and names as one of its Claude transcripts instead (unlisted_transcripts: an
// agent archived in Paseo, runtimeunlisted.go) is no longer the runtime's to answer for, whatever it listed before:
// it is a Claude session not running, read from its transcript, which a message has the machine's engine take over
// (continueInRuntime). Sent to the runtime, every call about it was refused until the node restarted and forgot it.
func (b *Directory) Belongs(id string) (*Conn, string, bool) {
	h, _, label, known := b.BelongsGen(id)
	return h, label, known
}

func (b *Directory) BelongsGen(id string) (h *Conn, gen uint64, label string, known bool) {
	if b == nil || id == "" {
		return nil, 0, "", false
	}
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if o := b.owner[id]; b.readyMemberLocked(o) {
		h, known = o, true
	} else if k, ok := b.known[id]; ok && !b.namesUnlisted(k.Runtime, id) {
		label, known = k.Label, true
		if k.ConnSerial > 0 {
			if c := b.conns[k.ConnSerial]; b.readyMemberLocked(c) {
				c.mu.Lock()
				if c.profileGen == k.ProfileGen {
					h, gen = c, c.profileGen
				}
				c.mu.Unlock()
				if h != nil {
					return h, gen, label, known
				}
			}
		}
		if IsAgyDesktopSessionID(id) {
			if b.hasPreHelloConnLocked(b.Clock()) {
				return nil, 0, "", false
			}
			for _, o := range b.conns {
				if !o.superseded && o.IsAgyDesktopRuntime() {
					return nil, 0, "", false
				}
			}
			return nil, 0, label, known
		}
		h = b.byRuntime(k.Runtime)
	}
	if h != nil {
		h.mu.Lock()
		gen = h.profileGen
		h.mu.Unlock()
	}
	return h, gen, label, known
}

// owns: the session's calls and pushes are h's (it lists the session, or listed or claimed it before).
func (b *Directory) Owns(h *Conn, id string) bool {
	got, _, _ := b.Belongs(id)
	return got != nil && got == h
}

// LiveOwner reports whether h currently owns id as an active live session in b.owner (not archived, deleted,
// offline, or closed). Unlike owns, it never falls back to historical b.known records.
func (b *Directory) LiveOwner(h *Conn, id string) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) || b.owner[id] != h {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || h.closed[id] {
		return false
	}
	row, ok := h.rowLocked(id)
	return ok && runtimereg.LiveSessionRow(row)
}

// isRemoteSession reports whether id (or any listing/claimed metadata for it) has been associated with a remote
// assistant runtime, failing closed on ambiguous ownership across multiple connections.
func (b *Directory) IsRemoteSession(id string) bool {
	if b == nil || id == "" {
		return false
	}
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.remoteSessions[id]; ok {
		return true
	}
	if k, ok := b.known[id]; ok && k.RemoteAgent {
		return true
	}
	if o := b.owner[id]; o != nil && o.RemoteAgent() {
		return true
	}
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		isRemoteConn := h.ready && h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
		hasRow := false
		if isRemoteConn {
			for _, s := range h.sessions {
				if s.SessionID == id {
					hasRow = true
					break
				}
			}
		}
		h.mu.Unlock()
		if hasRow {
			return true
		}
	}
	if k, ok := b.known[id]; ok && !b.namesUnlisted(k.Runtime, id) {
		if h := b.byRuntime(k.Runtime); h != nil && h.RemoteAgent() {
			return true
		}
	}
	return false
}

// Claim records that active connection h has the session (it answered for it).
func (b *Directory) Claim(h *Conn, id string) {
	if b == nil || h == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return
	}
	h.mu.Lock()
	b.remember(h, id, b.Clock())
	h.mu.Unlock()
}

// ProbeState atomically snapshots h's profile generation and whether it is active, ready, and has pushed its first list.
func (b *Directory) ProbeState(h *Conn) (gen uint64, listed bool, ok bool) {
	if b == nil || h == nil {
		return 0, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return 0, false, false
	}
	h.mu.Lock()
	gen, listed, ok = h.profileGen, h.sessionsListed, h.ready
	h.mu.Unlock()
	return gen, listed, ok
}

// UnclaimPeerAtGen records a not-found probe result for a single runtime peer only if that peer is still active at
// expectGen and no connection owns or remembers id. Returns false when the probe result is stale.
func (b *Directory) UnclaimPeerAtGen(h *Conn, id string, expectGen uint64, isDesktop bool, gone error) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, _, err := b.checkPeerGenLocked(h, isDesktop, expectGen, true); err != nil {
		return false
	}
	if b.owner[id] != nil {
		return false
	}
	if _, known := b.known[id]; known {
		return false
	}
	now := b.Clock()
	if isDesktop {
		if b.hasPreHelloConnLocked(now) {
			return false
		}
		if _, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
			return false
		}
	}
	for k, u := range b.unclaimed {
		if now.After(u.until) {
			delete(b.unclaimed, k)
		}
	}
	b.unclaimed[id] = unclaimedID{until: now.Add(time.Minute), gone: gone}
	return true
}

func (b *Directory) awayErr(label string) error {
	coming := b != nil && b.rejoins != nil && b.rejoins.Coming(label, b.Clock())
	return runtimeextras.Away(i18n.En, label, coming)
}

func (b *Directory) ClaimAtGen(h *Conn, id string, isDesktop bool, expectGen uint64) (uint64, error) {
	return b.ClaimHandoverAtGen(h, nil, id, isDesktop, expectGen)
}

func (b *Directory) ClaimHandoverAtGen(h, from *Conn, id string, isDesktop bool, expectGen uint64) (uint64, error) {
	if b == nil || h == nil || id == "" {
		return 0, b.awayErr("")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, _, err := b.checkPeerGenLocked(h, isDesktop, expectGen, true); err != nil {
		return 0, err
	}
	if from == nil {
		if b.owner[id] != nil && b.owner[id] != h {
			return 0, b.awayErr(h.Label())
		}
	} else if b.owner[id] != nil && b.owner[id] != from {
		return 0, b.awayErr(h.Label())
	}
	var memRev uint64
	if isDesktop {
		rev, err := b.checkDesktopClaimLocked(h, from, id, expectGen)
		if err != nil {
			return 0, err
		}
		memRev = rev
	}
	h.mu.Lock()
	if from != nil {
		if _, listed := h.rowLocked(id); listed || h.closed[id] {
			h.mu.Unlock()
			return 0, b.awayErr(h.Label())
		}
	}
	b.remember(h, id, b.Clock())
	h.mu.Unlock()
	return memRev, nil
}

func (b *Directory) checkDesktopClaimLocked(h, from *Conn, id string, expectGen uint64) (uint64, error) {
	if b.hasPreHelloConnLocked(b.Clock()) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return 0, b.awayErr(rt)
	}
	other, matched := runtimeextras.DesktopClaimPeers(b.listedDesktopPeersByPrefixLocked(id), h, from, func(p PeerGen, c *Conn) bool { return p.conn == c }, func(p PeerGen) uint64 { return p.gen }, expectGen)
	if other != 1 || !matched {
		return 0, b.awayErr(h.Label())
	}
	return b.desktopMembershipRev, nil
}

func (b *Directory) otherConnHasSessionLocked(h *Conn, id string) bool {
	return runtimeextras.AnyOtherConnHasSession(b.conns, h, id, func(o *Conn) bool { return o.superseded }, func(o *Conn, sid string) bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.ContainsFunc(o.sessions, func(row proto.Session) bool { return row.SessionID == sid })
	})
}

func (b *Directory) AcceptForkID(h *Conn, id string, isDesktop bool, gen, capGen uint64, start runtimebind.Start, bindingFacts, stateBindingFacts func() (ids []string, runtimeID string, dispatch, conflict bool), persist func()) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, _, err := b.checkPeerGenLocked(h, isDesktop, gen, true); err != nil {
		return err
	}
	if b.owner[id] != nil && b.owner[id] != h {
		return b.awayErr(h.Label())
	}
	if isDesktop {
		if _, err := b.checkDesktopClaimLocked(h, nil, id, gen); err != nil {
			return err
		}
	}
	var ids, stateIDs []string
	boundRT, dispatch, conflict, stateRT, stateDispatch, stateConflict := "", false, false, "", false, false
	if bindingFacts != nil {
		ids, boundRT, dispatch, conflict = bindingFacts()
	}
	if stateBindingFacts != nil {
		stateIDs, stateRT, stateDispatch, stateConflict = stateBindingFacts()
	}
	if conflict || stateConflict {
		return b.awayErr(h.Label())
	}
	strict := start.Readonly()
	if strict {
		if b.roStarts.Refuses(start, id, slices.Concat(ids, stateIDs)...) ||
			b.otherConnHasSessionLocked(h, id) || (boundRT != "" && boundRT != h.ID()) || (stateRT != "" && stateRT != h.ID()) {
			return b.awayErr(h.Label())
		}
	} else {
		if b.roStarts.Pending(ids...) || b.roStarts.Pending(stateIDs...) {
			return b.awayErr(h.Label())
		}
		if _, ok := b.roStarts.CheckPlain(start, id, boundRT != "" || stateRT != "" || dispatch || stateDispatch); !ok {
			return b.awayErr(h.Label())
		}
	}
	h.mu.Lock()
	if h.superseded || h.profileGen != gen || (strict && h.capGen != capGen) {
		h.mu.Unlock()
		return b.awayErr(h.Label())
	}
	b.remember(h, id, b.Clock())
	h.mu.Unlock()
	if persist != nil {
		persist()
	}
	return nil
}

func (b *Directory) AskablePeers(id string) []PeerGen {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && b.Clock().Before(u.until) {
		return nil
	}
	conns := b.readyLocked()
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial > conns[j].serial })
	out := make([]PeerGen, len(conns))
	for i, c := range conns {
		c.mu.Lock()
		out[i] = PeerGen{conn: c, gen: c.profileGen}
		c.mu.Unlock()
	}
	return out
}

// Unclaim notes that no runtime had the session; it is not asked about again for a minute.
func (b *Directory) Unclaim(id string, gone error) { b.UnclaimAtGen(id, gone, nil, false) }

func (b *Directory) UnclaimAtGen(id string, gone error, peers []PeerGen, isDesktop bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Clock()
	if b.owner[id] != nil {
		return false
	}
	if _, ok := b.known[id]; ok {
		return false
	}
	if isDesktop {
		if b.hasPreHelloConnLocked(now) {
			return false
		}
		if _, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
			return false
		}
	}
	seen := make(map[*Conn]bool, len(peers))
	for _, p := range peers {
		if _, _, err := b.checkPeerGenLocked(p.conn, isDesktop, p.gen, true); err != nil {
			return false
		}
		seen[p.conn] = true
	}
	if peers != nil {
		for _, c := range b.readyLocked() {
			if isDesktop && !c.IsAgyDesktopRuntime() {
				continue
			}
			if !c.Quarantined() && !seen[c] {
				return false
			}
		}
	}
	for k, u := range b.unclaimed {
		if now.After(u.until) {
			delete(b.unclaimed, k)
		}
	}
	b.unclaimed[id] = unclaimedID{until: now.Add(time.Minute), gone: gone}
	return true
}

func (b *Directory) ReadyPeers() []PeerGen {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	conns := b.readyLocked()
	out := make([]PeerGen, len(conns))
	for i, c := range conns {
		c.mu.Lock()
		out[i] = PeerGen{conn: c, gen: c.profileGen}
		c.mu.Unlock()
	}
	return out
}

// goneOf is the not-found the runtime whose own id it is gave for session id when it was asked lately (unclaim); nil
// when none did, or longer ago than a minute.
func (b *Directory) GoneOf(id string) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if u, ok := b.unclaimed[id]; ok && u.gone != nil && b.Clock().Before(u.until) {
		return u.gone
	}
	return nil
}

// ready are the connections that said hello.
func (b *Directory) Ready() []*Conn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyLocked()
}

func (b *Directory) readyLocked() []*Conn {
	var out []*Conn
	for _, h := range b.conns {
		if b.readyMemberLocked(h) {
			out = append(out, h)
		}
	}
	return out
}

// renewWatches gives the hub connection served from now on (or none) an empty book and ends the last one's.
func (b *Directory) RenewWatches() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watches.Swap(&runtimereg.Watches{}).End()
}

// AssistantIn is the connected runtime that runs assistant conversations (caps.assistant in its hello) whose process
// is one of pids, nil when none is.
func (b *Directory) AssistantIn(pids []int) *Conn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.Ended() {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && h.pid > 0 && slices.Contains(pids, h.pid)
		h.mu.Unlock()
		if ok {
			return h
		}
	}
	return nil
}

func cleanHostPIDs(pids []int) []int {
	return runtimereg.CleanHostPIDs(pids, os.Getpid())
}

func (b *Directory) identifyHostPIDFn() func(int) osproc.ProcIdentity {
	if b != nil && b.timing.identifyPID != nil {
		return b.timing.identifyPID
	}
	return osproc.Identify
}

func (b *Directory) hostPIDStillIsFn() func(osproc.ProcIdentity, int) bool {
	if b != nil && b.timing.pidStillIs != nil {
		return b.timing.pidStillIs
	}
	return func(id osproc.ProcIdentity, pid int) bool { return id.StillIs(pid) }
}

func (b *Directory) identifyHostPIDs(pids []int, prev map[int]osproc.ProcIdentity) map[int]osproc.ProcIdentity {
	return runtimereg.IdentifyPIDs(pids, prev, b.identifyHostPIDFn(), b.hostPIDStillIsFn())
}

func (b *Directory) hostPIDMatches(pid int, procIDs map[int]osproc.ProcIdentity) bool {
	return runtimereg.PIDMatches(pid, procIDs, b.hostPIDStillIsFn())
}

func (b *Directory) SetHostPIDs(h *Conn, pids []int) bool {
	if b == nil || h == nil {
		return false
	}
	cleaned := cleanHostPIDs(pids)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	accepted := h.ready && h.daemon == ""
	if accepted {
		h.hostPIDs = cleaned
		h.hostProcIDs = b.identifyHostPIDs(cleaned, h.hostProcIDs)
	}
	h.mu.Unlock()
	return accepted
}

// SetSessionPIDs records per-session worker OS PIDs reported by a connected local runtime.
func (b *Directory) SetSessionPIDs(h *Conn, pids map[string]int) bool {
	if b == nil || h == nil {
		return false
	}
	byPID, pidList := runtimereg.CleanSessionPIDs(pids, os.Getpid(), ValidID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	accepted := h.ready && h.daemon == ""
	if accepted {
		b.processes.Own(h.pid, byPID, func(pid int) []int { return toolgate.Lineage(pid, parentPID) })
		h.sessionPIDs = byPID
		h.sessionProcIDs = b.identifyHostPIDs(pidList, h.sessionProcIDs)
	}
	h.mu.Unlock()
	return accepted
}

// SessionForPID returns the session ID pinned to a verified per-session worker PID on h, or "".
func (b *Directory) SessionForPID(h *Conn, pid int) string {
	if b == nil || h == nil || pid <= 1 {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || h.daemon != "" || len(h.sessionPIDs) == 0 {
		return ""
	}
	sid, ok := h.sessionPIDs[pid]
	if !ok || !b.hostPIDMatches(pid, h.sessionProcIDs) {
		return ""
	}
	return sid
}

func (b *Directory) VisitorRunsAlone(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processes.Alone(id)
}

// StrayOf is nodekit.SessionProcesses.StrayOf.
func (b *Directory) StrayOf(session string) string {
	if b == nil || session == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processes.StrayOf(session)
}

// ownerOfProcess is the session that process pid alone runs, and its runtime's process, as nodekit.SessionProcesses says.
func (b *Directory) OwnerOfProcess(pid int) (session string, runtime int) {
	if b == nil {
		return "", 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processes.OwnerOf(pid)
}

// recordProcessesLocked records where h's sessions run, before its list is seen. Callers hold b.mu.
func (b *Directory) recordProcessesLocked(h *Conn, rows []proto.Session) {
	h.mu.Lock()
	pid, proc, own := h.pid, h.proc, nodekit.OwnPi(h.hello.Agent, h.hello.Runtime)
	h.mu.Unlock()
	b.processes.List(proc, own, func(add func([]proto.Session)) {
		if h.mu.Lock(); !h.guestIsolationLocked() { // else each of its sessions has a process of its own, which it attests
			add(rows)
		}
		h.mu.Unlock()
		for _, o := range b.conns {
			if o.mu.Lock(); o != h && !o.superseded && o.pid == pid {
				add(o.sessions)
			}
			o.mu.Unlock()
		}
	})
}

// RunsIn is the process session id runs in, as nodekit.SessionProcesses.Where says; kept is what its record says.
func (b *Directory) RunsIn(id, kept string) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.processes.Where(id, kept)
}

func (b *Directory) PIDOf(runtime string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, pid, _ := b.byRuntime(runtime).Identity()
	return pid
}

// localIn is the connected local (non-daemon) runtime whose process (or verified sibling host PID
// or per-session worker PID) is a strict ancestor of pids[0], along with its index in pids,
// or (nil, -1) when none is.
// When more than one runtime appears in pids, the closest ancestor (smallest index > 0, then newest serial) wins.
func (b *Directory) LocalIn(pids []int) (*Conn, int) {
	if b == nil || len(pids) < 2 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *Conn
	bestIdx := -1
	consider := func(h *Conn, rpid int) {
		if rpid <= 0 {
			return
		}
		if idx := slices.Index(pids, rpid); idx > 0 && (bestIdx < 0 || idx < bestIdx || (idx == bestIdx && h.serial > best.serial)) {
			best, bestIdx = h, idx
		}
	}
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.Ended() {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == ""
		rpid := h.pid
		hosts := slices.Clone(h.hostPIDs)
		var hostProcIDs map[int]osproc.ProcIdentity
		if len(h.hostProcIDs) > 0 {
			hostProcIDs = make(map[int]osproc.ProcIdentity, len(h.hostProcIDs))
			for k, v := range h.hostProcIDs {
				hostProcIDs[k] = v
			}
		}
		var sessPIDs []int
		var sessProcIDs map[int]osproc.ProcIdentity
		if len(h.sessionPIDs) > 0 {
			sessPIDs = make([]int, 0, len(h.sessionPIDs))
			for sp := range h.sessionPIDs {
				sessPIDs = append(sessPIDs, sp)
			}
			if len(h.sessionProcIDs) > 0 {
				sessProcIDs = make(map[int]osproc.ProcIdentity, len(h.sessionProcIDs))
				for k, v := range h.sessionProcIDs {
					sessProcIDs[k] = v
				}
			}
		}
		h.mu.Unlock()
		if !ok {
			continue
		}
		consider(h, rpid)
		for _, hp := range hosts {
			if !b.hostPIDMatches(hp, hostProcIDs) {
				continue
			}
			consider(h, hp)
		}
		for _, sp := range sessPIDs {
			if !b.hostPIDMatches(sp, sessProcIDs) {
				continue
			}
			consider(h, sp)
		}
	}
	return best, bestIdx
}

// localAgyDesktopIn matches a connected local Antigravity Desktop runtime against externally discovered
// desktop host PIDs (hub_<port>.json) when the companion has not explicitly reported runtime.host_pids.
func (b *Directory) LocalAgyDesktopIn(pids, hostPIDs []int) (*Conn, int) {
	if b == nil || len(pids) < 2 || len(hostPIDs) == 0 {
		return nil, -1
	}
	bestIdx := -1
	for _, hp := range hostPIDs {
		if hp <= 1 {
			continue
		}
		if idx := slices.Index(pids, hp); idx > 0 && (bestIdx < 0 || idx < bestIdx) {
			bestIdx = idx
		}
	}
	if bestIdx < 0 {
		return nil, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *Conn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		if h.Ended() {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.daemon == "" && len(h.hostPIDs) == 0 && (h.hello.Runtime == agyDesktopRuntimeID || h.hello.Agent == agyDesktopRuntimeID)
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	if best == nil {
		return nil, -1
	}
	return best, bestIdx
}

// uniqueLiveSessionWithSuffix returns the single active session currently owned by h in b.owner whose ID ends
// with suffix, or "" if none or more than one matches. Unlike uniqueSessionWithSuffix, it never falls back to
// historical b.known records and ignores offline, archived, deleted, or closed rows.
func (b *Directory) UniqueLiveSessionWithSuffix(h *Conn, suffix string) string {
	if b == nil || h == nil || suffix == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready {
		return ""
	}
	found := ""
	for id, owner := range b.owner {
		if owner != h || !strings.HasSuffix(id, suffix) || h.closed[id] {
			continue
		}
		row, ok := h.rowLocked(id)
		if !ok || !runtimereg.LiveSessionRow(row) {
			continue
		}
		if found != "" && found != id {
			return ""
		}
		found = id
	}
	return found
}

// uniqueSessionWithSuffix returns the single session owned by h whose ID ends with suffix,
// or "" if none or more than one matches.
func (b *Directory) uniqueSessionWithSuffix(h *Conn, suffix string) string {
	if b == nil || h == nil || suffix == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	found := ""
	consider := func(id string) bool {
		if !strings.HasSuffix(id, suffix) {
			return true
		}
		if found != "" && found != id {
			found = ""
			return false
		}
		found = id
		return true
	}
	for id, owner := range b.owner {
		if owner == h && !consider(id) {
			return ""
		}
	}
	h.mu.Lock()
	rt := h.hello.Runtime
	h.mu.Unlock()
	if rt != "" && b.byRuntime(rt) == h {
		for id, k := range b.known {
			if k.Runtime == rt && b.owner[id] == nil && !b.namesUnlisted(rt, id) {
				if !consider(id) {
					return ""
				}
			}
		}
	}
	return found
}

func (b *Directory) ClearAssistantPIDs() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		h.mu.Lock()
		for id, wpid := range h.assistantPIDs {
			attested := h.attestedPIDs[id].pid == wpid
			procID := h.assistantProcIDs[id]
			if attested && h.attestedPIDs[id].procID.Start != "" {
				procID = h.attestedPIDs[id].procID
			}
			b.recordClosedWorkerLocked(h.pid, h.procID, id, wpid, procID, false, attested)
		}
		h.assistantPIDs = nil
		h.assistantProcIDs = nil
		h.mu.Unlock()
	}
}

func (b *Directory) SetAssistantPIDs(h *Conn, reports map[string]int, isAssistant func(string) bool) bool {
	h.mu.Lock()
	pid := h.pid
	ready := h.ready && h.hello.Caps.Assistant
	h.mu.Unlock()
	if !ready || pid <= 0 {
		return false
	}
	verified := make(map[string]int)
	verifiedProcIDs := make(map[string]osproc.ProcIdentity)
	counts := make(map[int]int)
	// A process reported for two sessions is shared, even when one of those
	// sessions is an ordinary Agent. Never grant it assistant authority.
	for _, worker := range reports {
		counts[worker]++
	}
	for id, worker := range reports {
		if counts[worker] == 1 && SessionID(id) && toolgate.StrictDescendant(worker, pid, parentPID) && isAssistant(id) {
			verified[id] = worker
			verifiedProcIDs[id] = osproc.Identify(worker)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !(h.ready && h.hello.Caps.Assistant && h.pid == pid) {
		return false
	}
	// Protect synchronously attested workers against racing runtime.assistant_pids snapshots and never let a
	// later snapshot reassign an attested worker PID to another session. Drop an attested entry once it is
	// omitted or replaced by a different reported PID and its original OS process instance is gone/no longer a
	// descendant of this runtime (including OS PID reuse detection via osproc.ProcIdentity).
	attestedByPID := make(map[int]string, len(h.attestedPIDs))
	for id, entry := range h.attestedPIDs {
		alive := (entry.procID.Start != "" && entry.procID.StillIs(entry.pid)) ||
			(entry.procID.Start == "" && toolgate.StrictDescendant(entry.pid, pid, parentPID))
		reported, listed := reports[id]
		if (!listed || reported != entry.pid) && !alive {
			delete(h.attestedPIDs, id)
			continue
		}
		attestedByPID[entry.pid] = id
	}
	for wpid, entry := range b.closedWorkers {
		if !closedWorkerAlive(wpid, entry, parentPID) {
			delete(b.closedWorkers, wpid)
		}
	}
	for id, wpid := range h.assistantPIDs {
		if wpid <= 0 {
			continue
		}
		procID := h.assistantProcIDs[id]
		alive := (procID.Start != "" && procID.StillIs(wpid)) ||
			(procID.Start == "" && toolgate.StrictDescendant(wpid, pid, parentPID))
		if alive {
			if _, taken := attestedByPID[wpid]; !taken {
				attestedByPID[wpid] = id
			}
		}
	}
	for id, worker := range verified {
		if _, taken := otherPIDs[worker]; taken {
			delete(verified, id)
			delete(verifiedProcIDs, id)
			continue
		}
		if owner, taken := attestedByPID[worker]; taken && owner != id {
			delete(verified, id)
			delete(verifiedProcIDs, id)
			continue
		}
		if closed, wasClosed := b.closedWorkers[worker]; wasClosed {
			if cur, hasAttested := h.attestedPIDs[id]; hasAttested && cur.pid > 0 && cur.pid != worker {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			if closed.revoked || closed.session != id || !closedWorkerSameRuntime(closed, pid, h.procID) {
				delete(verified, id)
				delete(verifiedProcIDs, id)
				continue
			}
			delete(b.closedWorkers, worker)
			if closed.procID.Start != "" {
				verifiedProcIDs[id] = closed.procID
			}
			if closed.attested {
				if h.attestedPIDs == nil {
					h.attestedPIDs = map[string]attestedWorker{}
				}
				h.attestedPIDs[id] = attestedWorker{pid: worker, procID: verifiedProcIDs[id]}
			}
		}
	}
	for id, wpid := range h.assistantPIDs {
		if wpid > 0 && verified[id] != wpid {
			attested := h.attestedPIDs[id].pid == wpid
			procID := h.assistantProcIDs[id]
			if attested && h.attestedPIDs[id].procID.Start != "" {
				procID = h.attestedPIDs[id].procID
			}
			b.recordClosedWorkerLocked(pid, h.procID, id, wpid, procID, false, attested)
		}
	}
	h.assistantPIDs = verified
	h.assistantProcIDs = verifiedProcIDs
	return true
}

func (b *Directory) nowOriginLocked() time.Time { return b.Clock() }

func (b *Directory) originTTLLocked() time.Duration { return runtimereg.DefaultOriginStartTTL }

func (b *Directory) originQueueTTLLocked() time.Duration {
	return runtimereg.DefaultOriginQueuedTTL
}

func (b *Directory) pruneIdleOriginEpochsLocked() {
	if len(b.originEpoch) <= runtimereg.MaxOriginEpochs {
		return
	}
	active := make(map[string]struct{}, len(b.originStarts)+len(b.guestStarts)+len(b.owner))
	for _, rec := range b.originStarts {
		if rec != nil && rec.ExpectedSession() != "" {
			active[rec.ExpectedSession()] = struct{}{}
		}
	}
	for _, rec := range b.guestStarts {
		if rec != nil && rec.ExpectedSession() != "" {
			active[rec.ExpectedSession()] = struct{}{}
		}
	}
	for sid := range b.owner {
		active[sid] = struct{}{}
	}
	for len(b.originEpoch) > runtimereg.MaxOriginEpochs {
		var oldestID string
		var oldestEpoch uint64
		for sid, ep := range b.originEpoch {
			if _, keep := active[sid]; keep {
				continue
			}
			if oldestID == "" || ep < oldestEpoch {
				oldestID, oldestEpoch = sid, ep
			}
		}
		if oldestID == "" {
			break
		}
		delete(b.originEpoch, oldestID)
	}
}

func (h *Conn) Identity() (rtID string, pid int, procID osproc.ProcIdentity) {
	if h == nil {
		return "", 0, osproc.ProcIdentity{}
	}
	h.mu.Lock()
	rtID, pid, procID = h.hello.Runtime, h.pid, h.procID
	h.mu.Unlock()
	return rtID, pid, procID
}

func (c *Conn) matchesIdentity(target *Conn, rtID string, pid int, procID osproc.ProcIdentity) bool {
	if target == nil || c == target {
		return true
	}
	if c == nil {
		return false
	}
	c.mu.Lock()
	cID, cPID, cProcID := c.hello.Runtime, c.pid, c.procID
	c.mu.Unlock()
	if rtID != "" && cID == rtID {
		return true
	}
	return pid > 0 && closedWorkerSameRuntime(closedAssistantWorker{runtimePID: pid, runtimeProcID: procID}, cPID, cProcID)
}

// tokenHostMatch reports whether a revoked token's connection is h (or the
// same runtime identity when h is nil).
func tokenHostMatch(rec *runtimereg.PendingToken[*Conn], h *Conn, hID string, hPID int, hProcID osproc.ProcIdentity) bool {
	return h == nil || rec.Host().matchesIdentity(h, hID, hPID, hProcID)
}

func (b *Directory) revokeOriginStartsForSessionLocked(h *Conn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := h.Identity()
	runtimereg.RevokeForSession(b.originStarts, sessionID, func(rec *runtimereg.PendingToken[*Conn]) bool {
		return tokenHostMatch(rec, h, hID, hPID, hProcID)
	})
	b.originEpoch, b.originRevokeSeq = runtimereg.BumpEpoch(b.originEpoch, b.originRevokeSeq, sessionID)
	b.pruneIdleOriginEpochsLocked()
}

func (b *Directory) RevokeOriginStartsForSession(h *Conn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
}

func (b *Directory) OriginEpochMatches(sessionID string, epoch uint64) bool {
	if b == nil || sessionID == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.EpochMatches(b.originEpoch, sessionID, epoch)
}

func (b *Directory) BeginOriginStart(h *Conn, token, origin, launcher, cwd, expectedSessionID string) *runtimereg.PendingToken[*Conn] {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, false)
}

func (b *Directory) BeginOriginStartTransition(h *Conn, token, origin, launcher, cwd, expectedSessionID string) *runtimereg.PendingToken[*Conn] {
	return b.beginOriginStartWithOptions(h, token, origin, launcher, cwd, expectedSessionID, true)
}

func (b *Directory) beginOriginStartWithOptions(h *Conn, token, origin, launcher, cwd, expectedSessionID string, allowTransition bool) *runtimereg.PendingToken[*Conn] {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return nil
	}
	now := b.nowOriginLocked()
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := runtimereg.NewToken(h, token, origin, launcher, cwd, "", nil, "", expectedSessionID, allowTransition, epoch, now, b.originTTLLocked())
	if b.originStarts == nil {
		b.originStarts = map[string]*runtimereg.PendingToken[*Conn]{}
	}
	runtimereg.Begin(b.originStarts, rec, now)
	return rec
}

func (b *Directory) EndOriginStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.End(b.originStarts, token)
}

func (b *Directory) AbortOriginStart(rec *runtimereg.PendingToken[*Conn]) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.Abort(b.originStarts, rec)
}

func (b *Directory) AbortOriginStartIfUnattested(rec *runtimereg.PendingToken[*Conn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AbortIfUnattested(b.originStarts, rec)
}

func (b *Directory) ReleaseOriginStartRecForCall(rec *runtimereg.PendingToken[*Conn], queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.ReleaseForCall(b.originStarts, rec, queued, err, b.nowOriginLocked(), b.originQueueTTLLocked(), b.originTTLLocked())
}

func (b *Directory) ConsumeOriginStart(h *Conn, token, origin, sessionID string) (*runtimereg.PendingToken[*Conn], error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid origin_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return nil, fmt.Errorf("invalid origin_token")
	}
	return runtimereg.ConsumeOrigin(b.originStarts, h, token, origin, sessionID, b.nowOriginLocked())
}

func (b *Directory) RecordOriginAttested(rec *runtimereg.PendingToken[*Conn], sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyMemberLocked(rec.Host()) && runtimereg.RecordAttested(rec, sessionID)
}

func (b *Directory) AttestedSessionOf(rec *runtimereg.PendingToken[*Conn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AttestedSession(rec)
}

func (b *Directory) revokeGuestStartsForSessionLocked(h *Conn, sessionID string) {
	if sessionID == "" {
		return
	}
	hID, hPID, hProcID := h.Identity()
	runtimereg.RevokeForSession(b.guestStarts, sessionID, func(rec *runtimereg.PendingToken[*Conn]) bool {
		return tokenHostMatch(rec, h, hID, hPID, hProcID)
	})
	b.originEpoch, b.originRevokeSeq = runtimereg.BumpEpoch(b.originEpoch, b.originRevokeSeq, sessionID)
	b.pruneIdleOriginEpochsLocked()
}

func (b *Directory) RevokeGuestStartsForSession(h *Conn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeGuestStartsForSessionLocked(h, sessionID)
}

func (b *Directory) BeginGuestStart(h *Conn, token, kind string, tools []string, launcher, cwd, roomSessionID, expectedSessionID string) *runtimereg.PendingToken[*Conn] {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return nil
	}
	now := b.nowOriginLocked()
	if b.guestStarts == nil {
		b.guestStarts = map[string]*runtimereg.PendingToken[*Conn]{}
	}
	var epoch uint64
	if expectedSessionID != "" {
		epoch = b.originEpoch[expectedSessionID]
	}
	rec := runtimereg.NewToken(h, token, "", launcher, cwd, strings.TrimSpace(kind), runtimereg.CanonicalTools(tools), roomSessionID, expectedSessionID, false, epoch, now, b.originTTLLocked())
	runtimereg.Begin(b.guestStarts, rec, now)
	return rec
}

func (b *Directory) EndGuestStart(token string) {
	if b == nil || token == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.End(b.guestStarts, token)
}

func (b *Directory) AbortGuestStart(rec *runtimereg.PendingToken[*Conn]) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.Abort(b.guestStarts, rec)
}

func (b *Directory) AbortGuestStartIfUnattested(rec *runtimereg.PendingToken[*Conn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AbortIfUnattested(b.guestStarts, rec)
}

func (b *Directory) ReleaseGuestStartRecForCall(rec *runtimereg.PendingToken[*Conn], queued bool, err error) {
	if b == nil || rec == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	runtimereg.ReleaseForCall(b.guestStarts, rec, queued, err, b.nowOriginLocked(), b.originQueueTTLLocked(), b.originTTLLocked())
}

func (b *Directory) ConsumeGuestStart(h *Conn, token, kind string, tools []string, sessionID string) (*runtimereg.PendingToken[*Conn], error) {
	if b == nil || h == nil || token == "" {
		return nil, fmt.Errorf("invalid guest_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return nil, fmt.Errorf("invalid guest_token")
	}
	return runtimereg.ConsumeGuest(b.guestStarts, h, token, kind, tools, sessionID, b.nowOriginLocked())
}

func (b *Directory) RecordGuestAttested(rec *runtimereg.PendingToken[*Conn], sessionID string) bool {
	if b == nil || rec == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readyMemberLocked(rec.Host()) && runtimereg.RecordAttested(rec, sessionID)
}

func (b *Directory) AttestedGuestSessionOf(rec *runtimereg.PendingToken[*Conn]) (string, bool) {
	if b == nil || rec == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtimereg.AttestedSession(rec)
}

// bindAttestedAssistantWorker synchronously binds a session's verified worker PID (with OS process identity to
// defeat PID reuse) on h and claims ownership of sessionID before the companion loads MCP servers, closing the
// pre-tool startup window. When requireFresh is true, ownership/known-session conflicts are rejected atomically under b.mu.
func (b *Directory) BindAttestedAssistantWorker(h *Conn, sessionID string, workerPID int, requireFresh bool) error {
	return b.BindAttestedAssistantWorkerWithEpoch(h, sessionID, workerPID, requireFresh, false, 0)
}

func (b *Directory) BindAttestedAssistantWorkerWithEpoch(h *Conn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64) error {
	return b.BindAttestedAssistantWorkerChecked(h, sessionID, workerPID, requireFresh, checkEpoch, expectedEpoch, nil)
}

func (b *Directory) BindAttestedAssistantWorkerChecked(h *Conn, sessionID string, workerPID int, requireFresh, checkEpoch bool, expectedEpoch uint64, aborted *bool) error {
	if b == nil || h == nil || !SessionID(sessionID) || workerPID <= 0 {
		return fmt.Errorf("invalid worker binding")
	}
	procID := osproc.Identify(workerPID)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return fmt.Errorf("runtime connection closed")
	}
	if aborted != nil && *aborted {
		return ErrOriginTokenRevoked
	}
	if checkEpoch && b.originEpoch[sessionID] != expectedEpoch {
		return ErrOriginTokenRevoked
	}
	if requireFresh {
		if _, owned := b.owner[sessionID]; owned {
			return ErrAttestedSessionConflict
		}
		if _, known := b.known[sessionID]; known {
			return ErrAttestedSessionConflict
		}
	}
	otherPIDs := b.otherConnWorkerPIDsLocked(h)
	if owner, taken := otherPIDs[workerPID]; taken {
		return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, owner)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ready || !h.hello.Caps.Assistant {
		return fmt.Errorf("runtime is not an assistant host")
	}
	for other, entry := range h.attestedPIDs {
		if other != sessionID && entry.pid == workerPID {
			if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
				delete(h.attestedPIDs, other)
				if h.assistantPIDs[other] == entry.pid {
					delete(h.assistantPIDs, other)
					delete(h.assistantProcIDs, other)
				}
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	for other, pid := range h.assistantPIDs {
		if other != sessionID && pid == workerPID {
			if procID := h.assistantProcIDs[other]; procID.Start != "" && !procID.StillIs(pid) {
				delete(h.assistantPIDs, other)
				delete(h.assistantProcIDs, other)
				continue
			}
			return fmt.Errorf("worker_pid %d is already bound to session %s", workerPID, other)
		}
	}
	if closed, ok := b.closedWorkers[workerPID]; ok {
		if !closedWorkerAlive(workerPID, closed, parentPID) {
			delete(b.closedWorkers, workerPID)
		} else if closed.revoked || closed.session != sessionID || !closedWorkerSameRuntime(closed, h.pid, h.procID) {
			return fmt.Errorf("worker_pid %d belongs to closed session %s", workerPID, closed.session)
		} else {
			delete(b.closedWorkers, workerPID)
		}
	}
	if prev, ok := h.attestedPIDs[sessionID]; ok && prev.pid > 0 && prev.pid != workerPID {
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prev.pid, prev.procID, true, true)
	}
	if prevPID, ok := h.assistantPIDs[sessionID]; ok && prevPID > 0 && prevPID != workerPID {
		attested := h.attestedPIDs[sessionID].pid == prevPID
		prevProcID := h.assistantProcIDs[sessionID]
		if attested && h.attestedPIDs[sessionID].procID.Start != "" {
			prevProcID = h.attestedPIDs[sessionID].procID
		}
		b.recordClosedWorkerLocked(h.pid, h.procID, sessionID, prevPID, prevProcID, true, attested)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && wpid != workerPID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
	if h.attestedPIDs == nil {
		h.attestedPIDs = map[string]attestedWorker{}
	}
	if h.assistantPIDs == nil {
		h.assistantPIDs = map[string]int{}
	}
	if h.assistantProcIDs == nil {
		h.assistantProcIDs = map[string]osproc.ProcIdentity{}
	}
	h.attestedPIDs[sessionID] = attestedWorker{pid: workerPID, procID: procID}
	h.assistantPIDs[sessionID] = workerPID
	h.assistantProcIDs[sessionID] = procID
	b.remember(h, sessionID, b.Clock())
	return nil
}

// otherConnWorkerPIDsLocked returns worker PIDs currently owned by any connection other than exclude.
// Callers must hold b.mu and must not hold any runtimeConn.mu.
func (b *Directory) otherConnWorkerPIDsLocked(exclude *Conn) map[int]string {
	out := make(map[int]string)
	for _, o := range b.conns {
		if o == exclude {
			continue
		}
		o.mu.Lock()
		for id, entry := range o.attestedPIDs {
			if entry.pid > 0 && (entry.procID.Start == "" || entry.procID.StillIs(entry.pid)) {
				out[entry.pid] = id
			}
		}
		for id, wpid := range o.assistantPIDs {
			if wpid <= 0 {
				continue
			}
			if procID := o.assistantProcIDs[id]; procID.Start != "" && !procID.StillIs(wpid) {
				continue
			}
			if _, exists := out[wpid]; !exists {
				out[wpid] = id
			}
		}
		o.mu.Unlock()
	}
	return out
}

// drainConnWorkersLocked moves all attested and reported assistant worker PIDs on c into b.closedWorkers and clears
// c's active worker maps. Callers must hold b.mu and must not hold c.mu.
func (b *Directory) drainConnWorkersLocked(c *Conn) {
	if b == nil || c == nil {
		return
	}
	c.mu.Lock()
	for id, entry := range c.attestedPIDs {
		b.recordClosedWorkerLocked(c.pid, c.procID, id, entry.pid, entry.procID, false, true)
	}
	for id, wpid := range c.assistantPIDs {
		attested := c.attestedPIDs[id].pid == wpid
		procID := c.assistantProcIDs[id]
		if attested && c.attestedPIDs[id].procID.Start != "" {
			procID = c.attestedPIDs[id].procID
		}
		b.recordClosedWorkerLocked(c.pid, c.procID, id, wpid, procID, false, attested)
	}
	c.assistantPIDs = nil
	c.assistantProcIDs = nil
	c.attestedPIDs = nil
	c.mu.Unlock()
}

func (b *Directory) DrainWorkersToClosed(c *Conn) {
	if b == nil || c == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.drainConnWorkersLocked(c)
}

// demoteAttestedWorker clears the attested inbox-worker binding after a session leaves origin:inbox, while preserving
// any newer ordinary worker PID already reported in h.assistantPIDs.
func (b *Directory) DemoteAttestedWorker(h *Conn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	demoteOne := func(c *Conn) {
		c.mu.Lock()
		if prev, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, prev.pid, prev.procID, true, true)
			delete(c.attestedPIDs, sessionID)
			if prev.pid > 0 && c.assistantPIDs[sessionID] == prev.pid {
				delete(c.assistantPIDs, sessionID)
				delete(c.assistantProcIDs, sessionID)
			}
		}
		c.mu.Unlock()
	}
	hID, hPID, hProcID := h.Identity()
	demotedH := false
	for _, c := range b.conns {
		if c.matchesIdentity(h, hID, hPID, hProcID) {
			if c == h {
				demotedH = true
			}
			demoteOne(c)
		}
	}
	if h != nil && !demotedH {
		demoteOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

func closedWorkerAlive(wpid int, entry closedAssistantWorker, parent func(int) (int, error)) bool {
	return runtimereg.WorkerAlive(wpid, entry.runtimePID, entry.procID, entry.runtimeProcID, parent, toolgate.StrictDescendant)
}

func closedWorkerSameRuntime(entry closedAssistantWorker, runtimePID int, runtimeProcID osproc.ProcIdentity) bool {
	return runtimereg.SameRuntime(runtimePID, runtimeProcID, entry.runtimePID, entry.runtimeProcID)
}

// recordClosedWorkerLocked records a still-alive worker PID in b.closedWorkers. Callers must hold b.mu.
// Existing live entries are never overwritten with a different session and revoked=true/attested=true are never downgraded.
func (b *Directory) recordClosedWorkerLocked(runtimePID int, runtimeProcID osproc.ProcIdentity, sessionID string, wpid int, procID osproc.ProcIdentity, revoked, attested bool) {
	if b == nil || sessionID == "" || wpid <= 0 || runtimePID <= 0 {
		return
	}
	verifiedByProcID := procID.Start != "" && procID.StillIs(wpid)
	if !verifiedByProcID {
		if procID.Start != "" {
			return
		}
		if !toolgate.StrictDescendant(wpid, runtimePID, parentPID) {
			return
		}
		if runtimeProcID.Start != "" && !runtimeProcID.StillIs(runtimePID) {
			return
		}
		procID = osproc.Identify(wpid)
	}
	if prev, saved := b.closedWorkers[wpid]; saved && closedWorkerAlive(wpid, prev, parentPID) {
		changed := false
		if revoked && !prev.revoked {
			prev.revoked = true
			changed = true
		}
		if attested && !prev.attested {
			prev.attested = true
			changed = true
		}
		if procID.Start != "" && prev.procID.Start == "" {
			prev.procID = procID
			changed = true
		}
		if changed {
			b.closedWorkers[wpid] = prev
		}
		return
	}
	if runtimeProcID.Start == "" {
		runtimeProcID = osproc.Identify(runtimePID)
	}
	if b.closedWorkers == nil {
		b.closedWorkers = map[int]closedAssistantWorker{}
	}
	b.closedWorkers[wpid] = closedAssistantWorker{
		runtimePID:    runtimePID,
		runtimeProcID: runtimeProcID,
		session:       sessionID,
		procID:        procID,
		revoked:       revoked,
		attested:      attested,
	}
}

func (b *Directory) ClearAttestedWorker(h *Conn, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revokeOriginStartsForSessionLocked(h, sessionID)
	b.revokeGuestStartsForSessionLocked(h, sessionID)
	clearOne := func(c *Conn) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if entry, ok := c.attestedPIDs[sessionID]; ok {
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, entry.pid, entry.procID, true, true)
		}
		if wpid, ok := c.assistantPIDs[sessionID]; ok {
			attested := c.attestedPIDs[sessionID].pid == wpid
			procID := c.assistantProcIDs[sessionID]
			if attested && c.attestedPIDs[sessionID].procID.Start != "" {
				procID = c.attestedPIDs[sessionID].procID
			}
			b.recordClosedWorkerLocked(c.pid, c.procID, sessionID, wpid, procID, true, attested)
		}
		delete(c.attestedPIDs, sessionID)
		delete(c.assistantPIDs, sessionID)
		delete(c.assistantProcIDs, sessionID)
	}
	hID, hPID, hProcID := h.Identity()
	clearedH := false
	for _, c := range b.conns {
		if c.matchesIdentity(h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearOne(c)
		}
	}
	if h != nil && !clearedH {
		clearOne(h)
	}
	for wpid, entry := range b.closedWorkers {
		if entry.session == sessionID && !entry.revoked {
			entry.revoked = true
			b.closedWorkers[wpid] = entry
		}
	}
}

// clearAttestedWorkerPID removes a specific workerPID binding rolled back after a late TOCTOU rejection without
// disturbing a newer ordinary worker PID already reported for sessionID.
func (b *Directory) ClearAttestedWorkerPID(h *Conn, sessionID string, workerPID int) {
	if b == nil || h == nil || sessionID == "" || workerPID <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hID, hPID, hProcID := h.Identity()
	var procID osproc.ProcIdentity
	clearConnPID := func(c *Conn) {
		c.mu.Lock()
		if entry, ok := c.attestedPIDs[sessionID]; ok && entry.pid == workerPID {
			if procID.Start == "" {
				procID = entry.procID
			}
			delete(c.attestedPIDs, sessionID)
		}
		if c.assistantPIDs[sessionID] == workerPID {
			if procID.Start == "" {
				procID = c.assistantProcIDs[sessionID]
			}
			delete(c.assistantPIDs, sessionID)
			delete(c.assistantProcIDs, sessionID)
		}
		c.mu.Unlock()
	}
	clearedH := false
	for _, c := range b.conns {
		if c.matchesIdentity(h, hID, hPID, hProcID) {
			if c == h {
				clearedH = true
			}
			clearConnPID(c)
		}
	}
	if !clearedH {
		clearConnPID(h)
	}
	if entry, ok := b.closedWorkers[workerPID]; ok && entry.session == sessionID {
		if procID.Start == "" {
			procID = entry.procID
		}
		if !entry.revoked || !entry.attested {
			entry.revoked = true
			entry.attested = true
			b.closedWorkers[workerPID] = entry
		}
	}
	b.recordClosedWorkerLocked(hPID, hProcID, sessionID, workerPID, procID, true, true)
}

type closedAssistantWorker struct {
	runtimePID    int
	runtimeProcID osproc.ProcIdentity
	session       string
	procID        osproc.ProcIdentity
	revoked       bool
	attested      bool
}

func (b *Directory) AssistantWorkers() []AssistantWorker {
	return b.assistantWorkersFiltered(false, true, parentPID)
}

// ClosedAssistantWorkers returns only still-alive workers recorded in b.closedWorkers that are not currently active.
func (b *Directory) ClosedAssistantWorkers() []AssistantWorker {
	return b.assistantWorkersFiltered(true, false, parentPID)
}

// AllAssistantWorkers returns active assistant/guest workers plus any recently cleared worker whose OS process is
// still alive under the runtime.
func (b *Directory) AllAssistantWorkers() []AssistantWorker {
	return b.assistantWorkersFiltered(true, true, parentPID)
}

func (b *Directory) AllAssistantWorkersWithParent(parent func(int) (int, error)) []AssistantWorker {
	if parent == nil {
		parent = parentPID
	}
	return b.assistantWorkersFiltered(true, true, parent)
}

func (b *Directory) assistantWorkersFiltered(includeClosed, includeActive bool, parent func(int) (int, error)) []AssistantWorker {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var workers []AssistantWorker
	activePIDs := make(map[int]struct{})
	var deadConnClosed []AssistantWorker
	type connInfo struct {
		h      *Conn
		pid    int
		procID osproc.ProcIdentity
	}
	var readyConns []connInfo
	for _, h := range b.conns {
		isClosedConn := h.superseded
		if !isClosedConn && h.peer != nil {
			select {
			case <-h.peer.Done():
				isClosedConn = true
			default:
			}
		}
		h.mu.Lock()
		if h.ready && h.hello.Caps.Assistant && h.pid > 0 {
			if !isClosedConn {
				readyConns = append(readyConns, connInfo{h: h, pid: h.pid, procID: h.procID})
			}
			attestedPIDs := make(map[int]struct{}, len(h.attestedPIDs)+len(h.assistantPIDs))
			for id, entry := range h.attestedPIDs {
				if entry.pid <= 0 {
					continue
				}
				if entry.procID.Start != "" && !entry.procID.StillIs(entry.pid) {
					continue
				}
				attestedPIDs[entry.pid] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, AssistantWorker{
							runtimePID: h.pid,
							pid:        entry.pid,
							procID:     entry.procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[entry.pid] = struct{}{}
				if includeActive {
					workers = append(workers, AssistantWorker{host: h, runtimePID: h.pid, pid: entry.pid, procID: entry.procID, session: id})
				}
			}
			for id, worker := range h.assistantPIDs {
				if worker <= 0 {
					continue
				}
				if _, taken := attestedPIDs[worker]; taken {
					continue
				}
				procID := h.assistantProcIDs[id]
				if procID.Start != "" && !procID.StillIs(worker) {
					continue
				}
				attestedPIDs[worker] = struct{}{}
				if isClosedConn {
					if includeClosed {
						deadConnClosed = append(deadConnClosed, AssistantWorker{
							runtimePID: h.pid,
							pid:        worker,
							procID:     procID,
							session:    id,
							closed:     true,
						})
					}
					continue
				}
				activePIDs[worker] = struct{}{}
				if includeActive {
					workers = append(workers, AssistantWorker{host: h, runtimePID: h.pid, pid: worker, procID: procID, session: id})
				}
			}
		}
		h.mu.Unlock()
	}
	if includeClosed {
		emittedClosed := make(map[int]struct{}, len(b.closedWorkers))
		for wpid, entry := range b.closedWorkers {
			if !closedWorkerAlive(wpid, entry, parent) {
				delete(b.closedWorkers, wpid)
				continue
			}
			if _, active := activePIDs[wpid]; active {
				continue
			}
			var host *Conn
			for _, ci := range readyConns {
				if closedWorkerSameRuntime(entry, ci.pid, ci.procID) && (host == nil || ci.h.serial > host.serial) {
					host = ci.h
				}
			}
			emittedClosed[wpid] = struct{}{}
			workers = append(workers, AssistantWorker{
				host:       host,
				runtimePID: entry.runtimePID,
				pid:        wpid,
				procID:     entry.procID,
				session:    entry.session,
				closed:     true,
				revoked:    entry.revoked,
			})
		}
		for _, w := range deadConnClosed {
			if _, active := activePIDs[w.pid]; active {
				continue
			}
			if _, emitted := emittedClosed[w.pid]; emitted {
				continue
			}
			emittedClosed[w.pid] = struct{}{}
			workers = append(workers, w)
		}
	}
	return workers
}

func (b *Directory) Add(peer *rpc.Peer) *Conn { return b.Open(NewOpenConn(peer)) }

// Open takes in a connection that has said nothing yet: spec is what is known of its other end.
func (b *Directory) Open(spec OpenConn) *Conn {
	h := &Conn{
		peer:     spec.peer,
		drop:     spec.drop,
		daemon:   spec.daemon,
		pid:      spec.pid,
		procID:   spec.procID,
		proc:     spec.proc,
		sameUser: spec.sameUser,
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serial++
	h.serial, h.acceptedAt = b.serial, b.Clock()
	b.conns[h.serial] = h
	b.desktopMembershipRev++
	return h
}

// connCount reports the number of open connections in the registry.
func (b *Directory) ConnCount() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.conns)
}

// hostExcluded reports whether the serving node disables engine runtime id.
func (b *Directory) HostExcluded(runtime string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	off := b.hostOff
	b.mu.Unlock()
	return off != nil && off(runtime)
}

func (h *Conn) Facts() Facts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Facts{
		hello:      h.hello.Clone(),
		daemon:     h.daemon,
		pid:        h.pid,
		procID:     h.procID,
		ready:      h.ready,
		updateOnly: h.updateOnly,
		sameUser:   h.sameUser,
		builtinAgy: h.builtinAgy,
		localAgy:   h.localAgy,
		profileGen: h.profileGen,
		capGen:     h.capGen,
	}
}

// All returns the connections, also those that said nothing yet or were replaced.
func (b *Directory) All() []*Conn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Collect(maps.Values(b.conns))
}

// SessionIDs atomically collects the session IDs across every connection under one directory lock hold.
func (b *Directory) SessionIDs() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	for _, h := range b.conns {
		h.mu.Lock()
		for i := range h.sessions {
			ids = append(ids, h.sessions[i].SessionID)
		}
		h.mu.Unlock()
	}
	return ids
}

// ReachedSnapshot collects candidates for sessions with more than one route.
// Without another runtime, terminal, app server or shared thread, the index
// would discard every row. Avoid building that snapshot on every list.
func (b *Directory) ReachedSnapshot(otherRoutes bool) (connCount int, rows []ReachedRow) {
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		connCount++
		h.mu.Lock()
		rtID := h.hello.Runtime
		hasThreads := len(h.codexThreads) > 0
		if len(b.conns) == 1 && !otherRoutes && !hasThreads {
			h.mu.Unlock()
			continue
		}
		for i := range h.sessions {
			s := &h.sessions[i]
			if s.SessionID == "" {
				continue
			}
			rows = append(rows, ReachedRow{
				runtime:    rtID,
				sessionID:  s.SessionID,
				live:       s.Status != proto.StatusOffline,
				updatedAt:  s.UpdatedAt,
				thread:     h.codexThreads[s.SessionID],
				hasThreads: hasThreads,
			})
		}
		h.mu.Unlock()
	}
	return connCount, rows
}

// LocalAgyPrefixes atomically snapshots runtime id, data dir, and first session id for every active local Antigravity runtime.
func (b *Directory) LocalAgyPrefixes() []AgyPrefixInfo {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []AgyPrefixInfo
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.ready && agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) {
			firstSID := ""
			if len(h.sessions) > 0 {
				firstSID = h.sessions[0].SessionID
			}
			out = append(out, AgyPrefixInfo{
				runtime:        h.hello.Runtime,
				dataDir:        h.hello.DataDir,
				firstSessionID: firstSID,
			})
		}
		h.mu.Unlock()
	}
	return out
}

// Holders returns every connection's facts and the runtime of each known session.
func (b *Directory) Holders() (conns []Facts, known []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		conns = append(conns, h.Facts())
	}
	for _, k := range b.known {
		known = append(known, k.Runtime)
	}
	return conns, known
}

// codexThreadOf is the Codex thread that a connected runtime names for session id, "" when none does.
func (b *Directory) CodexThreadOf(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		thread := h.codexThreads[id]
		h.mu.Unlock()
		if thread != "" {
			return thread
		}
	}
	return ""
}

// routed is the newest connection that lists a session whose route is routeID, and that session, not offline; gen is
// the connection's profile generation.
func (b *Directory) Routed(routeID proto.SessionRouteID) (best *Conn, session string, gen uint64, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded || best != nil && h.serial < best.serial {
			continue
		}
		h.mu.Lock()
		if h.ready {
			for i := range h.sessions {
				s := &h.sessions[i]
				if s.SessionID != "" && s.Status != proto.StatusOffline && RouteID(h.hello.Runtime, s.SessionID) == routeID {
					best, session, gen = h, s.SessionID, h.profileGen
					break
				}
			}
		}
		h.mu.Unlock()
	}
	return best, session, gen, best != nil
}

// t3codeRowOf is the one row of the node's T3 Code bridge whose conversation is a Claude transcript or a Codex thread
// (the other is ""). claimed without a row: several name it.
func (b *Directory) T3CodeRowOf(transcript, thread string) (row string, claimed bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	count := 0
	for id, h := range b.owner {
		if h == nil || h.superseded {
			continue
		}
		h.mu.Lock()
		if h.pid == 0 && h.daemon == "" && h.hello.Runtime == t3code.RuntimeID &&
			(transcript != "" && h.transcripts[id] == transcript || thread != "" && h.codexThreads[id] == thread) {
			row, count = id, count+1
		}
		h.mu.Unlock()
	}
	if count == 1 {
		return row, true
	}
	return "", count > 1
}

// Rows returns an isolated copy of h's last session list.
func (h *Conn) Rows() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneSessions(h.sessions)
}

// Reached returns an isolated copy of h's runtime id, session rows, and Codex thread map from one lock hold.
func (h *Conn) Reached() (runtime string, rows []proto.Session, threads map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Runtime, cloneSessions(h.sessions), maps.Clone(h.codexThreads)
}

// works: h lists session id at work or waiting on the user.
func (h *Conn) works(id string) bool {
	row, _ := h.Row(id)
	return row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked
}

// sentTo marks session id at work once a message went to it, until h's next list says so itself. A row that changed
// since before, or that waits on the user, stays as it is.
func (h *Conn) SentTo(id string, before *proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for index := range h.sessions {
		row := &h.sessions[index]
		if row.SessionID != id || row.Status == proto.StatusBlocked {
			continue
		}
		if before != nil && (row.Status != before.Status || row.Rev != before.Rev || row.TurnError != before.TurnError || !row.UpdatedAt.Equal(before.UpdatedAt)) {
			return
		}
		next := slices.Clone(h.sessions)
		next[index].Status, next[index].UpdatedAt = proto.StatusWorking, time.Now().UTC()
		h.sessions = next
		return
	}
}

// takeBackStopCause gives session id the cause it had (none when had is false), unless something newer than the write
// of cause at closeGen, such as another close that went through, replaced it.
func (h *Conn) TakeBackStopCause(id string, cause proto.StopCause, closeGen uint64, was proto.StopCause, had bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.stopCauses[id] != cause || h.closeGen[id] != closeGen:
	case had:
		h.stopCauses[id] = was
	default:
		delete(h.stopCauses, id)
	}
}

// paneOf is the terminal pane h names for session id, "" for none.
func (h *Conn) PaneOf(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.panes[id]
}

func (h *Conn) TranscriptNamed(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.transcripts[id]
}

func (h *Conn) AgyConversation(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agyConversations[id]
}

// acpActive: the Antigravity companion has session id loaded; known is false when it said nothing of it.
func (h *Conn) ACPActive(id string) (active, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	active, known = h.agyACPActive[id]
	return active, known
}

// acpWorker is the companion's process and the one that runs session id, 0 when it named none.
func (h *Conn) ACPWorker(id string) (companion, worker int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pid, h.agyACPPIDs[id]
}

func (h *Conn) ACPWorkers() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.agyACPPIDs)
}

func (h *Conn) Driver() *remotedriver.Driver {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello.Driver()
}

func (h *Conn) SupportsEnforcedReadonlyForLauncher(launcher string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.supportsEnforcedReadonlyLockedForLauncher(launcher)
}

func (h *Conn) FormLauncher(l runtimewire.Launcher) proto.Launcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.formLauncherLocked(l)
}

// Runtime is the newest active connection of the runtime with this id, nil when it is not connected.
func (b *Directory) Runtime(id string) *Conn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byRuntime(id)
}

// ResumeOn is who owns session id now, and the connection a resume goes to: the owner, else runtime rt's.
func (b *Directory) ResumeOn(id, rt string) (owner, target *Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if owner = b.owner[id]; owner != nil {
		return owner, owner
	}
	return nil, b.byRuntime(rt)
}

// startUnderWay notes that h was asked to start session id, until the returned function is called.
func (b *Directory) StartUnderWay(h *Conn, id string) (done func()) {
	return b.underWay.Begin(h.ID(), id)
}

func (b *Directory) MayBeStarting(h *Conn, id string) bool {
	return b.underWay.MayBe(h.ID(), id)
}

// book is the watched sessions of the hub connection served now.
func (b *Directory) Book() *runtimereg.Watches { return b.watches.Load() }

// serveCards sends the times of cards to the hub at peer from now on, nil for none.
func (b *Directory) ServeCards(peer *rpc.Peer) { b.cards.SetPeer(peer) }

func (b *Directory) FlushCards(peer *rpc.Peer) { b.cards.Flush(peer) }

// askCard notes when h first asked card ix, until the returned function is called or h leaves.
func (b *Directory) AskCard(ctx context.Context, hub *rpc.Peer, runtime string, ix *proto.Interaction, h *Conn) (context.Context, func()) {
	return b.cards.Ask(ctx, hub, runtime, ix, b.Clock().UTC(), h.peer.Done())
}

// comesBack notes that runtime id, called label, left and is started again; isComingBack says so for a while.
func (b *Directory) ComesBack(id, label string) { b.rejoins.Left(b.Clock(), id, label) }

func (b *Directory) IsComingBack(label string) bool {
	return b != nil && b.rejoins.Coming(label, b.Clock())
}

func (b *Directory) HandoverPatience() time.Duration {
	return cmp.Or(b.timing.handoverWait, HandoverWait)
}

func (b *Directory) RemovePatience() time.Duration {
	return cmp.Or(b.timing.removeWait, RemoveDeadline)
}

// CommitMode runs commit, unless blocked says that the session is held read-only by now: then refuse runs.
func (b *Directory) CommitMode(blocked func() bool, refuse, commit func()) bool {
	return runtimeextras.CommitGuardedMode(&b.roModeMu, blocked, refuse, commit)
}

// ConfirmInput notes that the start which offered input was accepted for its session.
func (b *Directory) ConfirmInput(input *InputBinding) {
	b.mu.Lock()
	input.confirmed = true
	b.mu.Unlock()
}

// SettleInput ends the claim on a command's prompt. An unknown delivery, also an earlier one (retryOn), keeps it.
func (b *Directory) SettleInput(w *InputWait, ended bool, retryOn int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !ended && retryOn == 0 { // a refusal before writing cannot settle an earlier unknown delivery
		retryOn = w.source.claims[w.occurrence].retryOn
	}
	if ended || retryOn != 0 {
		w.source.claims[w.occurrence] = inputClaim{retryOn: retryOn}
		return
	}
	delete(w.source.claims, w.occurrence)
}

// listGen counts the lists h pushed.
func (h *Conn) ListGen() uint64 { return h.sessionsGen.Load() }

// observeMode tells whether the mode h reports for session id is to be told on. Only h's event loop calls it.
func (h *Conn) ObserveMode(id, requested, observed string, degraded bool) (from string, report bool) {
	return h.observedModes.Observe(id, requested, observed, degraded)
}

// The tool lists that h's conversations advertise (nodeassistant.ListedTools).
func (h *Conn) ToolsOf(id string) string { return h.toolLists.List(id) }

func (h *Conn) DropTools(id string) (restore func()) { return h.toolLists.Drop(id) }

func (h *Conn) OfferTools(id string, stored, starting *record.OpeningRecord, awaiting bool, offered string) (list string, pinned bool) {
	return h.toolLists.Offer(id, stored, starting, awaiting, offered)
}

// enterForeground and acquireBackfill give reads the user waits for the way over bulk ones.
func (h *Conn) EnterForeground() (leave func()) { return h.readSched.EnterForeground() }

func (h *Conn) AcquireBackfill(ctx context.Context, node *runtimereg.ReadGate) (release func(), err error) {
	return runtimereg.AcquireBackfillPaired(ctx, &h.readSched, runtimereg.RuntimeBackfillLimit, node, runtimereg.NodeBackfillLimit)
}

// Peers are the active connections that said hello and have not ended.
func (b *Directory) Peers() []Peer {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Peer, 0, len(b.conns))
	for _, h := range b.conns {
		if !b.readyMemberLocked(h) {
			continue
		}
		h.mu.Lock()
		out = append(out, Peer{conn: h, hello: h.hello.Clone(), daemon: h.daemon != ""})
		h.mu.Unlock()
	}
	return out
}

// Retire immediately revokes p's authority and ownership under b.mu if it is still the active connection that said p's hello.
// The connection stays in b.conns until Remove runs on disconnect so per-connection cleanup still executes.
func (b *Directory) Retire(p Peer) bool {
	if b == nil || p.conn == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(p.conn) {
		return false
	}
	p.conn.mu.Lock()
	if !p.conn.ready || p.conn.hello.Instance != p.hello.Instance || p.conn.hello.CompanionHash != p.hello.CompanionHash {
		p.conn.mu.Unlock()
		return false
	}
	rtID := p.conn.hello.Runtime
	isDesktop := IsAgyDesktopRuntimeHello(p.conn.hello)
	// Revocation removes the live owner now. Only disconnect releases its
	// leases, after checking whether someone took them over in between.
	p.conn.retiredLeases = b.ownedLocked(p.conn)
	p.conn.ready = false
	p.conn.superseded = true
	p.conn.mu.Unlock()
	b.drainConnWorkersLocked(p.conn)
	b.leftUnlisted(rtID)
	b.leftCodexClaims(rtID)
	if isDesktop {
		b.desktopMembershipRev++
	}
	b.recomputeOwners()
	return true
}

const (
	UnrelatedPeer int = iota
	BuiltinPeer       // the node's own companion
	ExternalPeer      // a runtime that takes its place
	OutdatedPeer      // an external one that is to go
)

// SplitPeers is the newest built-in connection among peers, whether an external one is there, and those that are to go.
func SplitPeers(peers []Peer, role func(Peer) int) (builtin *Conn, external bool, outdated []Peer) {
	for _, p := range peers {
		switch role(p) {
		case BuiltinPeer:
			if builtin == nil || p.conn.serial > builtin.serial {
				builtin = p.conn
			}
		case ExternalPeer:
			external = true
		case OutdatedPeer:
			outdated = append(outdated, p)
		}
	}
	return builtin, external, outdated
}

// ended: its socket is closed, also before the node has let go of it.
func (h *Conn) Ended() bool {
	if h.peer == nil {
		return false
	}
	select {
	case <-h.peer.Done():
		return true
	default:
		return false
	}
}

// end closes the connection for reason.
func (h *Conn) End(reason error) {
	h.mu.Lock()
	drop := h.drop
	h.mu.Unlock()
	if h.peer != nil {
		h.peer.Close(reason)
	}
	if drop != nil {
		drop()
	}
}

// driverOf is the driver h may register beside the node's own: its hello advertised one, and no later connection took
// its place (its socket closes after that, and the older driver must not replace the new one's).
func (b *Directory) DriverOf(h *Conn) (remotedriver.NodeHello, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.driverHello, !h.superseded && h.daemon == "" && !h.builtinAgy && (h.hello.Driver != nil || h.hello.Caps.DriverSPI)
}

// offered keeps what the reply to h's hello says the node can do for a read-only session.
func (h *Conn) Offered(readonly, sandbox bool) {
	h.mu.Lock()
	h.helloReplied, h.enforceReadonlySent, h.agySandboxSent = true, readonly, sandbox
	h.capGen++
	h.mu.Unlock()
}

func (h *Conn) RunsBuiltinAgy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.builtinAgy
}

// HoldNotices keeps notices back while a hello of h is answered: the reply says the same and must come first.
func (h *Conn) HoldNotices() {
	h.mu.Lock()
	h.hubHolders++
	h.mu.Unlock()
}

// ToldInReply notes that the reply to h's hello said these notices.
func (h *Conn) ToldInReply(said runtimewire.HostNotices) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hubStateInit, h.hubLastConnected, h.hubLastEpoch = true, said.Connected, said.HubEpoch
	if h.daemon == "" {
		h.keepLastSeq = said.KeepSeq
	}
	h.aimNoticesLocked(said)
}

// aimNoticesLocked makes notices the ones h is to have heard, unless later ones are. Callers hold h.mu.
func (h *Conn) aimNoticesLocked(now runtimewire.HostNotices) {
	if now.HubSeq > h.hubTargetSeq {
		h.hubTargetSeq, h.hubTargetEpoch, h.hubTargetConn = now.HubSeq, now.HubEpoch, now.Connected
	}
	if h.daemon == "" && now.KeepSeq > h.keepTargetSeq {
		h.keepTargetSeq, h.keepTarget = now.KeepSeq, slices.Clone(now.Keep)
	}
}

// ReleaseNotices ends one hold; after the last one h is told what changed meanwhile.
func (h *Conn) ReleaseNotices(now runtimewire.HostNotices) {
	h.mu.Lock()
	if h.hubHolders > 0 {
		h.hubHolders--
	}
	var startHub, startKeep bool
	if h.ready && h.hubHolders == 0 {
		h.aimNoticesLocked(now)
		startHub, startKeep = h.tryStartHubDrainLocked(), h.tryStartKeepDrainLocked()
	}
	h.mu.Unlock()
	if startHub {
		go h.drainHubNotifications()
	}
	if startKeep {
		go h.drainKeepNotifications()
	}
}

func (h *Conn) EnqueueKeep(seq uint64, list []string) {
	if h == nil || h.peer == nil {
		return
	}
	h.mu.Lock()
	if h.hubClosed || h.daemon != "" || seq <= h.keepTargetSeq {
		h.mu.Unlock()
		return
	}
	h.keepTargetSeq = seq
	h.keepTarget = slices.Clone(list)
	start := h.tryStartKeepDrainLocked()
	h.mu.Unlock()
	if start {
		go h.drainKeepNotifications()
	}
}

func (h *Conn) tryStartKeepDrainLocked() bool {
	if h.keepNotifying || !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil || h.daemon != "" {
		return false
	}
	if h.keepTargetSeq <= h.keepLastSeq {
		return false
	}
	h.keepNotifying = true
	return true
}

func (h *Conn) drainKeepNotifications() {
	done := false
	defer func() {
		if !done {
			h.mu.Lock()
			h.keepNotifying = false
			h.mu.Unlock()
		}
	}()
	for {
		h.mu.Lock()
		if !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil || h.daemon != "" || h.keepTargetSeq <= h.keepLastSeq {
			h.keepNotifying = false
			done = true
			h.mu.Unlock()
			return
		}
		seq := h.keepTargetSeq
		list := slices.Clone(h.keepTarget)
		if list == nil {
			list = []string{}
		}
		peer := h.peer
		h.mu.Unlock()

		if err := peer.Notify("runtime.keep", map[string]any{"sessions": list}); err != nil {
			h.mu.Lock()
			h.keepNotifying = false
			done = true
			h.mu.Unlock()
			return
		}

		h.mu.Lock()
		h.keepLastSeq = seq
		h.mu.Unlock()
	}
}

func (h *Conn) EnqueueHub(seq, epoch uint64, connected bool) {
	if h == nil || h.peer == nil {
		return
	}
	h.mu.Lock()
	if h.hubClosed || seq <= h.hubTargetSeq {
		h.mu.Unlock()
		return
	}
	h.hubTargetSeq = seq
	h.hubTargetEpoch = epoch
	h.hubTargetConn = connected
	start := h.tryStartHubDrainLocked()
	h.mu.Unlock()
	if start {
		go h.drainHubNotifications()
	}
}

// nextHubNotificationLocked returns the next runtime.hub boolean; a newer epoch with connected=true after an earlier true emits false first so edge-triggered SDKs see the disconnect edge. Caller holds h.mu.
func (h *Conn) nextHubNotificationLocked() (connected bool, send bool) {
	if !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil {
		return false, false
	}
	if !h.hubStateInit {
		return h.hubTargetConn, true
	}
	if h.hubLastConnected == h.hubTargetConn && (!h.hubLastConnected || h.hubLastEpoch == h.hubTargetEpoch) {
		return false, false
	}
	if h.hubLastConnected && h.hubTargetConn && h.hubLastEpoch != h.hubTargetEpoch {
		return false, true
	}
	return h.hubTargetConn, true
}

func (h *Conn) tryStartHubDrainLocked() bool {
	if h.hubNotifying || !h.ready || h.hubHolders > 0 || h.hubClosed || h.peer == nil {
		return false
	}
	if _, send := h.nextHubNotificationLocked(); !send {
		return false
	}
	h.hubNotifying = true
	return true
}

func (h *Conn) drainHubNotifications() {
	done := false
	defer func() {
		if !done {
			h.mu.Lock()
			h.hubNotifying = false
			h.mu.Unlock()
		}
	}()
	for {
		h.mu.Lock()
		connected, send := h.nextHubNotificationLocked()
		if !send {
			h.hubNotifying = false
			done = true
			h.mu.Unlock()
			return
		}
		sentEpoch := h.hubTargetEpoch
		if !connected && h.hubStateInit && h.hubLastConnected && h.hubTargetConn && h.hubLastEpoch != h.hubTargetEpoch {
			sentEpoch = h.hubLastEpoch
		}
		peer := h.peer
		h.mu.Unlock()

		if err := peer.Notify("runtime.hub", map[string]any{"connected": connected}); err != nil {
			h.mu.Lock()
			h.hubNotifying = false
			done = true
			h.mu.Unlock()
			return
		}

		h.mu.Lock()
		h.hubStateInit = true
		h.hubLastConnected = connected
		h.hubLastEpoch = sentEpoch
		h.mu.Unlock()
	}
}

// stopNotifying ends what the node sends h by itself, once h has left.
func (h *Conn) StopNotifying() {
	h.mu.Lock()
	h.hubClosed = true
	h.mu.Unlock()
	h.stopLiveness()
}

// MarkAgy keeps what the node verified of the Antigravity companion behind h until its next hello.
func (h *Conn) MarkAgy(builtin, local bool) {
	h.mu.Lock()
	h.builtinAgy, h.localAgy = builtin, local
	h.mu.Unlock()
}

func (b *Directory) ownedLocked(h *Conn) []string {
	var ids []string
	for sid, owner := range b.owner {
		if owner == h {
			ids = append(ids, sid)
		}
	}
	return ids
}

func (b *Directory) Remove(h *Conn) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h == nil || b.conns[h.serial] != h {
		return nil
	}
	h.mu.Lock()
	id := h.hello.Runtime
	bumpDesktop := !h.ready || IsAgyDesktopRuntimeHello(h.hello)
	h.mu.Unlock()
	delete(b.conns, h.serial)
	b.watches.Load().Left(h.serial)
	b.roStarts.Left(h.serial)
	if bumpDesktop {
		b.desktopMembershipRev++
	}
	for tok, rec := range b.originStarts {
		if rec.Host() == h {
			if rec.AttestedSession() == "" {
				rec.SetAborted(true)
			}
			delete(b.originStarts, tok)
		}
	}
	for tok, rec := range b.guestStarts {
		if rec.Host() == h {
			if rec.AttestedSession() == "" {
				rec.SetAborted(true)
			}
			delete(b.guestStarts, tok)
		}
	}
	b.drainConnWorkersLocked(h)
	owned := h.retiredLeases
	h.retiredLeases = nil
	if !h.superseded {
		owned = b.ownedLocked(h)
		b.leftUnlisted(id)
		b.leftRows(h, id)
		b.leftCodexClaims(id)
	}
	b.agyWorkRemoveConnLocked(h, b.presenceClock())
	b.recomputeOwners()
	if h.superseded && h.ready { // A replacement already handled this connection at hello.
		return nil
	}
	drop := map[string]struct{}{}
	for _, sid := range owned {
		if b.owner[sid] != nil {
			continue
		}
		if k, ok := b.known[sid]; ok && k.ConnSerial != h.serial && b.readyMemberLocked(b.conns[k.ConnSerial]) {
			continue
		}
		drop[sid] = struct{}{}
	}
	if id != "" && b.byRuntime(id) == nil {
		for sid, k := range b.known {
			if k.Runtime == id && b.owner[sid] == nil {
				drop[sid] = struct{}{}
			}
		}
	}
	if len(drop) == 0 {
		return nil
	}
	released := make([]string, 0, len(drop))
	for sid := range drop {
		released = append(released, sid)
	}
	return released
}

// recomputeOwners picks, for every listed session, the connection that answers for it. Two runtimes can list the
// same session: pi's web server lists sessions it can open from disk (status offline) while a pi in a terminal has
// one of them running. The one running it wins — a send must not reach a second writer of a file pi does not lock —
// and among equals the newest connection (a runtime that reconnected). Callers hold b.mu.
func (b *Directory) recomputeOwners() {
	type claim struct {
		h    *Conn
		live bool
	}
	best := map[string]claim{}
	for _, h := range b.conns {
		if !b.readyMemberLocked(h) {
			continue
		}
		h.mu.Lock()
		for _, s := range h.sessions {
			c := claim{h: h, live: s.Status != proto.StatusOffline}
			o, seen := best[s.SessionID]
			if !seen || c.live && !o.live || c.live == o.live && h.serial > o.h.serial {
				best[s.SessionID] = c
			}
		}
		h.mu.Unlock()
	}
	b.owner = make(map[string]*Conn, len(best))
	for id, c := range best {
		b.owner[id] = c.h
	}
}

// SetSessions is TakeSessionList for a list whose rows are the caller's.
func (b *Directory) SetSessions(h *Conn, list []proto.Session) (map[string]runtimereg.Attempt, []string) {
	return b.SetSessionList(h, list, runtimewire.AgyRowExtras{}, nil)
}

func (b *Directory) SetSessionList(h *Conn, list []proto.Session, agy runtimewire.AgyRowExtras, waits map[runtimewire.InputKey]InputReport) (map[string]runtimereg.Attempt, []string) {
	taken, _ := b.TakeSessionList(h, ListPush{rows: slices.Clone(list), agy: agy, waits: waits}, b.watches.Load())
	return taken.rewatch, taken.driven
}

// memberLocked: h is connected and no later connection took its place, so what it says still counts. Callers hold b.mu.
func (b *Directory) memberLocked(h *Conn) bool {
	return h != nil && b.conns[h.serial] == h && !h.superseded && !h.Ended()
}

// RegisterHello and Retire both change ready under b.mu and h.mu. A first
// hello needs membership alone. Session writes require a completed hello.
func (b *Directory) readyMemberLocked(h *Conn) bool {
	return b.memberLocked(h) && h.ready
}

// TakeSessionList transfers the rows to the registry.
// False, with nothing kept of the push, when h was replaced or has left: the list is another connection's past.
func (b *Directory) TakeSessionList(h *Conn, push ListPush, book *runtimereg.Watches) (ListTaken, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return ListTaken{}, false
	}
	var taken ListTaken
	list := push.rows
	for i := range list {
		list[i].SetRestartGone(false) // runtimes never attest node restart-interrupted absence
	}
	b.recordProcessesLocked(h, list)
	h.mu.Lock()
	h.noteLocked(push.notes)
	if x := push.extras; x != nil {
		h.resume, h.earlier, h.held, h.codexThreads, h.agyConversations = x.Resume, x.Earlier, x.Held, x.Threads, x.AgyConversations
		taken.moved = h.setTranscriptsLocked(x.Transcripts)
		if x.UnlistedSaid {
			taken.unlistedChanged = b.setUnlistedLocked(h.hello.Runtime, x.Unlisted)
		}
	}
	b.roStarts.Observe(h.serial, h.sessions, list)
	h.sessions = list
	h.sessionsGen.Add(1)
	if !h.sessionsListed {
		b.initialListGen++
		b.lastFirstListed = cmp.Or(h.hello.Name, h.hello.Runtime)
		if IsAgyDesktopRuntimeHello(h.hello) {
			b.desktopMembershipRev++
		}
	}
	h.sessionsListed = true
	if len(h.closed) > 0 {
		keepClosed, staleClosed := runtimeextras.ClosedSessionsToKeep(list, h.closed)
		for _, id := range staleClosed {
			delete(h.stopCauses, id)
		}
		if len(keepClosed) == 0 {
			h.closed = nil
		} else {
			h.closed = keepClosed
		}
	}
	h.agyPaneBackground = push.agy.Background
	h.agyNative = push.agy.Native
	h.agyACPActive = push.agy.ACPActive
	h.agyACPPIDs = push.agy.ACPPIDs
	h.inputWaits = b.reconcileInputs(h, list, push.waits)
	if agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) {
		h.agyPreviews = nextAgyPreviews(h.agyPreviews, list)
	}
	rt := h.hello.Runtime
	agent := cmp.Or(h.hello.Agent, rt)
	h.mu.Unlock()
	b.backAgain(rt) // its rows while it was away (runtimeaway.go): this list says what it has
	b.recomputeOwners()
	taken.rewatch = map[string]runtimereg.Attempt{}
	now := b.Clock()
	h.mu.Lock()
	b.agyWorkObserveSessionsLocked(h, agent, list, b.presenceClock())
	isRemoteConn := h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent
	for _, s := range list {
		if isRemoteConn {
			b.markRemoteLocked(s.SessionID)
		}
		if b.owner[s.SessionID] != h {
			continue // another runtime has it running (recomputeOwners)
		}
		if runtimereg.StartedHere(s) {
			b.remember(h, s.SessionID, now)
		}
		b.compactions.Observe(h, s)
		if st, ok := b.started[s.SessionID]; ok && st.runtime != h.hello.Runtime && now.Sub(st.at) < drivenFor &&
			s.Status != proto.StatusOffline && !h.drivenTold[s.SessionID] {
			if h.drivenTold == nil {
				h.drivenTold = map[string]bool{}
			}
			h.drivenTold[s.SessionID] = true
			taken.driven = append(taken.driven, s.SessionID)
		}
		if attempt, due := book.Listed(h.serial, s.SessionID); due {
			taken.rewatch[s.SessionID] = attempt
		}
	}
	h.mu.Unlock()
	return taken, true
}

// AcceptStart lists the session of reply on h, or refuses it, with nothing kept, when h no longer answers for what it
// was asked. When the start binds a session read-only, Directory acquires roModeMu before b.mu and invokes
// onReadonlyBound after releasing b.mu while still holding roModeMu so delayed mode commits cannot race with cleanup.
func (b *Directory) AcceptStart(h *Conn, reply StartReply, records *record.Store, onAccepted func(*proto.Session), onReadonlyBound func(sessionID string)) (row proto.Session, tell *Conn, ok bool) {
	readonly := reply.start.Readonly()
	if readonly {
		release := runtimeextras.AcquireModeLock(&b.roModeMu, true)
		defer release()
	}
	row, tell, ok = b.acceptStartCore(h, reply, records, onAccepted)
	if !ok {
		return proto.Session{}, nil, false
	}
	if readonly && onReadonlyBound != nil {
		onReadonlyBound(row.SessionID)
	}
	return row, tell, true
}

func (b *Directory) acceptStartCore(h *Conn, reply StartReply, records *record.Store, onAccepted func(*proto.Session)) (row proto.Session, tell *Conn, ok bool) {
	s, id, readonly := reply.row, reply.row.SessionID, reply.start.Readonly()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return row, nil, false
	}
	taken := b.owner[id] != nil && b.owner[id] != h
	if readonly && b.otherConnHasSessionLocked(h, id) {
		return row, nil, false
	}
	if reply.fork {
		if _, _, err := b.checkPeerGenLocked(h, IsAgyDesktopSessionID(id), reply.profileGen, true); err != nil || taken {
			return row, nil, false
		}
	}
	if (readonly || reply.fork) && IsAgyDesktopSessionID(id) {
		if _, err := b.checkDesktopClaimLocked(h, nil, id, reply.profileGen); err != nil {
			return row, nil, false
		}
	}
	h.mu.Lock()
	takeBack, allowed := b.allowsStartLocked(h, reply, taken, records)
	if !allowed {
		h.mu.Unlock()
		return row, nil, false
	}
	previous := h.sessions
	h.noteLocked(reply.notes)
	h.sessions = slices.Clone(h.sessions)
	if i := slices.IndexFunc(h.sessions, func(r proto.Session) bool { return r.SessionID == id }); i >= 0 {
		h.sessions[i] = s
	} else {
		h.sessions = append(h.sessions, s)
	}
	sessions := h.sessions
	delete(h.stopCauses, id)
	delete(h.closed, id)
	if reply.transcript != "" {
		if h.transcripts == nil {
			h.transcripts = map[string]string{}
		}
		h.transcripts[id] = reply.transcript
	}
	h.mu.Unlock()
	b.recomputeOwners()
	if readonly && b.owner[id] != h {
		h.mu.Lock()
		h.sessions = previous
		h.mu.Unlock()
		b.recomputeOwners()
		return row, nil, false
	}
	b.recordProcessesLocked(h, sessions)
	h.mu.Lock()
	if readonly {
		delete(h.pendingPlanModes, id)
	}
	if h.hello.Caps.Assistant && h.hello.Caps.RemoteAgent {
		b.markRemoteLocked(id)
	}
	if runtimereg.StartedHere(s) || readonly { // a read-only fork is remembered even when its row is only starting
		b.remember(h, id, b.Clock())
	}
	h.mu.Unlock()
	b.noteStarted(h, id, b.Clock())
	if b.owner[id] == h {
		b.roStarts.Clear(takeBack)
	}
	if o := b.owner[id]; o != nil && o != h {
		o.mu.Lock()
		if running, listed := o.rowLocked(id); listed {
			s = cloneSession(running) // the running one's row: its status, title, agent
			if s.Status != proto.StatusOffline && !o.drivenTold[id] {
				if o.drivenTold == nil {
					o.drivenTold = map[string]bool{}
				}
				o.drivenTold[id] = true
				tell = o
			}
		}
		o.mu.Unlock()
	}
	if onAccepted != nil {
		onAccepted(&s)
	}
	return cloneSession(s), tell, true
}

// allowsStartLocked reports whether h may list the session of reply, and what a plain start then takes back from a
// read-only window (runtimebind.Windows.CheckPlain). taken: another connection owns it. Callers hold b.mu and h.mu.
func (b *Directory) allowsStartLocked(h *Conn, reply StartReply, taken bool, records *record.Store) (none runtimebind.Clearance, ok bool) {
	if !b.readyMemberLocked(h) || h.profileGen != reply.profileGen {
		return none, false
	}
	id, readonly := reply.row.SessionID, reply.start.Readonly()
	if (readonly || reply.allowDispatchRO) && h.capGen != reply.capGen {
		return none, false
	}
	boundRT, _, dispatch, _, conflict := ReadonlyBinding(records, reply.checkIDs...)
	if conflict {
		return none, false
	}
	if readonly {
		return none, !taken && (boundRT == "" || boundRT == h.hello.Runtime) && !b.roStarts.Refuses(reply.start, id, reply.checkIDs...)
	}
	if len(reply.checkIDs) > 1 && b.roStarts.Pending(reply.checkIDs[1:]...) {
		return none, false
	}
	takeBack, ok := b.roStarts.CheckPlain(reply.start, id, boundRT != "" || dispatch && !reply.allowDispatchRO)
	if takeBack != none && reply.row.StartError != "" {
		return none, false
	}
	return takeBack, ok
}

// BeginReadonlyStart opens the window of a read-only start when h is still an active, ready member at the expected
// generations and all fail-closed checks pass. Every opened start is settled by FinishReadonlyStart.
func (b *Directory) BeginReadonlyStart(h *Conn, ask ReadonlyAsk, records *record.Store) (runtimebind.Start, bool) {
	if b == nil || h == nil {
		return runtimebind.Start{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return runtimebind.Start{}, false
	}
	h.mu.Lock()
	curProfileGen, curCapGen := h.profileGen, h.capGen
	rtID := h.hello.Runtime
	roSandbox, agySandboxSent := h.agentTraits.ReadonlySandbox, h.agySandboxSent
	var supported bool
	if ask.launcher == "" && ask.runs == "" {
		supported = h.supportsEnforcedReadonlyLocked("")
	} else {
		supported = h.supportsEnforcedReadonlyLockedForLauncher(cmp.Or(ask.runs, ask.launcher))
	}
	h.mu.Unlock()
	if !supported || !runtimeextras.ReadonlyStartWindowForIDs(curProfileGen, curCapGen, ask.profileGen, ask.capGen, b.roStarts.Pending,
		func(ids ...string) (string, bool, bool, string, bool) { return ReadonlyBinding(records, ids...) },
		func(ids []string) string { return ReadonlyLauncher(records, ids) },
		func(id string) []string { return TrustedSessions(records, id) },
		ask.ids, ask.seeds, rtID, ask.sandboxed, roSandbox, agySandboxSent, runtimeextras.OtherOwner(b.owner, h, ask.seeds...), ask.launcher, supported) {
		return runtimebind.Start{}, false
	}
	return b.roStarts.BeginReadonly(h.serial, runtimeextras.OwnerIDSet(b.owner), ask.predicted...), true
}

func (b *Directory) FinishReadonlyStart(s runtimebind.Start, accepted bool, ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roStarts.Finish(s, accepted, ids...)
}

// BeginPlainStart notes a writable start when h is still an active, ready member at the expected generations
// and nothing restricts what it is about.
func (b *Directory) BeginPlainStart(h *Conn, expected string, ask PlainAsk, records *record.Store) (runtimebind.Start, bool) {
	if b == nil || h == nil {
		return runtimebind.Start{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return runtimebind.Start{}, false
	}
	h.mu.Lock()
	curProfileGen, curCapGen := h.profileGen, h.capGen
	h.mu.Unlock()
	if b.roStarts.Pending(ask.ids...) || !runtimeextras.PlainStartAllowed(curProfileGen, curCapGen, ask.profileGen, ask.capGen, b.roStarts.Pending,
		func(ids ...string) (string, bool, bool, string, bool) { return ReadonlyBinding(records, ids...) },
		ask.ids, ask.dispatchOnly, func(id string) []string { return TrustedSessions(records, id) }, ask.seeds...) {
		return runtimebind.Start{}, false
	}
	return b.roStarts.BeginPlain(h.serial, expected), true
}

func (b *Directory) IsPendingReadonly(ids ...string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.roStarts.Pending(ids...)
}

// readonlySnapshot reads pending-window and persisted binding state under one registry lock so a late gate cannot mix
// pre-close binding with post-close pending state. Lock order is b.mu then the session-state lock in lookup.
func (b *Directory) ReadonlySnapshot(ids []string, records *record.Store) (pending bool, rt string, persistedSandbox, dispatch bool, cwd string, conflict bool) {
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		pending = b.roStarts.Pending(ids...)
	}
	rt, persistedSandbox, dispatch, cwd, conflict = ReadonlyBinding(records, ids...)
	return
}

// assistantRuntimeByPrefix returns the newest ready assistant runtime matching id's session prefix.
func (b *Directory) AssistantRuntimeByPrefix(id string) (*Conn, bool) {
	if b == nil || id == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *Conn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.hello.Caps.Assistant && runtimeSessionPrefixMatches(h.hello, id)
		h.mu.Unlock()
		if ok && (best == nil || h.serial > best.serial) {
			best = h
		}
	}
	return best, best != nil
}

// UnlistedAssistantRuntime reports a ready assistant runtime that has not yet pushed its first runtime.sessions list.
func (b *Directory) UnlistedAssistantRuntime() (string, bool) {
	return b.unlistedRuntime(func(hello *runtimewire.Hello) bool { return hello.Caps.Assistant })
}

// IncompleteSince reports whether a list whose runtime rows were copied under snap may be missing
// a connected runtime's first list.
func (b *Directory) IncompleteSince(snap ListSnapshot) (string, bool) {
	if snap.hasUnlisted {
		return snap.unlistedName, true
	}
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if snap.recorded && b.initialListGen != snap.initialListGen {
		return b.lastFirstListed, true
	}
	return b.unlistedRuntimeLocked(func(*runtimewire.Hello) bool { return true })
}

func (b *Directory) unlistedRuntime(matches func(*runtimewire.Hello) bool) (string, bool) {
	if b == nil {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unlistedRuntimeLocked(matches)
}

func (b *Directory) unlistedRuntimeLocked(matches func(*runtimewire.Hello) bool) (string, bool) {
	var first *Conn
	var label string
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		pending := h.ready && !h.sessionsListed && matches(&h.hello)
		name := cmp.Or(h.hello.Name, h.hello.Runtime)
		h.mu.Unlock()
		if pending && (first == nil || h.serial < first.serial) {
			first, label = h, name
		}
	}
	return label, first != nil
}

func (b *Directory) OwnerOf(id string) *Conn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.owner[id]
	if o == nil || o.superseded || b.conns[o.serial] != o {
		return nil
	}
	return o
}

// AgyCompanionRows reports the local Antigravity companion's row provenance and activity as of its last list.
func (b *Directory) AgyCompanionRows() map[string]runtimewire.AgyCompanionRow {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]runtimewire.AgyCompanionRow
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.agentTraits.LocalStore && h.daemon == "" {
			for _, s := range h.sessions {
				if b.owner[s.SessionID] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]runtimewire.AgyCompanionRow, len(h.sessions))
				}
				active, known := h.agyACPActive[s.SessionID] // judged on native rows only (agyCompanionRowDriving)
				rows[s.SessionID] = runtimewire.AgyCompanionRow{
					Native:         h.agyNative[s.SessionID],
					ACPActive:      active && h.agyNative[s.SessionID],
					ACPKnown:       known && h.agyNative[s.SessionID],
					PaneBackground: cloneBackground(h.agyPaneBackground[s.SessionID]),
				}
			}
		}
		h.mu.Unlock()
	}
	return rows
}

// agyNativeRows are the rows the Antigravity companion lists as conversations Persona neither started nor continued
// (agy_native, agyexited.go), from the connections each such row is listed by now; nil when there are none.
func (b *Directory) AgyNativeRows() map[string]bool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows map[string]bool
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if h.agentTraits.LocalStore && h.daemon == "" {
			for id := range h.agyNative {
				if b.owner[id] != h {
					continue
				}
				if rows == nil {
					rows = make(map[string]bool, len(h.agyNative))
				}
				rows[id] = true
			}
		}
		h.mu.Unlock()
	}
	return rows
}

func (b *Directory) connectionOrderLocked() []*Conn {
	conns := make([]*Conn, 0, len(b.conns))
	for _, conn := range b.conns {
		if conn.superseded {
			continue
		}
		conns = append(conns, conn)
	}
	slices.SortFunc(conns, func(left, right *Conn) int {
		return cmp.Compare(left.serial, right.serial)
	})
	return conns
}

// AppendSessions appends every connected runtime's sessions to dst, each id once, in the order the runtimes connected.
func (b *Directory) AppendSessions(dst []proto.Session) []proto.Session {
	rows, _ := b.AppendSessionsWithState(dst)
	return rows
}

func (b *Directory) AppendSessionsWithState(dst []proto.Session) ([]proto.Session, ListSnapshot) {
	if b == nil {
		return dst, ListSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	snap := ListSnapshot{initialListGen: b.initialListGen, recorded: true}
	for _, h := range b.connectionOrderLocked() {
		h.mu.Lock()
		if h.ready && !h.sessionsListed && !snap.hasUnlisted {
			snap.hasUnlisted = true
			snap.unlistedName = cmp.Or(h.hello.Name, h.hello.Runtime)
		}
		for i := range h.sessions {
			if b.owner[h.sessions[i].SessionID] == h {
				row := h.sessions[i]
				b.compactions.Project(&row)
				row = cloneSession(row)
				row.SetRestartGone(false) // The runtime cannot attest a node restart.
				dst = append(dst, row)
			}
		}
		h.mu.Unlock()
	}
	// Then the rows of the runtimes that left within the retention window, which no connection lists.
	firstAway := len(dst)
	dst = runtimereg.AppendAway(dst, b.away, func(sid string) bool { return b.owner[sid] != nil }, b.Clock(), runtimereg.UnlistedKeep)
	for i := firstAway; i < len(dst); i++ {
		dst[i] = cloneSession(dst[i])
	}
	return dst, snap
}

func (b *Directory) WasStarted(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.started[id]
	return ok
}

// RowsOfAgent are the rows the active connected runtimes of agent own, each with its connection.
func (b *Directory) RowsOfAgent(agent string) []AgyRuntimeSnapshot {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []AgyRuntimeSnapshot
	for _, h := range b.conns {
		if h.superseded || h.Ended() {
			continue
		}
		h.mu.Lock()
		if h.ready && cmp.Or(h.hello.Agent, h.hello.Runtime) == agent {
			for i := range h.sessions {
				if b.owner[h.sessions[i].SessionID] == h {
					out = append(out, AgyRuntimeSnapshot{host: h, row: cloneSession(h.sessions[i])})
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

func (b *Directory) offerLocked(conn *Conn, accepts func(*runtimewire.Hello) bool) (string, bool) {
	conn.mu.Lock()
	id, offered := conn.hello.Runtime, conn.ready && accepts(&conn.hello)
	conn.mu.Unlock()
	return id, offered && (b.hostOff == nil || !b.hostOff(id))
}

func (b *Directory) launcherOwners() map[string]*Conn {
	owners := map[string]*Conn{}
	ownerIDs := map[string]string{}
	for _, h := range b.connectionOrderLocked() {
		rt, ok := b.offerLocked(h, func(hello *runtimewire.Hello) bool { return hello.Caps.Start })
		if !ok {
			continue
		}
		for _, l := range h.LauncherList() {
			name := l.Name
			if owners[name] != nil {
				b.warnOnce(fmt.Sprintf("launcher %d %s", h.serial, name), "runtime %s #%d: launcher %q is offered by runtime %s already; not offered twice",
					rt, h.serial, name, ownerIDs[name])
				continue
			}
			owners[name], ownerIDs[name] = h, rt
		}
	}
	return owners
}

func (b *Directory) PiModelCatalog() *Conn {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.connectionOrderLocked() {
		if _, ok := b.offerLocked(h, func(hello *runtimewire.Hello) bool { return hello.Agent == piAgent && hello.Caps.Models }); ok {
			return h
		}
	}
	return nil
}

// launchers are the runtimes' entries for the new-session form.
func (b *Directory) Launchers() []proto.Launcher {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []proto.Launcher
	for name, h := range b.launcherOwners() {
		l, _ := h.LauncherNamed(name)
		h.mu.Lock()
		out = append(out, h.formLauncherLocked(l))
		h.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// formLauncherLocked is h's launcher l as the new-session form lists it. Agent, as for a Codex launcher
// (proto.Launcher.Agent): what it starts is not Claude Code, so the apps do not offer it where only Claude Code or
// Codex can run (the Persona assistant). The permission modes it lists only then: Claude Code's are the apps' own
// five (#8261). Callers hold h.mu.
func (h *Conn) formLauncherLocked(l runtimewire.Launcher) proto.Launcher {
	agent := cmp.Or(l.Agent, h.hello.Agent, h.hello.Runtime)
	modes := l.PermissionModes
	if agent == "claude" {
		agent, modes = "", 0
	}
	assistant := h.hello.Caps.Assistant && l.Name == h.hello.Launcher
	assistantFor := ""
	if assistant && l.AssistantFor != l.Name { // only the launcher that runs the assistant says what it runs it for
		assistantFor = l.AssistantFor
	}
	own := agent == h.hello.Runtime // not another agent's launcher the companion also offers
	builtinCompanion := h.builtinCompanionLocked() && own
	// model.run answers for it with the node's own agy: the built-in companion's, or an external one's on the node's own
	// agy sign-in (RuntimeHost.localAgyAccount, #28936).
	modelRun := builtinCompanion || h.localAgy && own
	inboxPolicy := builtinCompanion && assistant && h.inboxPolicyLocked()
	guestIsolation := builtinCompanion && assistant && h.guestIsolationLocked()
	enforceReadonly := h.supportsEnforcedReadonlyLockedForLauncher(l.Name)
	return proto.Launcher{Name: l.Name, Model: l.Model, Source: h.hello.Runtime, Agent: agent, QuotaScope: proto.RuntimeQuotaScope(h.hello.Runtime, l.Name), PromptOptional: l.PromptOptional, Assistant: assistant, SupervisionPolicy: assistant && h.hello.Caps.SupervisionPolicy, InboxPolicy: inboxPolicy, GuestIsolation: guestIsolation, EnforceReadonly: enforceReadonly, AssistantFor: assistantFor, AutoAccept: l.AutoAccept, DisplayName: l.DisplayName, PermissionModes: modes, BuiltinCompanion: builtinCompanion, ModelRun: modelRun}
}

// launcherRuntime is the runtime offering a launcher name, nil when none does.
func (b *Directory) LauncherRuntime(name string) *Conn {
	if b == nil || name == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.launcherOwners()[name]
}

// sessionInPane is the session a runtime runs in the terminal pane (its list's pane_id, as own writes it: node ownPane
// takes the node's own herdr session off), "" when none says so. Only sessions it lists as running: a pane outlives
// the pi that told it.
func (b *Directory) SessionInPane(pane string, own func(string) string) string {
	if b == nil || pane == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		for _, s := range h.sessions {
			// The hint as the node writes panes, or bare as an extension that does not name the session sends it.
			if p := h.panes[s.SessionID]; p != "" && (p == pane || own(p) == pane) && s.Status != proto.StatusOffline {
				h.mu.Unlock()
				return s.SessionID
			}
		}
		h.mu.Unlock()
	}
	return ""
}

// markClosed records that session.close succeeded on h for id, immediately evicting any stale listed row from h
// without forgetting b.known[id] (so history reads still route to h) while waiting for the runtime's next snapshot.
func (b *Directory) MarkClosed(h *Conn, id string) {
	b.MarkClosedAtGen(h, id, 0, false)
}

func (b *Directory) mutateConnAtGen(h *Conn, expectGen uint64, checkGen, recompute bool, fn func() bool) bool {
	if b == nil || h == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return false
	}
	h.mu.Lock()
	if checkGen && h.profileGen != expectGen {
		h.mu.Unlock()
		return false
	}
	ok := fn()
	h.mu.Unlock()
	if ok && recompute {
		b.recomputeOwners()
	}
	return ok
}

func (b *Directory) MarkArchivedAtGen(h *Conn, id string, expectGen uint64, checkGen bool) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, true, func() bool {
		h.sessions = slices.DeleteFunc(slices.Clone(h.sessions), func(s proto.Session) bool { return s.SessionID == id })
		if h.closeGen == nil {
			h.closeGen = map[string]uint64{}
		}
		h.closeGen[id]++
		return true
	})
}

func (b *Directory) PurgeReplacedDesktop(h *Conn) []string {
	if b == nil || h == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h.superseded = true
	b.drainConnWorkersLocked(h)
	h.mu.Lock()
	rt := h.hello.Runtime
	h.mu.Unlock()
	drop := map[string]struct{}{}
	for sid, owner := range b.owner {
		if owner == h {
			drop[sid] = struct{}{}
		}
	}
	for sid, k := range b.known {
		if k.Runtime == rt && (b.owner[sid] == nil || b.owner[sid] == h) {
			drop[sid] = struct{}{}
			delete(b.known, sid)
		}
	}
	b.desktopMembershipRev++
	b.recomputeOwners()
	if len(drop) == 0 {
		return nil
	}
	out := make([]string, 0, len(drop))
	for sid := range drop {
		out = append(out, sid)
	}
	return out
}

func (b *Directory) MarkClosedAtGen(h *Conn, id string, expectGen uint64, checkGen bool) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, true, func() bool {
		h.sessions = slices.DeleteFunc(slices.Clone(h.sessions), func(s proto.Session) bool { return s.SessionID == id })
		if h.closed == nil {
			h.closed = map[string]bool{}
		}
		if h.closeGen == nil {
			h.closeGen = map[string]uint64{}
		}
		h.closed[id] = true
		h.closeGen[id]++
		b.compactions.Closed(h, id)
		return true
	})
}

func (b *Directory) SetSessionManualTitleAtGen(h *Conn, id string, expectGen uint64, checkGen bool, title string) bool {
	if id == "" || title == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		h.sessions = runtimeextras.SetRowManualTitle(h.sessions, id, title)
		return true
	})
}

func (b *Directory) SetStopCauseAtGen(h *Conn, id string, expectGen uint64, checkGen bool, cause proto.StopCause) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		if h.stopCauses == nil {
			h.stopCauses = map[string]proto.StopCause{}
		}
		h.stopCauses[id] = cause
		return true
	})
}

func (h *Conn) CloseGenOf(id string) uint64 {
	if h == nil || id == "" {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeGen[id]
}

func (h *Conn) ClosedOnGen(id string, expectGen uint64) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen == expectGen && h.closed[id]
}

func (h *Conn) HasRowOrClosed(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed[id] {
		return true
	}
	_, ok := h.rowLocked(id)
	return ok
}

func (h *Conn) CurrentProfileGen() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileGen
}

func (h *Conn) HasLiveRow(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	row, ok := h.rowLocked(id)
	h.mu.Unlock()
	return ok && row.Status != proto.StatusOffline
}

func (b *Directory) ClearCloseStateAtGen(h *Conn, id string, expectGen uint64, checkGen bool, expectCloseGen ...uint64) bool {
	if id == "" {
		return false
	}
	return b.mutateConnAtGen(h, expectGen, checkGen, false, func() bool {
		if len(expectCloseGen) > 0 && h.closeGen[id] != expectCloseGen[0] {
			return false
		}
		delete(h.stopCauses, id)
		delete(h.closed, id)
		return true
	})
}

// setSessionManualTitle updates h's cached row title immediately after session.rename succeeds.
func (h *Conn) setSessionManualTitle(id, title string) {
	if h == nil || id == "" || title == "" {
		return
	}
	h.mu.Lock()
	h.sessions = runtimeextras.SetRowManualTitle(h.sessions, id, title)
	h.mu.Unlock()
}

func (h *Conn) ClearSessionQueueIfUnchanged(id string, gen uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessionsGen.Load() == gen {
		h.sessions, _ = runtimeextras.ClearRowQueue(h.sessions, id)
	}
}

// AgyPaneRenameConn returns the local, non-daemon, non-remote Antigravity companion that can rename conversation's
// title in rootDir together with the profile generation captured under the same lock hold.
func (b *Directory) AgyPaneRenameConn(conversation, rootDir, defaultRoot string) (*Conn, uint64) {
	if b == nil || conversation == "" {
		return nil, 0
	}
	rootMatches := func(h *Conn) bool {
		if dir := h.hello.DataDir; dir != "" {
			return sameDir(dir, rootDir)
		}
		return h.agentTraits.LocalStore && (rootDir == "" || sameDir(rootDir, defaultRoot))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var best *Conn
	var bestGen uint64
	var bestOwns bool
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		local := h.ready && agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent) && rootMatches(h)
		canRename := local && h.hello.Caps.Rename
		owns := local && (b.owner[agyAgent+"-"+conversation] == h || b.owner[h.hello.Runtime+"-"+conversation] == h)
		gen := h.profileGen
		h.mu.Unlock()
		if owns && !canRename {
			return nil, 0
		}
		if canRename && (best == nil || (owns && !bestOwns) || (owns == bestOwns && h.serial > best.serial)) {
			best, bestGen, bestOwns = h, gen, owns
		}
	}
	return best, bestGen
}

// RowOf is the row of the runtime that answers for session id, with that runtime.
func (b *Directory) RowOf(id string) (proto.Session, *Conn, bool) {
	s, h, _, ok := b.RowOfGen(id)
	return s, h, ok
}

func (b *Directory) RowOfGen(id string) (proto.Session, *Conn, uint64, bool) {
	if b == nil || id == "" {
		return proto.Session{}, nil, 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if !b.readyMemberLocked(h) {
		return proto.Session{}, nil, 0, false
	}
	h.mu.Lock()
	s, ok := h.rowLocked(id)
	if ok {
		s = cloneSession(s)
	}
	gen := h.profileGen
	h.mu.Unlock()
	return s, h, gen, ok
}

const (
	AgyRemoteRuntimeID = "agy-remote"
	agyRemotePrefix    = "agyr-"
)

// runtimeSessionPrefixMatches reports whether session id belongs to runtime hello's session ID namespace.
func runtimeSessionPrefixMatches(hello runtimewire.Hello, id string) bool {
	return runtimeextras.RuntimeSessionPrefixMatches(hello.Runtime, hello.Agent, id, AgyRemoteRuntimeID, agyRemotePrefix)
}

func (h *Conn) OwnsSessionPrefix(id string) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	hello := h.hello
	h.mu.Unlock()
	return runtimeSessionPrefixMatches(hello, id)
}

// UnlistedRuntimeByPrefix reports a ready runtime matching id's session prefix that has not pushed its first list yet.
func (b *Directory) UnlistedRuntimeByPrefix(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	return b.unlistedRuntime(func(hello *runtimewire.Hello) bool { return runtimeSessionPrefixMatches(*hello, id) })
}

const runtimePreHelloGrace = 10 * time.Second

func (b *Directory) HasPreHelloConn() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hasPreHelloConnLocked(b.Clock())
}

func (b *Directory) hasPreHelloConnLocked(now time.Time) bool {
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		pending := !h.ready && h.daemon == "" && !h.acceptedAt.IsZero() && now.Sub(h.acceptedAt) < runtimePreHelloGrace
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

// desktopOwnersOf returns all ready local Antigravity Desktop companions currently listing id.
func (b *Directory) DesktopOwnersOf(id string) []*Conn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.desktopOwnersOfLocked(id)
}

func (b *Directory) desktopOwnersOfLocked(id string) []*Conn {
	var out []*Conn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && h.daemon == "" && IsAgyDesktopRuntimeHello(h.hello)
		if match {
			_, match = h.rowLocked(id)
		}
		h.mu.Unlock()
		if match {
			out = append(out, h)
		}
	}
	return out
}

// unlistedDesktopByPrefix reports a ready Desktop companion matching id's prefix that has not pushed its first list yet.
func (b *Directory) UnlistedDesktopByPrefix(id string) (runtimeID string, supportsProbe bool, ok bool) {
	if b == nil || id == "" {
		return "", false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unlistedDesktopByPrefixLocked(id)
}

func (b *Directory) unlistedDesktopByPrefixLocked(id string) (runtimeID string, supportsProbe bool, ok bool) {
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && !h.sessionsListed && h.daemon == "" && IsAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		rtID, probe := h.hello.Runtime, h.hello.Caps.VerifySession && h.hello.Caps.ProbeOwner
		h.mu.Unlock()
		if match {
			return rtID, probe, true
		}
	}
	return "", false, false
}

func (b *Directory) listedDesktopPeersByPrefixLocked(id string) []PeerGen {
	var out []PeerGen
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		ok := h.ready && h.sessionsListed && h.daemon == "" && IsAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		gen := h.profileGen
		h.mu.Unlock()
		if ok {
			out = append(out, PeerGen{conn: h, gen: gen})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].conn.serial < out[j].conn.serial })
	return out
}

func (b *Directory) DesktopPeerSummary(id string) (hasPreHello, unlistedSingle, multiDesktop bool, unlistedLabel string) {
	if b == nil || id == "" {
		return false, false, false, ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hasPreHello = b.hasPreHelloConnLocked(b.Clock())
	total := 0
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		match := h.ready && h.daemon == "" && IsAgyDesktopRuntimeHello(h.hello) && runtimeSessionPrefixMatches(h.hello, id)
		unlisted, label := match && !h.sessionsListed, cmp.Or(h.hello.Name, h.hello.Runtime)
		h.mu.Unlock()
		if match {
			total++
			if unlisted {
				unlistedSingle, unlistedLabel = true, label
			}
		}
	}
	return hasPreHello, total == 1 && unlistedSingle, total > 1, unlistedLabel
}

func (b *Directory) DesktopProbeSnapshot(id string) (peers []PeerGen, memRev uint64, awayLabel string, ok bool) {
	if b == nil || id == "" {
		return nil, 0, "", true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hasPreHelloConnLocked(b.Clock()) {
		return nil, 0, agyDesktopRuntimeID, false
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return nil, 0, rt, false
	}
	return b.listedDesktopPeersByPrefixLocked(id), b.desktopMembershipRev, "", true
}

func (b *Directory) ValidateDesktopProbeSet(id string, peers []PeerGen, winner *Conn, winnerGen uint64, requireNoOwners, rememberWinner bool) (uint64, error) {
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hasPreHelloConnLocked(b.Clock()) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
		return 0, b.awayErr(rt)
	}
	cur := b.listedDesktopPeersByPrefixLocked(id)
	if len(cur) != len(peers) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	for i, p := range peers {
		if cur[i] != p {
			return 0, b.awayErr(p.conn.Label())
		}
		if _, _, err := b.checkPeerGenLocked(p.conn, true, p.gen, true); err != nil {
			return 0, err
		}
	}
	if requireNoOwners && (len(b.desktopOwnersOfLocked(id)) > 0 || b.owner[id] != nil) {
		return 0, b.awayErr(agyDesktopRuntimeID)
	}
	if winner != nil {
		if _, err := b.checkDispatchCtxLocked(winner, id, true, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), winnerGen, false))); err != nil {
			return 0, err
		}
		if rememberWinner && b.owner[id] == nil {
			winner.mu.Lock()
			b.remember(winner, id, b.Clock())
			winner.mu.Unlock()
		}
	}
	return b.desktopMembershipRev, nil
}

// invalidateDataDir updates h's resolved data directory, bumps its profile generation, and atomically clears prior
// profile inventory and ownership when the directory changed after listing sessions.
func (b *Directory) InvalidateDataDir(h *Conn, cleanDir string) bool {
	if b == nil || h == nil || cleanDir == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.readyMemberLocked(h) {
		return false
	}
	h.mu.Lock()
	if !h.ready || h.daemon != "" || h.hello.DataDir == cleanDir {
		h.mu.Unlock()
		return false
	}
	prevDir := h.hello.DataDir
	h.hello.DataDir = cleanDir
	h.profileGen++
	wasListed := h.sessionsListed || len(h.sessions) > 0
	isDesktop := IsAgyDesktopRuntimeHello(h.hello)
	rt := h.hello.Runtime
	if wasListed {
		h.sessions, h.sessionsListed, h.closed, h.closeGen, h.stopCauses, h.panes, h.resume = nil, false, nil, nil, nil, nil, nil
		h.transcripts, h.earlier, h.held, h.codexThreads, h.agyConversations, h.agyPaneBackground = nil, nil, nil, nil, nil, nil
		h.agyNative, h.agyACPActive, h.agyACPPIDs, h.agyPreviews, h.inputWaits, h.pendingPlanModes = nil, nil, nil, nil, nil, nil
	}
	h.mu.Unlock()
	if b.lastDataDir == nil {
		b.lastDataDir = map[string]string{}
	}
	b.lastDataDir[rt] = cleanDir
	if !wasListed && prevDir == "" {
		return false
	}
	if isDesktop {
		b.desktopMembershipRev++
		for sid := range b.unclaimed {
			if IsAgyDesktopSessionID(sid) {
				delete(b.unclaimed, sid)
			}
		}
	}
	b.recomputeOwners()
	if isDesktop || prevDir != "" {
		for sid, k := range b.known {
			if k.Runtime == rt && (b.owner[sid] == nil || k.ConnSerial == h.serial) {
				delete(b.known, sid)
			}
		}
	}
	return true
}

func (b *Directory) OwnerConnGen(id string) (*Conn, uint64, bool) {
	if b == nil || id == "" {
		return nil, 0, false
	}
	if parent, _, split := SplitRuntimeChild(id); split {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.owner[id]
	if !b.readyMemberLocked(h) {
		return nil, 0, false
	}
	h.mu.Lock()
	gen := h.profileGen
	h.mu.Unlock()
	return h, gen, true
}

func (b *Directory) ownerScope(id string) (serial int, gen uint64, ok bool) {
	h, gen, ok := b.OwnerConnGen(id)
	if !ok {
		return 0, 0, false
	}
	return h.serial, gen, true
}

func (b *Directory) OwnsGen(h *Conn, id string) (uint64, bool) {
	if b == nil || h == nil || id == "" {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownsGenLocked(h, id)
}

func (b *Directory) ownsGenLocked(h *Conn, id string) (uint64, bool) {
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	if !b.readyMemberLocked(h) {
		return 0, false
	}
	h.mu.Lock()
	rt, gen, closed := h.hello.Runtime, h.profileGen, h.closed[id]
	h.mu.Unlock()
	if closed {
		return 0, false
	}
	if o := b.owner[id]; o != nil {
		if o != h {
			return 0, false
		}
	} else if k, ok := b.known[id]; !ok || k.Runtime != rt || (IsAgyDesktopSessionID(id) && k.ConnSerial > 0 && (k.ConnSerial != h.serial || k.ProfileGen != gen)) {
		return 0, false
	}
	if IsAgyDesktopSessionID(id) {
		if owners := b.desktopOwnersOfLocked(id); len(owners) > 1 || (len(owners) == 1 && owners[0] != h) {
			return 0, false
		}
	}
	return gen, true
}

func (b *Directory) OwnsAtGen(h *Conn, id string, expectGen uint64) bool {
	gen, ok := b.OwnsGen(h, id)
	return ok && gen == expectGen
}

func (b *Directory) checkPeerGenLocked(h *Conn, isDesktop bool, expectGen uint64, checkGen bool) (uint64, string, error) {
	h.mu.Lock()
	ready, listed, gen, rtLabel := h.ready, h.sessionsListed, h.profileGen, cmp.Or(h.hello.Name, h.hello.Runtime)
	h.mu.Unlock()
	if !b.memberLocked(h) || !ready || (checkGen && gen != expectGen) || (isDesktop && !listed) {
		return 0, rtLabel, b.awayErr(rtLabel)
	}
	return gen, rtLabel, nil
}

// checkPeerGen verifies under b.mu -> h.mu that h is a live, non-superseded member at expectGen.
func (b *Directory) CheckPeerGen(h *Conn, isDesktop bool, expectGen uint64, checkGen bool) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, b.awayErr("")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	gen, _, err := b.checkPeerGenLocked(h, isDesktop, expectGen, checkGen)
	return gen, err
}

// ownsLiveAtGen atomically verifies h is live, non-superseded, at expectGen, and uniquely owns live session id
// (enforcing full ownsLive closed/archived/deleted/disconnected checks plus unique Desktop ownership).
func (b *Directory) OwnsLiveAtGen(h *Conn, id string, expectGen uint64) bool {
	if b == nil || h == nil || id == "" {
		return false
	}
	if parent, _, ok := SplitRuntimeChild(id); ok {
		id = parent
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	isDesktop := IsAgyDesktopSessionID(id)
	if _, err := b.checkDispatchCtxLocked(h, id, isDesktop, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), expectGen, true))); err != nil {
		return false
	}
	h.mu.Lock()
	row, ok := h.rowLocked(id)
	closed := h.closed[id]
	h.mu.Unlock()
	return ok && !closed && runtimereg.LiveSessionRow(row) && (!isDesktop || b.owner[id] == h)
}

func (b *Directory) CheckDispatch(h *Conn, id string, isDesktop bool, expectGen uint64, checkGen, leased bool) (uint64, error) {
	d := runtimeextras.RuntimeDispatchCtx{}
	if checkGen || leased {
		d = runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDispatchCtx(context.Background(), expectGen, leased))
	}
	if !checkGen {
		return b.checkDispatchSimple(h, id, isDesktop, leased)
	}
	return b.CheckDispatchCtx(h, id, isDesktop, d)
}

func (b *Directory) checkDispatchSimple(h *Conn, id string, isDesktop, leased bool) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkDispatchLocked(h, id, isDesktop, 0, false, leased, false, false, nil, 0, false)
}

func (b *Directory) CheckDispatchCtx(h *Conn, id string, isDesktop bool, d runtimeextras.RuntimeDispatchCtx) (uint64, error) {
	if h == nil {
		return 0, b.awayErr("")
	}
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkDispatchCtxLocked(h, id, isDesktop, d)
}

func (b *Directory) checkDispatchCtxLocked(h *Conn, id string, isDesktop bool, d runtimeextras.RuntimeDispatchCtx) (uint64, error) {
	from, _ := d.HandoverFrom().(*Conn)
	return b.checkDispatchLocked(h, id, isDesktop, d.Gen(), d.HasGen(), d.Leased(), d.LiveHandover(), d.Handover(), from, d.DesktopRev(), d.HasDesktopRev())
}

func (b *Directory) checkDispatchLocked(h *Conn, id string, isDesktop bool, expectGen uint64, checkGen, leased, liveHandover, handover bool, handoverFrom *Conn, desktopRev uint64, hasDesktopRev bool) (uint64, error) {
	gen, rtLabel, err := b.checkPeerGenLocked(h, isDesktop, expectGen, checkGen)
	if err != nil || id == "" {
		return gen, err
	}
	listedOnH, liveOnH, closedOnH := false, false, false
	if leased || liveHandover || handover {
		h.mu.Lock()
		row, ok := h.rowLocked(id)
		closedOnH = h.closed[id]
		h.mu.Unlock()
		listedOnH = ok
		liveOnH = ok && !closedOnH && runtimereg.LiveSessionRow(row)
	}
	if handover && !liveHandover && (closedOnH || (listedOnH && !liveOnH)) {
		return 0, b.awayErr(rtLabel)
	}
	if !isDesktop {
		if liveHandover && (!liveOnH || b.owner[id] != h) {
			return 0, b.awayErr(rtLabel)
		}
		ownerMismatch := b.owner[id] != nil && b.owner[id] != h && (!handover || handoverFrom == nil || b.owner[id] != handoverFrom)
		if (leased && !liveOnH) || (!leased && ownerMismatch) {
			return 0, b.awayErr(rtLabel)
		}
		return gen, nil
	}
	owners := b.desktopOwnersOfLocked(id)
	if handover && handoverFrom != nil {
		owners = slices.DeleteFunc(owners, func(c *Conn) bool { return c == handoverFrom })
	}
	ownerMismatch := b.owner[id] != nil && b.owner[id] != h && (!handover || handoverFrom == nil || b.owner[id] != handoverFrom)
	if len(owners) > 1 || (len(owners) == 1 && owners[0] != h) || ownerMismatch {
		return 0, sessionexec.Refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
	}
	if (leased || liveHandover) && (!liveOnH || (liveHandover && b.owner[id] != h)) {
		return 0, b.awayErr(rtLabel)
	}
	if hasDesktopRev {
		if b.desktopMembershipRev != desktopRev || b.hasPreHelloConnLocked(b.Clock()) {
			return 0, b.awayErr(agyDesktopRuntimeID)
		}
		if rt, _, unlisted := b.unlistedDesktopByPrefixLocked(id); unlisted {
			return 0, b.awayErr(rt)
		}
	}
	return gen, nil
}

// hasListedRuntimePrefix reports whether any ready connected runtime matching id's session prefix has already
// pushed its initial runtime.sessions list.
func (b *Directory) HasListedRuntimePrefix(id string) bool {
	return len(b.ListedByPrefix(id)) > 0
}

// listedByPrefix returns ready connected runtimes matching id's session prefix that have already pushed their
// initial runtime.sessions list.
func (b *Directory) ListedByPrefix(id string) []*Conn {
	if b == nil || id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Conn
	for _, h := range b.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		listed := h.ready && h.sessionsListed && runtimeSessionPrefixMatches(h.hello, id)
		h.mu.Unlock()
		if listed {
			out = append(out, h)
		}
	}
	return out
}

func (b *Directory) GuestLocation(id string, checkOwner bool) (string, bool, bool) {
	if row, _, ok := b.RowOf(id); ok {
		return row.Cwd, true, true
	}
	if checkOwner {
		h, _, _ := b.Belongs(id)
		return "", false, h != nil
	}
	return "", false, false
}
