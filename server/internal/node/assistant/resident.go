package assistant

import (
	"sync"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// Resident is what the connections of a resident node hand on to each other: the conversations' processes, which run on
// between two of them, what the last connection knew of their models and write policy, and the conversations a Stop ended
// before a connection had their records. A node that serves one connection has none (nil), and its processes end with it.
//
// Its lock comes after the Node's and before the Recoveries'. A process is taken out of kept only once it ends or cannot
// go on, never for the change of the connection.
type Resident struct {
	mu       sync.Mutex
	kept     *resident.Sessions[*Process]
	stopped  map[string]*Process
	holds    Holds
	last     map[string]weak.Pointer[Process] // Owner.last, between two connections
	policy   *execpolicy.Snapshot
	launches execpolicy.Launches

	router     *resident.Router[Connection] // the connection there is now, for every process
	recoveries *Recoveries
	warm       *WarmPool
}

func NewResident(recoveries *Recoveries, warm *WarmPool) *Resident {
	return &Resident{kept: resident.NewSessions[*Process](), router: resident.NewRouter[Connection](), recoveries: recoveries, warm: warm}
}

// Seat is one connection's place at the Resident: the connection, its own tables and its write policy.
type Seat struct {
	at     *Resident
	on     Connection
	owner  *Owner
	policy *execpolicy.PolicyStore
}

func NewSeat(at *Resident, on Connection, owner *Owner, policy *execpolicy.PolicyStore) Seat {
	return Seat{at: at, on: on, owner: owner, policy: policy}
}

// Connects has p say what it does to this connection, or to the one the resident node has by now.
func (s Seat) Connects(p *Process) {
	if s.at == nil {
		p.OnConnection(s.on, nil)
		return
	}
	p.OnConnection(s.on, s.at.router)
}

// RestoreRunner makes the restored conversation discoverable before the
// shutdown sweep may see its runner in the live process list.
func (s Seat) RestoreRunner(p *Process) {
	s.Publish(p)
	p.Lives()
}

// Publish has p found as its conversation's process, here and by the connections after this one. It does not when p ended
// meanwhile. On the connection first: an exit from then on looks for p here.
func (s Seat) Publish(p *Process) bool {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	s.Connects(p)
	if !s.owner.Install(p) {
		return false
	}
	if s.at != nil {
		s.keepLocked(p.ID(), p)
	}
	return true
}

// Keep has the connections after this one find p, which this one has already.
func (s Seat) Keep(p *Process) {
	if s.at == nil {
		return
	}
	id, _ := ExitSnapshot(p)
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	s.keepLocked(id, p)
}

func (s Seat) keepLocked(id string, p *Process) {
	if !p.Attributable() {
		if s.at.kept.Has(id, p) {
			s.at.leavesLocked(id, p, &s.at.launches)
			s.at.recoveries.DropOf(id, p)
		}
		return
	}
	s.at.kept.Set(id, p)
}

// Shows: text, which p wants shown as its conversation's live text ("" clears it), is p's to show. It is not while another
// process has the conversation, or had it after p; the last one of a conversation always clears what it showed. While the
// other one has shown nothing of its own yet, what is shown is still an earlier one's, and the clear of that goes out:
// nothing else would take a half-finished answer down.
func (s Seat) Shows(p *Process, text string) bool {
	id, _ := ExitSnapshot(p)
	holder := s.Holder(id)
	if holder == nil {
		return text == "" || !p.Outlived()
	}
	return holder == p || text == "" && !holder.HasShownText()
}

// Forget takes p from what the next connection finds: it ended, or another process takes its place (replaced), which goes
// on with the conversation's chain. p's conversation may be named at this moment.
func (s Seat) Forget(p *Process, replaced bool) {
	if s.at == nil || p == nil {
		return
	}
	id, _ := ExitSnapshot(p)
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	s.forgetLocked(id, p, replaced)
}

func (s Seat) forgetLocked(id string, p *Process, replaced bool) {
	if s.at == nil || !s.at.kept.Has(id, p) {
		return
	}
	s.at.leavesLocked(id, p, &s.at.launches)
	if !replaced {
		s.at.recoveries.DropOf(id, p)
	}
}

// leavesLocked: p is not conversation id's to go on with. launches keeps what it was started with, for its replacement.
func (r *Resident) leavesLocked(id string, p *Process, launches BoundaryLaunchKeeper) {
	if p.StoppingTasks() {
		r.stopLocked(id, p)
	}
	p.KeepLaunch(launches)
	r.kept.DeleteIf(id, p)
}

func (r *Resident) stopLocked(id string, p *Process) {
	if r.stopped == nil {
		r.stopped = map[string]*Process{}
	}
	r.stopped[id] = p
}

// Registered: p is its conversation's process, here or for the next connection. A warm spare and a retired one are not.
func (s Seat) Registered(p *Process) bool {
	id, _ := ExitSnapshot(p)
	return id != "" && s.Holder(id) == p
}

// Holder is the process that has conversation id now, nil for none. Once this connection handed its conversations over,
// it is the one the next connection has.
func (s Seat) Holder(id string) *Process {
	if p := s.owner.Session(id); p != nil || s.at == nil {
		return p
	}
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	p, _ := s.at.kept.Get(id)
	return p
}

// TakeStopped are the conversations a Stop ended before a connection had their records, each with the process it ended.
// One that another process has by now is left out.
func (s Seat) TakeStopped() map[string]*Process {
	if s.at == nil {
		return nil
	}
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	if s.owner.RecoveryClosed() {
		return nil
	}
	stopped := s.at.stopped
	s.at.stopped = nil
	for id, p := range stopped {
		if now := s.owner.Session(id); now != nil && now != p {
			delete(stopped, id)
		}
	}
	return stopped
}

// HandOver leaves this connection's conversations to the next one, and returns the processes that cannot go on for the
// caller to stop. What the policy allowed ends with the connection; what it is, and what each process was started with,
// goes on.
func (s Seat) HandOver() (stop []*Process) {
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	s.policy.Invalidate()
	snapshot := s.policy.Snapshot()
	s.at.policy = &snapshot
	s.at.launches.Merge(s.policy.Launches())
	for id, p := range s.owner.Drain() {
		if p.outlivesConnection() {
			s.at.kept.Ensure(id, p)
			continue
		}
		s.at.leavesLocked(id, p, &s.at.launches)
		s.at.recoveries.DropOf(id, p) // a replacement's chain stays
		stop = append(stop, p)
	}
	s.at.holds.Add(s.owner.LeaveHolds())
	// An already drained seat has no newer text generation to transfer.
	if last := s.owner.passLast(nil); last != nil {
		s.at.last = last
	}
	return stop
}

// HandOverConnection runs once, at the end of Serve. Reserve and the snapshot
// serialize under the resident lock. A Stop may remove the chain after that
// snapshot, but the handover must still queue behind it on the write lane.
func (s Seat) HandOverConnection(execution *sessionexec.Directory) {
	execution.Held().Wait()
	s.at.mu.Lock()
	recoveries := s.at.recoveries
	standing := recoveries.closeAndSnapshot(s.owner)
	s.at.mu.Unlock()
	for id := range standing {
		for done, _ := recoveries.Sending(id); done != nil; done, _ = recoveries.Sending(id) {
			<-done
		}
		execution.Writes().Take(id)()
	}
	for _, p := range s.HandOver() {
		p.Stop()
	}
}

func (p *Process) outlivesConnection() bool {
	switch p.start.Agent {
	case "claude", "codex", string(proto.DriverFamilyTraex):
		return p.Attributable() && !p.Stopped()
	}
	return false
}

// KeepLaunch has launches keep what p was started with, for the process that takes its place (nil p: nothing).
func (p *Process) KeepLaunch(launches BoundaryLaunchKeeper) {
	if p != nil {
		KeepLaunchBoundary(launches, p.ID(), p.start.Agent, p.start.WritePolicy)
	}
}

// Carried is a failed turn that came with a process taken over.
type Carried struct {
	p       *Process
	chain   *Recovery
	failure *Failure
	in      *Recoveries
}

// Resume looks at the failure now: the connection has the conversations' records.
func (c Carried) Resume() (p *Process, chain *Recovery, text string, kinds []string) {
	id, _ := ExitSnapshot(c.p)
	c.in.Resumes(id, c.chain)
	text, kinds = c.failure.Said()
	return c.p, c.chain, text, kinds
}

// adoptionOutput is the downstream delivery of adopted turns. Recovery policy
// and the ordering relative to loading records belong to the seat.
type adoptionOutput interface {
	Replay([]*Process)
	Retry(*Process, *Recovery, string, []string) bool
	Finish(*Process, *Recovery)
}

// ResumeAdopted runs once after the first load, even if the load failed. Do
// not retry against empty records or consume a carried failure a second time.
func (s Seat) ResumeAdopted(rows *record.Store, adopted []*Process, loaded bool, output adoptionOutput) {
	s.PersistAdoptedTasks(rows, adopted)
	output.Replay(adopted)
	for _, c := range s.owner.TakeCarried() {
		p, chain, text, kinds := c.Resume()
		if !loaded || !output.Retry(p, chain, text, kinds) {
			output.Finish(p, chain)
		}
	}
}

// TakeOver has this connection go on with every process that still runs. The one before has ended, or nobody was
// connected. The resident lock keeps an exit from detaching a process until
// the whole set has been rebound to this connection.
func (s Seat) TakeOver() (taken []*Process) {
	r := s.at
	r.mu.Lock()
	defer r.mu.Unlock()
	resident.BindIfCurrent(r.router, s.on) // a process this connection restored itself has bound it already
	if r.policy != nil {
		s.policy.Handover(*r.policy)
		r.policy = nil
	}
	s.owner.TakeHolds(r.holds)
	r.holds = Holds{}
	s.owner.passLast(r.last)
	r.last = nil
	var failed []Carried
	for id, p := range r.kept.Clone() {
		p.OnConnection(s.on, r.router)
		p.TakenOver()
		if !s.owner.Install(p) {
			r.leavesLocked(id, p, s.policy)
			r.recoveries.DropOf(id, p)
			continue
		}
		taken = append(taken, p)
		if chain, failure := r.recoveries.TakeOver(id, p); failure != nil {
			failed = append(failed, Carried{p: p, chain: chain, failure: failure, in: r.recoveries})
		}
	}
	s.policy.Adopt(&r.launches) // what a process of this node was started with goes over what the record says
	s.owner.mu.Lock()
	s.owner.carried = failed
	s.owner.mu.Unlock()
	return taken
}

// Park keeps a failure of p that came after this connection handed its conversations over. here is false when the next
// one has p by now: the failure is that one's to look at.
func (s Seat) Park(p *Process, expected *Recovery, f Failure, recoveries *Recoveries) (parked, here bool) {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	return s.parkLocked(p, expected, f, recoveries)
}

// Reserve chooses the only connection allowed to continue this failure.
// A closed connection can only park it until the next connection takes over.
// If the binding has changed the caller must submit it on that connection.
func (s Seat) Reserve(p *Process, expected *Recovery, f Failure, v assistantrecovery.Verdict) (attempt *Attempt, held, here bool) {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	recoveries := s.owner.Recoveries()
	if s.owner.RecoveryClosed() {
		held, here = s.parkLocked(p, expected, f, recoveries)
		return nil, held, here
	}
	attempt, held = recoveries.Next(s.owner, p, expected, f, v)
	return attempt, held, true
}

func (s Seat) parkLocked(p *Process, expected *Recovery, f Failure, recoveries *Recoveries) (parked, here bool) {
	carried := s.at != nil && s.at.kept.Has(p.ID(), p)
	if on := p.Connection(); on != nil && on != s.on {
		return false, false
	}
	return recoveries.Park(s.owner, p, expected, f, carried), true
}

// EndEffects is what the end of the node process changes outside the processes.
type EndEffects interface {
	// HandOff gives the next node process those of procs it can go on with, and returns the others.
	HandOff(procs []*Process) []*Process
	RestartRecord
}

// RestartRecord notes that conversation id was at work as its node process ended.
type RestartRecord interface {
	Interrupted(p *Process, id string)
}

// StopForRestart ends p because its node process goes away. Only the first Stop of a process that works for a conversation
// leaves a record of it: one that was let go, and a warm spare, never do.
func (p *Process) StopForRestart(record RestartRecord) {
	if !p.BeginStop(true) {
		return
	}
	if id, busy := ExitSnapshot(p); busy && id != "" && p.Attributable() {
		record.Interrupted(p, id)
	}
	p.SignalStop()
}

// End ends what is kept: the resident node itself ends. It returns how many still ran killWait after they were killed.
// What the next node process goes on with is let go of before the pool closes: closing its cache would stop its runner.
func (r *Resident) End(effects EndEffects, grace, killWait time.Duration) (left int) {
	r.mu.Lock()
	kept := r.kept.Drain()
	r.mu.Unlock()
	procs := make([]*Process, 0, len(kept))
	for _, p := range kept {
		procs = append(procs, p)
	}
	procs = effects.HandOff(procs)
	for _, p := range procs {
		p.StopForRestart(effects)
	}
	r.warm.Close()
	return StopAndWait(procs, grace, killWait)
}

// DetachReaped forgets both names and the spare slot before process cleanup.
// An exit that raced adoption must finish on the connection that took it.
func (s Seat) DetachReaped(p *Process) (spare bool, chain *Recovery, here bool) {
	id, _ := ExitSnapshot(p)
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
		if on := p.Connection(); on != nil && on != s.on {
			return false, nil, false
		}
		if s.at.kept.Has(id, p) {
			s.at.leavesLocked(id, p, &s.at.launches)
			s.at.recoveries.DropOf(id, p)
		}
	}
	o := s.owner
	rs := o.Recoveries()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare == p {
		o.spare = nil
		spare = true
	}
	if o.leaveAllLocked(id, p) {
		p.KeepLaunch(s.policy)
		// A retry recycling a tripped cache proxy already owns this turn.
		if !p.Stopped() || !p.CacheWarmTripped() {
			chain = rs.byID[id]
		}
	}
	return spare, chain, true
}

// A retry pins the observed process. An explicit close clears its tasks
// instead of keeping the last inventory for a later connection.
type retirement struct {
	expected      *Process
	unlessTurning bool
	forClose      bool
}

// StopBound discards a failed send only if this connection still has the exact process.
func (s Seat) StopBound(p *Process) {
	if p == nil {
		return
	}
	id, _ := ExitSnapshot(p)
	if taken, _, _ := s.take(id, retirement{expected: p}); taken != nil {
		taken.Stop()
	}
}

// Take retires the current runner, including its provisional key and resident entry.
func (s Seat) Take(id string) *Process {
	p, _, _ := s.take(id, retirement{})
	return p
}

// TakeUnlessTurning checks the optional prior observation and the turn under
// the same locks as retirement. The retry may not take a replacement.
func (s Seat) TakeUnlessTurning(id string, expected *Process) (*Process, bool) {
	p, busy, _ := s.take(id, retirement{expected: expected, unlessTurning: true})
	return p, busy
}

func (s Seat) take(id string, why retirement) (p *Process, busy, here bool) {
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	o := s.owner
	o.mu.Lock()
	p = o.bySession[id]
	if p == nil && why.forClose && s.at != nil {
		p, _ = s.at.kept.Get(id)
	}
	if p == nil || why.expected != nil && p != why.expected {
		o.mu.Unlock()
		return nil, false, true
	}
	if on := p.Connection(); on != nil && on != s.on {
		o.mu.Unlock()
		return nil, false, false
	}
	p.mu.Lock()
	if why.unlessTurning && p.Alive() && p.busy {
		p.mu.Unlock()
		o.mu.Unlock()
		return nil, true, true
	}
	s.retireLocked(p, why)
	p.mu.Unlock()
	o.mu.Unlock()
	s.forgetLocked(id, p, false)
	return p, false, true
}

// retireLocked preserves the launch policy before dropping either lookup key.
// Hold the owner and process locks. Forget the resident entry after releasing both.
func (s Seat) retireLocked(p *Process, why retirement) {
	p.KeepLaunch(s.policy)
	// Explicit close clears the inventory and advances its revision together.
	// Disconnect invalidates pending replies but retains tasks for recovery.
	if p.cx != nil && !why.forClose {
		p.invalidateUpdateTasksLocked()
	}
	s.owner.takeLocked(p)
}

// CancelRecovery releases the busy flag of a pending automatic retry, including
// between connections. A delivered turn retains its own busy flag.
func (s Seat) CancelRecovery(id string) {
	if id == "" {
		return
	}
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	p := s.owner.Session(id)
	if p == nil && s.at != nil {
		p, _ = s.at.kept.Get(id)
	}
	s.owner.Recoveries().Cancel(id, p)
}

// ReapConnection runs when the connection's reaper exits. A resident loses
// only its spare here. Serve hands its conversations over after the rest of
// the connection drains. Standalone shutdown also waits for retired runners.
func (s Seat) ReapConnection(execution *sessionexec.Directory, records RestartRecord, grace, killWait time.Duration) int {
	if s.at != nil {
		if spare := s.owner.TakeSpare(); spare != nil {
			spare.Stop()
		}
		return 0
	}
	s.owner.WarmPool().Close()
	active := s.owner.Active()
	spare := s.owner.TakeSpare()

	seen := map[*Process]bool{}
	var procs []*Process
	add := func(p *Process) {
		if p != nil && !seen[p] {
			seen[p] = true
			procs = append(procs, p)
		}
	}
	for id := range active {
		s.CancelRecovery(id)
		if p := s.Take(id); p != nil {
			p.StopForRestart(records)
			add(p)
		}
	}
	add(spare)
	EachLive(func(p *Process) bool {
		if p.Connection() == s.on {
			add(p)
		}
		return true
	})
	left := StopAndWait(procs, grace, killWait)
	execution.Held().Wait()
	return left
}

// TakeForClose also handles a stop between connections. If here is false,
// retry on the connection that took over. Otherwise the caller clears the
// inventory of the returned process before stopping it.
func (s Seat) TakeForClose(id string) (p *Process, here bool) {
	p, _, here = s.take(id, retirement{forClose: true})
	return p, here
}

// CacheWarmExit rechecks that p still owns id and asks whether its cache proxy is safe to recycle. A false current
// result means the conversation already names another process; the caller can treat the stale p as gone.
func (o *Owner) CacheWarmExit(id string, p *Process, subagentRunning bool) (current, recycle bool, failure, kind string) {
	o.mu.Lock()
	current = o.bySession[id] == p
	o.mu.Unlock()
	if !current {
		return false, false, "", ""
	}
	recycle, failure, kind = p.RecyclesNow(subagentRunning)
	return true, recycle, failure, kind
}
