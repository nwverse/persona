package runtimeowner

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	PolicyPlain  = runtimewire.PolicyPlain
	PolicyAgy    = runtimewire.PolicyAgy
	PolicyCursor = runtimewire.PolicyCursor
)

// Facts is an immutable, isolated snapshot of a connection's identity and capabilities.
type Facts struct {
	hello      runtimewire.Hello
	daemon     string
	pid        int
	procID     osproc.ProcIdentity
	ready      bool
	updateOnly bool
	sameUser   bool
	builtinAgy bool
	localAgy   bool
	profileGen uint64
	capGen     uint64
}

func (f Facts) Hello() runtimewire.Hello    { return f.hello.Clone() }
func (f Facts) Daemon() string              { return f.daemon }
func (f Facts) PID() int                    { return f.pid }
func (f Facts) ProcID() osproc.ProcIdentity { return f.procID }
func (f Facts) Ready() bool                 { return f.ready }
func (f Facts) UpdateOnly() bool            { return f.updateOnly }
func (f Facts) SameUser() bool              { return f.sameUser }
func (f Facts) BuiltinAgy() bool            { return f.builtinAgy }
func (f Facts) LocalAgy() bool              { return f.localAgy }
func (f Facts) ProfileGen() uint64          { return f.profileGen }
func (f Facts) CapGen() uint64              { return f.capGen }

// Peer is a ready connection snapshot paired with the hello it advertised.
type Peer struct {
	conn   *Conn
	hello  runtimewire.Hello
	daemon bool
}

func (p Peer) Conn() *Conn              { return p.conn }
func (p Peer) Hello() runtimewire.Hello { return p.hello.Clone() }
func (p Peer) Daemon() bool             { return p.daemon }

// PeerGen pairs a connection with the profile generation observed for it.
type PeerGen struct {
	conn *Conn
	gen  uint64
}

func NewPeerGen(conn *Conn, gen uint64) PeerGen { return PeerGen{conn: conn, gen: gen} }
func (p PeerGen) Conn() *Conn                   { return p.conn }
func (p PeerGen) Gen() uint64                   { return p.gen }

// OpenConn describes a freshly accepted connection before its hello arrives.
type OpenConn struct {
	peer     *rpc.Peer
	drop     func()
	daemon   string
	pid      int
	procID   osproc.ProcIdentity
	proc     nodekit.RuntimeProcess
	sameUser bool
}

func NewOpenConn(peer *rpc.Peer) OpenConn { return OpenConn{peer: peer} }
func (o OpenConn) WithDrop(fn func()) OpenConn {
	o.drop = fn
	return o
}
func (o OpenConn) WithDaemon(id string) OpenConn {
	o.daemon = id
	return o
}
func (o OpenConn) WithPID(pid int) OpenConn {
	o.pid = pid
	return o
}
func (o OpenConn) WithProcID(id osproc.ProcIdentity) OpenConn {
	o.procID = id
	return o
}
func (o OpenConn) WithProc(p nodekit.RuntimeProcess) OpenConn {
	o.proc = p
	return o
}
func (o OpenConn) WithSameUser(same bool) OpenConn {
	o.sameUser = same
	return o
}

// Timing overrides a Directory's clock, waits, and optional host-PID verifier; zero values use defaults.
type Timing struct {
	now          func() time.Time
	handoverWait time.Duration
	removeWait   time.Duration
	presenceNow  func() time.Time
	identifyPID  func(int) osproc.ProcIdentity
	pidStillIs   func(osproc.ProcIdentity, int) bool
}

func NewTiming() Timing { return Timing{} }
func (t Timing) WithNow(fn func() time.Time) Timing {
	t.now = fn
	return t
}
func (t Timing) WithHandoverWait(d time.Duration) Timing {
	t.handoverWait = d
	return t
}
func (t Timing) WithRemoveWait(d time.Duration) Timing {
	t.removeWait = d
	return t
}
func (t Timing) WithPresenceNow(fn func() time.Time) Timing {
	t.presenceNow = fn
	return t
}
func (t Timing) WithHostPIDVerifier(identify func(int) osproc.ProcIdentity, stillIs func(osproc.ProcIdentity, int) bool) Timing {
	t.identifyPID = identify
	t.pidStillIs = stillIs
	return t
}

// StopCauseNote records a session stop-cause observation from a session row.
type StopCauseNote struct {
	id      string
	cause   proto.StopCause
	stopped bool
}

func NewStopCauseNote(id string, cause proto.StopCause, stopped bool) StopCauseNote {
	return StopCauseNote{id: id, cause: cause, stopped: stopped}
}
func (n StopCauseNote) ID() string             { return n.id }
func (n StopCauseNote) Cause() proto.StopCause { return n.cause }
func (n StopCauseNote) Stopped() bool          { return n.stopped }

// RowNotes holds pane and stop-cause observations accompanying a session list.
type RowNotes struct {
	panes  map[string]string
	causes []StopCauseNote
}

func NewRowNotes() RowNotes { return RowNotes{} }
func (n RowNotes) WithPanes(panes map[string]string) RowNotes {
	n.panes = panes
	return n
}
func (n RowNotes) WithCauses(causes []StopCauseNote) RowNotes {
	n.causes = causes
	return n
}
func (n *RowNotes) SetPane(id, pane string) {
	if n.panes == nil {
		n.panes = map[string]string{}
	}
	n.panes[id] = pane
}
func (n *RowNotes) AddCause(c StopCauseNote) {
	n.causes = append(n.causes, c)
}
func (n RowNotes) Panes() map[string]string { return maps.Clone(n.panes) }
func (n RowNotes) Causes() []StopCauseNote  { return slices.Clone(n.causes) }

// ListPush is one runtime.sessions push: the rows and the side data reported with them.
type ListPush struct {
	rows   []proto.Session
	notes  RowNotes
	extras *runtimewire.RowExtras
	agy    runtimewire.AgyRowExtras
	waits  map[runtimewire.InputKey]InputReport
}

func NewListPush(rows []proto.Session) ListPush { return ListPush{rows: rows} }
func (p ListPush) WithNotes(notes RowNotes) ListPush {
	p.notes = notes
	return p
}
func (p ListPush) WithExtras(extras *runtimewire.RowExtras) ListPush {
	p.extras = extras
	return p
}
func (p ListPush) WithAgy(agy runtimewire.AgyRowExtras) ListPush {
	p.agy = agy
	return p
}
func (p ListPush) WithWaits(waits map[runtimewire.InputKey]InputReport) ListPush {
	p.waits = waits
	return p
}

// ListTaken reports follow-up actions due after a runtime.sessions push was accepted.
type ListTaken struct {
	rewatch         map[string]runtimereg.Attempt
	driven          []string
	moved           []string
	unlistedChanged bool
}

func (t ListTaken) Rewatch() map[string]runtimereg.Attempt { return t.rewatch }
func (t ListTaken) Driven() []string                       { return t.driven }
func (t ListTaken) Moved() []string                        { return t.moved }
func (t ListTaken) UnlistedChanged() bool                  { return t.unlistedChanged }

// ListSnapshot records completeness metadata captured during AppendSessionsWithState.
type ListSnapshot struct {
	unlistedName   string
	hasUnlisted    bool
	initialListGen uint64
	recorded       bool
}

func (s ListSnapshot) UnlistedName() string   { return s.unlistedName }
func (s ListSnapshot) HasUnlisted() bool      { return s.hasUnlisted }
func (s ListSnapshot) InitialListGen() uint64 { return s.initialListGen }
func (s ListSnapshot) Recorded() bool         { return s.recorded }

// StartReply carries a runtime's start/fork answer and the generations under which it was requested.
type StartReply struct {
	start           runtimebind.Start
	profileGen      uint64
	capGen          uint64
	allowDispatchRO bool
	fork            bool
	row             proto.Session
	notes           RowNotes
	checkIDs        []string
	transcript      string
}

func NewStartReply(start runtimebind.Start, row proto.Session) StartReply {
	return StartReply{start: start, row: row}
}
func (r StartReply) WithGens(profileGen, capGen uint64) StartReply {
	r.profileGen, r.capGen = profileGen, capGen
	return r
}
func (r StartReply) WithAllowDispatchRO(allow bool) StartReply {
	r.allowDispatchRO = allow
	return r
}
func (r StartReply) WithFork(fork bool) StartReply {
	r.fork = fork
	return r
}
func (r StartReply) WithNotes(notes RowNotes) StartReply {
	r.notes = notes
	return r
}
func (r StartReply) WithCheckIDs(ids []string) StartReply {
	r.checkIDs = ids
	return r
}
func (r StartReply) WithTranscript(transcript string) StartReply {
	r.transcript = transcript
	return r
}

// ReadonlyAsk describes a prepared read-only start request validated by BeginReadonlyStart.
type ReadonlyAsk struct {
	profileGen uint64
	capGen     uint64
	predicted  []string
	ids        []string
	seeds      []string
	sandboxed  bool
	launcher   string
	runs       string
}

func NewReadonlyAsk(profileGen, capGen uint64) ReadonlyAsk {
	return ReadonlyAsk{profileGen: profileGen, capGen: capGen}
}
func (a ReadonlyAsk) WithPredicted(ids []string) ReadonlyAsk {
	a.predicted = ids
	return a
}
func (a ReadonlyAsk) WithIDs(ids []string) ReadonlyAsk {
	a.ids = ids
	return a
}
func (a ReadonlyAsk) WithSeeds(seeds []string) ReadonlyAsk {
	a.seeds = seeds
	return a
}
func (a ReadonlyAsk) WithSandboxed(sandboxed bool) ReadonlyAsk {
	a.sandboxed = sandboxed
	return a
}
func (a ReadonlyAsk) WithLauncher(launcher string) ReadonlyAsk {
	a.launcher = launcher
	return a
}
func (a ReadonlyAsk) WithRuns(runs string) ReadonlyAsk {
	a.runs = runs
	return a
}

// PlainAsk describes a prepared writable start request validated by BeginPlainStart.
type PlainAsk struct {
	profileGen   uint64
	capGen       uint64
	ids          []string
	seeds        []string
	dispatchOnly bool
}

func NewPlainAsk(profileGen, capGen uint64) PlainAsk {
	return PlainAsk{profileGen: profileGen, capGen: capGen}
}
func (a PlainAsk) WithIDs(ids []string) PlainAsk {
	a.ids = ids
	return a
}
func (a PlainAsk) WithSeeds(seeds []string) PlainAsk {
	a.seeds = seeds
	return a
}
func (a PlainAsk) WithDispatchOnly(dispatchOnly bool) PlainAsk {
	a.dispatchOnly = dispatchOnly
	return a
}

// AssistantWorker is a read-only view of one tracked assistant/guest worker process.
type AssistantWorker struct {
	host       *Conn
	runtimePID int
	pid        int
	procID     osproc.ProcIdentity
	session    string
	closed     bool
	revoked    bool
}

func (w AssistantWorker) Host() *Conn                 { return w.host }
func (w AssistantWorker) RuntimePID() int             { return w.runtimePID }
func (w AssistantWorker) PID() int                    { return w.pid }
func (w AssistantWorker) ProcID() osproc.ProcIdentity { return w.procID }
func (w AssistantWorker) Session() string             { return w.session }
func (w AssistantWorker) Closed() bool                { return w.closed }
func (w AssistantWorker) Revoked() bool               { return w.revoked }

// HeldCodexClaim is an active or retained Codex instance claim paired with the claiming runtime.
type HeldCodexClaim struct {
	runtime  string
	home     string
	endpoint string
}

func NewHeldCodexClaim(runtime, home, endpoint string) HeldCodexClaim {
	return HeldCodexClaim{runtime: runtime, home: home, endpoint: endpoint}
}
func (c HeldCodexClaim) Runtime() string  { return c.runtime }
func (c HeldCodexClaim) Home() string     { return c.home }
func (c HeldCodexClaim) Endpoint() string { return c.endpoint }
func (c HeldCodexClaim) WithHome(home string) HeldCodexClaim {
	c.home = home
	return c
}
func (c HeldCodexClaim) WithEndpoint(endpoint string) HeldCodexClaim {
	c.endpoint = endpoint
	return c
}

// AgyRuntimeSnapshot pairs a session row owned by an agent runtime with its owning connection.
type AgyRuntimeSnapshot struct {
	host *Conn
	row  proto.Session
}

func (s AgyRuntimeSnapshot) Host() *Conn        { return s.host }
func (s AgyRuntimeSnapshot) Row() proto.Session { return cloneSession(s.row) }

// AgyPrefixInfo holds an atomic snapshot of a local Antigravity runtime's id, data dir, and first session id.
type AgyPrefixInfo struct {
	runtime        string
	dataDir        string
	firstSessionID string
}

func (a AgyPrefixInfo) Runtime() string        { return a.runtime }
func (a AgyPrefixInfo) DataDir() string        { return a.dataDir }
func (a AgyPrefixInfo) FirstSessionID() string { return a.firstSessionID }

// ReachedRow is a narrow read-only projection of one runtime-listed session for route indexing.
type ReachedRow struct {
	runtime    string
	sessionID  string
	live       bool
	updatedAt  time.Time
	thread     string
	hasThreads bool
}

func (r ReachedRow) Runtime() string      { return r.runtime }
func (r ReachedRow) SessionID() string    { return r.sessionID }
func (r ReachedRow) Live() bool           { return r.live }
func (r ReachedRow) UpdatedAt() time.Time { return r.updatedAt }
func (r ReachedRow) Thread() string       { return r.thread }
func (r ReachedRow) HasThreads() bool     { return r.hasThreads }

// InputReport is one waiting command-input report decoded from a runtime.sessions row.
type InputReport struct {
	input   proto.CommandInput
	waitID  string
	binding string
}

type inputReportWire struct {
	proto.CommandInput
	WaitID string `json:"wait_id"`
}

func NewInputReport(input proto.CommandInput, waitID, binding string) InputReport {
	return InputReport{input: input, waitID: waitID, binding: binding}
}

func (r *InputReport) UnmarshalJSON(data []byte) error {
	var w inputReportWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	r.input = w.CommandInput
	r.waitID = w.WaitID
	return nil
}

func (r InputReport) Task() string { return r.input.Task }
func (r InputReport) WithBinding(proof string) InputReport {
	r.binding = proof
	return r
}
func (r InputReport) MarkMaskedIfNeeded() InputReport {
	r.input.Masked = r.input.Masked || proto.CommandPromptMasked(r.input.Prompt)
	return r
}

func helloCodexClaims(in []runtimewire.CodexClaim) []codexclaims.Claim {
	if len(in) == 0 {
		return nil
	}
	out := make([]codexclaims.Claim, len(in))
	for i, c := range in {
		out[i] = codexclaims.Claim{Home: c.Home, Endpoint: c.Endpoint}
	}
	return out
}
