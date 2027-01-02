package assistant

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// SpareMaxAge is how long a process kept warm may be adopted, and is kept: what it loaded at its start (CLAUDE.md,
// memory, tools) may have changed since. A new one is warmed once it is half as old.
const SpareMaxAge = 10 * time.Minute

// Owner has the assistant processes of one connection: the conversations' index, the provisional keys a process has
// before its thread is named, the warm spare, and what it knows of their models (Holds). The zero Owner has none.
//
// mu serializes a lookup or change together with the process state that
// authorizes it. The session life queue serializes replacement and retirement.
// The idle-commit callback only edits the in-memory record.
type Owner struct {
	profileSeedMu sync.Mutex // serializes first starts without holding the process index lock

	mu        sync.Mutex
	bySession map[string]*Process
	byKey     map[string]*Process
	spare     *Process
	holds     Holds
	marks     map[string]*proto.ModelRecovery  // nil for a mark that was ended; no entry: only the record can say
	recording sync.Mutex                       // RecordMark; taken before mu
	last      map[string]weak.Pointer[Process] // the process that had each conversation last, also after it left

	roundForks map[string]string // native supervision branch to logical conversation

	carried        []Carried // failed turns delivered while the previous connection handed its processes over
	exitErrors     map[string]ExitError
	recoveryClosed bool

	// usageRetries bounds usage-repair resends from this connection.
	usageRetries UsageRetries
	// external contains only this connection's pending external-adapter initializations.
	external startflow.ExternalStarts

	resident        atomic.Pointer[Resident]
	recoveriesOnce  sync.Once
	localRecoveries *Recoveries
	warmOnce        sync.Once
	localWarm       *WarmPool

	connectionState
	stops stoploss.NodeState
}

// StopLoss returns this connection's authoritative stop-loss gate and evaluator.
func (o *Owner) StopLoss() *stoploss.NodeState { return &o.stops }

// JoinResident binds the process-long handover owner before this connection starts serving.
func (o *Owner) JoinResident(resident *Resident) { o.resident.Store(resident) }

// Resident is the process-long handover owner, or nil for a standalone connection.
func (o *Owner) Resident() *Resident { return o.resident.Load() }

// WarmPool returns the resident-shared prompt cache pool, or this standalone
// connection's single pool.
func (o *Owner) WarmPool() *WarmPool {
	if resident := o.Resident(); resident != nil {
		return resident.warm
	}
	o.warmOnce.Do(func() { o.localWarm = NewWarmPool() })
	return o.localWarm
}

// Recoveries returns the resident node's shared chains, or this generation's private table.
// It does not take o.mu: detachment calls it while that lock is held.
func (o *Owner) Recoveries() *Recoveries {
	if resident := o.Resident(); resident != nil {
		return resident.recoveries
	}
	o.recoveriesOnce.Do(func() { o.localRecoveries = NewRecoveries() })
	return o.localRecoveries
}

// CloseRecovery stops this connection generation from beginning another recovery. The shared table remains available
// to the next connection, which owns the decision after adoption.
func (o *Owner) CloseRecovery() {
	o.mu.Lock()
	o.recoveryClosed = true
	o.mu.Unlock()
}

// RecoveryClosed says whether this connection generation has ended its recovery work.
func (o *Owner) RecoveryClosed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.recoveryClosed
}

// TakeCarried removes the failures taken over by this connection, once its records have loaded.
func (o *Owner) TakeCarried() []Carried {
	o.mu.Lock()
	defer o.mu.Unlock()
	carried := o.carried
	o.carried = nil
	return carried
}

// Register has p found by conversation id and by its provisional key; "" leaves that name out.
func (o *Owner) Register(id, key string, p *Process) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.registerLocked(id, key, p)
}

func (o *Owner) registerLocked(id, key string, p *Process) {
	if id != "" {
		if o.bySession == nil {
			o.bySession = map[string]*Process{}
		}
		if old := o.bySession[id]; old != nil && old != p {
			old.retireQueue()
		}
		o.bySession[id] = p
		if before := o.last[id].Value(); before != nil && before != p {
			before.outlived.Store(true)
		}
		if o.last == nil {
			o.last = map[string]weak.Pointer[Process]{}
		}
		o.last[id] = weak.Make(p)
	}
	if key != "" {
		if o.byKey == nil {
			o.byKey = map[string]*Process{}
		}
		o.byKey[key] = p
	}
}

// Install has p found by its conversation and its app-server's provisional key. It does not when p was asked to end or its
// Wait returned, since its exit may have looked for it here already; a name p has here goes then too. p is looked at and
// registered under both locks, so its conversation is not named in between, and an exit that comes later finds it.
func (o *Owner) Install(p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Stopped() || !p.Attributable() {
		o.leaveAllLocked(p.ID(), p)
		return false
	}
	key := ""
	if p.cx != nil {
		key = p.cx.key
	}
	o.registerLocked(p.ID(), key, p)
	return true
}

// passLast has o go on from last, and returns what it knew itself.
func (o *Owner) passLast(last map[string]weak.Pointer[Process]) map[string]weak.Pointer[Process] {
	o.mu.Lock()
	defer o.mu.Unlock()
	was := o.last
	o.last = last
	return was
}

// StaysAfterRewind keeps p as conversation id's process when it did not end in time for a rewind. It does not when
// another one has the conversation, or when p's Wait returned meanwhile. Exit removal and this identity check use mu.
func (o *Owner) StaysAfterRewind(id string, p *Process) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, taken := o.bySession[id]; !taken && p.Attributable() {
		o.registerLocked(id, "", p)
	}
}

// Forget removes only the exiting generation, and says whether it had the conversation. The two names can be reassigned
// independently when a new process resumes the same session.
func (o *Owner) Forget(id, key string, p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if key != "" && o.byKey[key] == p {
		delete(o.byKey, key)
	}
	return o.leaveLocked(id, p)
}

// ForgetProc removes p by identity from the session index and from every provisional key bound to exactly p, so a discard
// that holds the process but not its key cannot leave a stale entry. A same-id replacement survives. It reports whether
// the session index held p.
func (o *Owner) ForgetProc(id string, p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leaveAllLocked(id, p)
}

func (o *Owner) leaveAllLocked(id string, p *Process) bool {
	maps.DeleteFunc(o.byKey, func(_ string, current *Process) bool { return current == p })
	return o.leaveLocked(id, p)
}

func (o *Owner) leaveLocked(id string, p *Process) bool {
	if current, ok := o.bySession[id]; !ok || current != p {
		return false
	}
	p.retireQueue()
	delete(o.bySession, id)
	return true
}

// Drain hands every conversation's process over and drops all provisional keys. The spare stays.
func (o *Owner) Drain() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	active := o.bySession
	for _, p := range active {
		p.retireQueue()
	}
	o.bySession, o.byKey = nil, nil
	return active
}

// TakeStaleSpare takes the warm spare when it has outlived SpareMaxAge; nil when there is none or it is still fresh.
func (o *Owner) TakeStaleSpare(now time.Time) *Process {
	o.mu.Lock()
	s := o.spare
	o.mu.Unlock()
	if s == nil || now.Sub(s.StartedWith().Born) <= SpareMaxAge {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare != s {
		return nil
	}
	o.spare = nil
	return s
}

// Session is conversation id's own process, nil for none.
func (o *Owner) Session(id string) *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bySession[id]
}

// Provisional is the process under a provisional key, nil for none.
func (o *Owner) Provisional(key string) *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.byKey[key]
}

// NativeCodexGateEligible reports whether p is a live, non-guest, non-visitor,
// non-router, non-inbox native Codex assistant process.
func (p *Process) NativeCodexGateEligible() bool {
	if p == nil || p.NativeCodex() == nil || p.Stopped() || !p.Attributable() {
		return false
	}
	started := p.StartedWith()
	_, _, model, origin := p.StartedAs()
	return !started.Guest && !started.Visitor && started.Origin != modelswitch.OriginInbox && origin != modelswitch.OriginInbox && !model.IsRouter()
}

// NativeCodexGate returns the live, non-guest, non-visitor, non-router,
// non-inbox native Codex assistant process for id, or nil. allowProvisional
// allows startup discovery while p is only indexed under its provisional key
// (both before and after Named(id), prior to formal session registration).
func (o *Owner) NativeCodexGate(id string, allowProvisional bool) *Process {
	if o == nil || id == "" {
		return nil
	}
	p := o.lookupNativeCodex(id, allowProvisional)
	if !p.NativeCodexGateEligible() {
		return nil
	}
	return p
}

func (o *Owner) lookupNativeCodex(id string, allowProvisional bool) *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.bySession[id]; p != nil {
		return p
	}
	if !allowProvisional {
		return nil
	}
	if p := o.byKey[id]; p != nil {
		return p
	}
	for _, p := range o.byKey {
		if p != nil && p.NativeCodex() != nil && !p.Stopped() && p.Attributable() && string(p.Identity().ID) == id {
			return p
		}
	}
	return nil
}

// NativeCodexCwd returns the launch working directory of a live native Codex
// assistant eligible for gate tools, or "" if none exists.
func (o *Owner) NativeCodexCwd(id string) string {
	if p := o.NativeCodexGate(id, false); p != nil {
		return p.StartedWith().Cwd
	}
	return ""
}

// Has: conversation id has a process here, running or not.
func (o *Owner) Has(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.bySession[id]
	return ok
}

func (o *Owner) Count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.bySession)
}

// Active is the conversations' processes at this moment, by conversation: the caller's own map.
func (o *Owner) Active() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.bySession)
}

// Keys is the processes under a provisional key at this moment, by key: the caller's own map.
func (o *Owner) Keys() map[string]*Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.byKey)
}

// Spare is the process kept warm for the next conversation, nil for none.
func (o *Owner) Spare() *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.spare
}

// KeepSpare keeps p warm for the next conversation. It does not when another one is kept already, or when p exited
// meanwhile: its exit has looked for it here before it came.
func (o *Owner) KeepSpare(p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare != nil || !p.Attributable() {
		return false
	}
	o.spare = p
	return true
}

// TakeSpare takes the warm process out.
func (o *Owner) TakeSpare() *Process {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := o.spare
	o.spare = nil
	return p
}

func identityOf(p *Process, key string) (agentexec.ProcessIdentity, bool) {
	if p == nil {
		return agentexec.ProcessIdentity{}, false
	}
	idn := p.Identity()
	idn.Key = key
	return idn, true
}

// Current is conversation id's own process: provisional keys and the warm spare do not count.
func (o *Owner) Current(id string) (Ref, bool) {
	p := o.Session(id)
	return Ref{p}, p != nil
}

// Local finds the process for a conversation, a provisional key, or the id of the warm spare, in that order.
func (o *Owner) Local(key string) (agentexec.ProcessIdentity, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.bySession[key]; p != nil {
		return identityOf(p, "")
	}
	if p := o.byKey[key]; p != nil {
		return identityOf(p, key)
	}
	if idn, ok := identityOf(o.spare, ""); ok && string(idn.ID) == key {
		return idn, true
	}
	return agentexec.ProcessIdentity{}, false
}

// Status is how conversation id's process stands.
func (o *Owner) Status(id string) agentexec.ProcessStatus {
	p := o.Session(id)
	if p == nil {
		return agentexec.ProcessStatus{}
	}
	st := agentexec.ProcessStatus{Registered: true, Alive: p.Alive(), Ready: p.HasStarted(), Agent: p.start.Agent}
	if st.Alive {
		st.Busy = p.Turning()
		st.Mode, st.ModeNote = p.ExecutionMode()
	}
	return st
}

// Read is the identity of the process ref names, even after it left the index.
func (o *Owner) Read(ref Ref) (agentexec.ProcessIdentity, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := ""
	for k, p := range o.byKey {
		if p == ref.p {
			key = k
			break
		}
	}
	return identityOf(ref.p, key)
}

// ProvisionalIdentity is one keyed process read in the same table snapshot as its identity.
type ProvisionalIdentity struct {
	identity agentexec.ProcessIdentity
	ref      Ref
}

// Identity is the process identity read in that snapshot.
func (p ProvisionalIdentity) Identity() agentexec.ProcessIdentity { return p.identity }

// Ref names the process generation from that snapshot.
func (p ProvisionalIdentity) Ref() Ref { return p.ref }

// ProvisionalIdentities are the processes under a provisional key, each with its generation ref from the same lock.
func (o *Owner) ProvisionalIdentities() []ProvisionalIdentity {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := []ProvisionalIdentity{}
	for key, p := range o.byKey {
		if idn, ok := identityOf(p, key); ok {
			out = append(out, ProvisionalIdentity{identity: idn, ref: Ref{p}})
		}
	}
	return out
}

// PIDRoots are the process ids that name one of the tables' processes now, by conversation, provisional key and as the
// warm spare.
func (o *Owner) PIDRoots() []agentexec.PIDRoot {
	o.mu.Lock()
	defer o.mu.Unlock()
	roots := []agentexec.PIDRoot{}
	add := func(session, key string, p *Process) {
		if p == nil || p.PID() == 0 || !p.Attributable() {
			return
		}
		idn := p.Identity() // the id of a new Codex conversation is still to be named
		root := agentexec.PIDRoot{PID: idn.PID, Session: session, ID: idn.ID, Key: key, Start: idn.PIDStart, Cwd: idn.Cwd}
		if p.cx != nil {
			root.CXKey, root.Visitor = p.cx.key, p.cx.visitorID
		}
		roots = append(roots, root)
	}
	for id, p := range o.bySession {
		add(id, "", p)
	}
	for key, p := range o.byKey {
		add("", key, p)
	}
	add("", "", o.spare)
	return roots
}

// all is the three tables at one moment.
func (o *Owner) all() (active, keys map[string]*Process, spare *Process) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.bySession), maps.Clone(o.byKey), o.spare
}

// UpdateSet are the processes an update would end: the tables', and every live one of another connection. One that is
// only being cleaned up after its exit does not count. The digest tells one membership from another across a read.
func (o *Owner) UpdateSet() ([]Ref, string) {
	active, provisional, spare := o.all()
	set := map[*Process]bool{spare: true}
	for _, p := range active {
		set[p] = true
	}
	for _, p := range provisional {
		set[p] = true
	}
	EachLive(func(p *Process) bool {
		set[p] = set[p] || p.Alive()
		return true
	})
	out, keys := []Ref{}, []string{}
	for p, counts := range set {
		if p == nil || !counts {
			continue
		}
		out = append(out, Ref{p})
		keys = append(keys, fmt.Sprintf("%p:%d:%t:%p", p, p.PID(), p.Alive(), p.Connection()))
	}
	slices.Sort(keys)
	slices.SortFunc(out, func(a, b Ref) int { return strings.Compare(fmt.Sprintf("%p", a.p), fmt.Sprintf("%p", b.p)) })
	return out, doctor.UpdateDigest(keys)
}

// ResolveKey turns the key a Codex conversation's MCP server was started with into its session id (the
// thread id, known only after thread/start). Anything else is returned as it is.
func (o *Owner) ResolveKey(id string) string {
	if !strings.HasPrefix(id, "proc-") {
		return id
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if p := o.byKey[id]; p != nil {
		if p.Codex() != nil && p.Codex().StartedWith().VisitorID != "" {
			return string(p.Codex().StartedWith().VisitorID)
		}
		if named, _ := ExitSnapshot(p); named != "" {
			return named
		}
	}
	return id
}
