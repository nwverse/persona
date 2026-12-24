package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyIdleCompactMaxConcurrent bounds how many automatic idle compactions can run concurrently across a node
// so a cold start or periodic sweep does not spawn an unbounded storm of Antigravity ACP workers at once.
var agyIdleCompactMaxConcurrent = 2

func (n *Node) tryAcquireAgyIdleSlot() bool {
	max := agyIdleCompactMaxConcurrent
	if max <= 0 {
		max = 1
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleInFlight >= max {
		return false
	}
	n.agyIdleInFlight++
	return true
}

func (n *Node) releaseAgyIdleSlot() {
	n.agyIdleMu.Lock()
	if n.agyIdleInFlight > 0 {
		n.agyIdleInFlight--
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) agyNow() time.Time {
	n.agyIdleMu.Lock()
	clock := n.agyIdleClock
	n.agyIdleMu.Unlock()
	if clock != nil {
		return clock()
	}
	return time.Now()
}

type agyIdleUncompactableState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleCompactedState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleState struct {
	host               *runtimeConn
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	explicit           bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int // failed attempts in a row, for agy.RetryDelay
	uncompactable      bool
	uncompactableRowAt time.Time
}

type agyIdleAttempt struct {
	quota             compactbeforeinput.AgyQuotaPermit
	token             uint64
	previousAttempted bool
	previousAt        time.Time
	previousWarm      bool
}

type agyIdlePruneCandidate struct {
	id    string
	host  *runtimeConn
	state *agyIdleState
	gen   uint64
}

func runtimeConnClosed(h *runtimeConn) bool {
	if h == nil || h.peer == nil {
		return false
	}
	return agy.IdleHostClosed(idleCompactHostOf(h))
}

func (b *runtimeRegistry) hasUnlistedAgyRuntime(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if runtimeConnClosed(h) {
			continue
		}
		h.mu.Lock()
		agent := h.hello.Agent
		if agent == "" {
			agent = h.hello.Runtime
		}
		pending := h.ready && agent == agyAgent && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

type agyRuntimeSnapshot struct {
	host *runtimeConn
	row  proto.Session
}

// idleCompactHost adapts the root's concrete runtime connection to the agy
// library's narrow host port.
type idleCompactHost struct {
	h *runtimeConn
}

func idleCompactHostOf(h *runtimeConn) agy.IdleHost {
	if h == nil {
		return nil
	}
	return idleCompactHost{h: h}
}

func idleCompactConn(h agy.IdleHost) *runtimeConn {
	if a, ok := h.(idleCompactHost); ok {
		return a.h
	}
	return nil
}

func (x idleCompactHost) Agent() string { return x.h.agent() }

func (x idleCompactHost) ID() string { return x.h.id() }

func (x idleCompactHost) Row(id string) (proto.Session, bool) { return x.h.row(id) }

func (x idleCompactHost) HelloLauncher() string { return x.h.helloLauncher() }

func (x idleCompactHost) CloseGenOf(id string) uint64 { return x.h.closeGenOf(id) }

func (x idleCompactHost) Closed() bool {
	if x.h == nil || x.h.peer == nil {
		return false
	}
	select {
	case <-x.h.peer.Done():
		return true
	default:
		return false
	}
}

func (x idleCompactHost) Ready() bool { return x.h != nil && x.h.peer != nil }

type idleCompactCompaction struct {
	c *runtimeCompaction
}

func (x idleCompactCompaction) Done() <-chan struct{}       { return x.c.done }
func (x idleCompactCompaction) Checkpoint() <-chan struct{} { return x.c.checkpoint }
func (x idleCompactCompaction) Result() error               { return x.c.result() }
func (x idleCompactCompaction) Generation() string          { return x.c.generation }

type idleCompactActive struct {
	c *runtimeCompaction
}

func (x idleCompactActive) Silent() bool                { return x.c.silent }
func (x idleCompactActive) Checkpoint() <-chan struct{} { return x.c.checkpoint }
func (x idleCompactActive) Done() <-chan struct{}       { return x.c.done }

func (s *agyIdleState) idleRecord() agy.IdleState {
	return agy.IdleState{
		Gen:                s.gen,
		AttemptToken:       s.attemptToken,
		WarmAttempt:        s.warmAttempt,
		Explicit:           s.explicit,
		SafeIdleSince:      s.safeIdleSince,
		WarmIdleSince:      s.warmIdleSince,
		LastRowTime:        s.lastRowTime,
		LastTokens:         s.lastTokens,
		Attempted:          s.attempted,
		CompactedRowAt:     s.compactedRowAt,
		LastAttempt:        s.lastAttempt,
		Failures:           s.failures,
		Uncompactable:      s.uncompactable,
		UncompactableRowAt: s.uncompactableRowAt,
	}
}

func (s *agyIdleState) applyIdleRecord(v agy.IdleState) {
	s.gen = v.Gen
	s.attemptToken = v.AttemptToken
	s.warmAttempt = v.WarmAttempt
	s.explicit = v.Explicit
	s.safeIdleSince = v.SafeIdleSince
	s.warmIdleSince = v.WarmIdleSince
	s.lastRowTime = v.LastRowTime
	s.lastTokens = v.LastTokens
	s.attempted = v.Attempted
	s.compactedRowAt = v.CompactedRowAt
	s.lastAttempt = v.LastAttempt
	s.failures = v.Failures
	s.uncompactable = v.Uncompactable
	s.uncompactableRowAt = v.UncompactableRowAt
}

func (a agyIdleAttempt) idleRecord() agy.IdleAttempt {
	return agy.IdleAttempt{
		Token:             a.token,
		PreviousAttempted: a.previousAttempted,
		PreviousAt:        a.previousAt,
		PreviousWarm:      a.previousWarm,
		Ref:               a,
	}
}

func idleAttemptFromRecord(v agy.IdleAttempt) agyIdleAttempt {
	if a, ok := v.Ref.(agyIdleAttempt); ok {
		return a
	}
	return agyIdleAttempt{
		token:             v.Token,
		previousAttempted: v.PreviousAttempted,
		previousAt:        v.PreviousAt,
		previousWarm:      v.PreviousWarm,
	}
}

func (m agyIdleMatch) idleRecord() agy.IdleMatch {
	return agy.IdleMatch{
		Explicit:  m.explicit,
		Scope:     m.scope,
		IdleFor:   m.idleFor,
		Threshold: m.threshold,
		Warm:      m.warm,
	}
}

func idleMatchFromRecord(m agy.IdleMatch) agyIdleMatch {
	return agyIdleMatch{
		explicit:  m.Explicit,
		scope:     m.Scope,
		idleFor:   m.IdleFor,
		threshold: m.Threshold,
		warm:      m.Warm,
	}
}

// idleCompactDeps binds the node-local helpers and state reads the agy idle
// compaction cores need. The root keeps every mutex, map and gate.
func (n *Node) idleCompactDeps() agy.IdleCompactDeps {
	return agy.IdleCompactDeps{
		AgentName: agyAgent,
		Now:       n.agyNow,
		Policy:    n.agyIdleCompactionPolicy,
		Limits: func(p assistantwire.AgyIdleCompaction, id string, assistant bool) agy.IdleThresholds {
			return n.agyIdleLimits(p, id, assistant)
		},
		ResolveAssistant:   n.agyIdleAssistant,
		IsAssistantSession: n.isAssistantSession,
		StatePresent:       func() bool { return n.state != nil },
		SessionRole: func(id string) (bool, bool, bool, bool) {
			if n.state == nil {
				return false, false, false, false
			}
			st, ok := n.state.get(id)
			if !ok {
				return false, false, false, false
			}
			return st.RuntimeAssistant, st.TaskExecution, st.IsMain, true
		},
		StateExists: func(id string) bool {
			if n.state == nil {
				return false
			}
			_, ok := n.state.get(id)
			return ok
		},
		IsKept: n.isKeptSession,
		Backstop: func(p assistantwire.AgyIdleCompaction, assistant, mainLead bool) bool {
			return compactbeforeinput.MainLeadsOnlyIdleBackstop(p.AssistantMainLeadsOnly, assistant, mainLead)
		},

		OwnerOf: func(id string, h agy.IdleHost) bool {
			if n.runtimes == nil {
				return true
			}
			return n.runtimes.ownerOf(id) == idleCompactConn(h)
		},
		OwnerPresent: func(id string) bool {
			return n.runtimes != nil && n.runtimes.ownerOf(id) != nil
		},
		HostUnlisted: func(h agy.IdleHost) bool {
			rh := idleCompactConn(h)
			return rh != nil && n.runtimes != nil && n.runtimes.hasUnlistedAgyRuntime(rh.id())
		},
		RuntimeCompacting: func(id string) bool {
			return n.runtimes != nil && n.runtimes.compacting(id)
		},
		RuntimeWasStarted: func(id string) bool {
			return n.runtimes != nil && n.runtimes.wasStarted(id)
		},
		RuntimesPresent: func() bool { return n.runtimes != nil },
		RuntimeSnapshots: func() []agy.IdleRuntimeSnapshot {
			snaps := n.runtimes.agySnapshots()
			out := make([]agy.IdleRuntimeSnapshot, len(snaps))
			for i, snap := range snaps {
				out[i] = agy.IdleRuntimeSnapshot{Host: idleCompactHostOf(snap.host), Session: snap.row}
			}
			return out
		},
		ActiveCompaction: func(id string) agy.IdleActiveCompaction {
			c := n.runtimes.activeCompaction(id)
			if c == nil {
				return nil
			}
			return idleCompactActive{c: c}
		},
		OwnsLiveAtGen: func(h agy.IdleHost, id string, gen uint64) bool {
			return n.runtimes != nil && n.runtimes.ownsLiveAtGen(idleCompactConn(h), id, gen)
		},
		StartCompaction: func(ctx context.Context, h agy.IdleHost, id string, assistant, silent, onlyRunning bool) (agy.IdleCompaction, error) {
			c, err := n.startRuntimeCompactionLocked(ctx, idleCompactConn(h), id, assistant, silent, onlyRunning)
			if err != nil {
				return nil, err
			}
			return idleCompactCompaction{c: c}, nil
		},
		QuotaFlush: func() { n.agyQuota.Flush() },

		ReloadPreparing: func() bool { return n.reload.Preparing() },
		RecordsLoaded:   n.recordsLoaded,
		RevokedGuestKind: func(id string) (string, bool) {
			if n.state == nil {
				return "", false
			}
			return n.state.revokedGuestKind(id)
		},
		HasGuestRoomID: func(id string) bool {
			if n.state == nil {
				return false
			}
			_, ok := n.state.hasGuestRoomID(id)
			return ok
		},
		GuestState: func(id string) (agy.IdleGuestState, bool) {
			if n.state == nil {
				return agy.IdleGuestState{}, false
			}
			st, ok := n.state.get(id)
			if !ok {
				return agy.IdleGuestState{}, false
			}
			return agy.IdleGuestState{
				SegmentRetired:     st.SegmentRetired,
				Tasks:              len(st.Tasks),
				IsSubagent:         st.IsSubagent,
				GuestPresent:       st.Guest != nil,
				GuestKind:          st.GuestKind,
				GuestRoomID:        st.GuestRoomID,
				RevokedGuestRoomID: st.RevokedGuestRoomID,
			}, true
		},
		GuestInfoFast: func(id, cwd string) bool {
			isGuest, _, _, _, _ := n.guestSessionInfoFast(id, cwd)
			return isGuest
		},
		OpenInHeld: func(id string) bool {
			_, _, held := n.agyOpenIn(id)
			return held
		},
		SwarmWorks:            n.agySwarmWorks,
		ActiveAsk:             func(id string) bool { return n.activeAskTable().Active(id) },
		HasPendingInteraction: n.hasPendingInteraction,
		GuestMeetingKind:      guestMeeting,
		RoomRecordErr:         errRoomRecord,
		GuestAgentErr:         errGuestAgent,

		QuotaReady: n.agyQuota.Ready,
		MaxIdleAge: compactbeforeinput.AgyMaxIdleAge,
		HardLimit:  n.agyHardLimit,
		Scope: func(h agy.IdleHost, row proto.Session) string {
			rh := idleCompactConn(h)
			return agy.IdleQuotaScope(row.Launcher, rh.helloLauncher(), rh.id(), agyAgent, runtimeQuotaScope)
		},

		UpdateState: func(h agy.IdleHost, row proto.Session, safe bool, limits agy.IdleThresholds, now time.Time) (time.Time, bool) {
			return n.updateAgyIdleState(idleCompactConn(h), row, safe, limits, now)
		},
		SessionSafe: func(h agy.IdleHost, row proto.Session, checkGuestCwd bool) bool {
			return n.agySessionSafeIdleCheck(idleCompactConn(h), row, checkGuestCwd)
		},
		StateStatus: func(id string) (agy.IdleStateStatus, bool) {
			n.agyIdleMu.Lock()
			defer n.agyIdleMu.Unlock()
			st := n.agyIdleSessions[id]
			if st == nil {
				return agy.IdleStateStatus{}, false
			}
			return agy.IdleStateStatus{
				Attempted:     st.attempted,
				Uncompactable: st.uncompactable,
				LastAttempt:   st.lastAttempt,
				Failures:      st.failures,
			}, true
		},
		StateWarm: func(id string) bool {
			n.agyIdleMu.Lock()
			defer n.agyIdleMu.Unlock()
			st := n.agyIdleSessions[id]
			return st != nil && st.attemptToken != 0 && st.warmAttempt
		},

		AcquireSlot: n.tryAcquireAgyIdleSlot,
		ReleaseSlot: n.releaseAgyIdleSlot,
		BeginAttempt: func(h agy.IdleHost, id string, now time.Time, match agy.IdleMatch) (agy.IdleAttempt, bool) {
			attempt, ok := n.beginAgyIdleAttempt(idleCompactConn(h), id, now, idleMatchFromRecord(match))
			return attempt.idleRecord(), ok
		},
		CompleteAttempt: func(h agy.IdleHost, id string, rowUpdatedAt time.Time, attempt agy.IdleAttempt, err error, trigger string) {
			n.completeAgyIdleAttempt(idleCompactConn(h), id, rowUpdatedAt, idleAttemptFromRecord(attempt), err, trigger)
		},
		CompactAtTurnEnd: func(h agy.IdleHost, ids []string) {
			n.compactAgyAtTurnEnd(idleCompactConn(h), ids)
		},
		RunCompaction: func(ctx context.Context, h agy.IdleHost, id string, take func(string) (func(), bool)) {
			n.runAgyIdleCompaction(ctx, idleCompactConn(h), id, take)
		},
		CollectStale: func(h agy.IdleHost, seen map[string]bool) []agy.IdlePruneCandidate {
			rh := idleCompactConn(h)
			var stale []agy.IdlePruneCandidate
			n.agyIdleMu.Lock()
			for id, st := range n.agyIdleSessions {
				if seen[id] {
					continue
				}
				if st == nil {
					stale = append(stale, agy.IdlePruneCandidate{ID: id})
				} else if st.host == nil || st.host == rh {
					stale = append(stale, agy.IdlePruneCandidate{
						ID: id, Host: idleCompactHostOf(st.host), State: st, Gen: st.gen,
					})
				}
			}
			n.agyIdleMu.Unlock()
			return stale
		},
		CollectPrune: func(snaps []agy.IdleRuntimeSnapshot, live map[string]bool) (adopt []agy.IdleAdopt, check []agy.IdlePruneCandidate) {
			n.agyIdleMu.Lock()
			for _, snap := range snaps {
				if snap.Host == nil {
					continue
				}
				if st := n.agyIdleSessions[snap.Session.SessionID]; st != nil && st.host != idleCompactConn(snap.Host) {
					adopt = append(adopt, agy.IdleAdopt{
						ID: snap.Session.SessionID, NewHost: snap.Host, State: st, Gen: st.gen,
					})
				}
			}
			for id, st := range n.agyIdleSessions {
				if live[id] {
					continue
				}
				if st == nil {
					check = append(check, agy.IdlePruneCandidate{ID: id})
				} else {
					check = append(check, agy.IdlePruneCandidate{
						ID: id, Host: idleCompactHostOf(st.host), State: st, Gen: st.gen,
					})
				}
			}
			n.agyIdleMu.Unlock()
			return adopt, check
		},
		CommitAdopt: func(verified []agy.IdleAdopt) {
			n.agyIdleMu.Lock()
			for _, a := range verified {
				state, _ := a.State.(*agyIdleState)
				if cur, ok := n.agyIdleSessions[a.ID]; ok && cur == state && cur.gen == a.Gen {
					cur.host = idleCompactConn(a.NewHost)
					cur.gen++
				}
			}
			n.agyIdleMu.Unlock()
		},
		DeleteCandidates: func(drop []agy.IdlePruneCandidate) {
			root := make([]agyIdlePruneCandidate, len(drop))
			for i, c := range drop {
				state, _ := c.State.(*agyIdleState)
				root[i] = agyIdlePruneCandidate{
					id: c.ID, host: idleCompactConn(c.Host), state: state, gen: c.Gen,
				}
			}
			n.deleteAgyIdleCandidates(root)
		},
		TakeWrite: func(id string) func() {
			return n.execution().Writes().Take(id)
		},
		TryTakeWrite: func(id string) (func(), bool) {
			return n.execution().Writes().TryTake(id)
		},
		TakeIdleWrite: func(id string) (func(), bool) {
			return n.execution().TakeIdle(id)
		},
		AwaitSilent: func(ctx context.Context, h agy.IdleHost, id string) error {
			return n.awaitAgySilentCompaction(ctx, idleCompactConn(h), id)
		},
		CompactInput: func(ctx context.Context, h agy.IdleHost, row proto.Session, limits agy.IdleThresholds, live func() bool) (string, error) {
			return n.compactAgyInput(ctx, idleCompactConn(h), row, limits, live)
		},
		EligibleCompact: func(h agy.IdleHost, row proto.Session) bool {
			return n.eligibleAgyCompact(idleCompactConn(h), row)
		},
		CompactFailed: agyCompactFailed,
		WaitInput:     compactbeforeinput.WaitInput,
		Logf:          func(format string, args ...any) { n.logger.Printf(format, args...) },
	}
}

func (n *Node) setAgyIdleCompaction(p assistantwire.AgyIdleCompaction) {
	n.agyIdlePolicy.Set(n.dir, p)
}

func (n *Node) agyIdleCompactionPolicy() assistantwire.AgyIdleCompaction {
	return n.agyIdlePolicy.Current(n.dir)
}

// agyIdleAssistant recognizes assistant conversations that run in project directories, including scheduled ones
// started before the node saved the runtime's assistant role.
func (n *Node) agyIdleAssistant(id string) bool {
	return agy.IdleAssistant(n.idleCompactDeps(), id)
}

type agyIdleThresholds = agy.IdleThresholds

func (n *Node) agyIdleLimits(p assistantwire.AgyIdleCompaction, id string, assistant bool) agyIdleThresholds {
	return agy.IdleLimits(n.idleCompactDeps(), p, id, assistant)
}

func (n *Node) setPendingInteractionSessions(ids []string) {
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	n.agyIdleMu.Lock()
	n.pendingIxSessions = next
	n.agyIdleMu.Unlock()
}

func (n *Node) hasPendingInteraction(id string) bool {
	if id == "" {
		return false
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	return n.pendingIxSessions[id]
}

func (n *Node) isKeptSession(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.kept[id]
}

// isManagedAgySession reports whether id is a Persona-managed Antigravity session (either an assistant/direction
// conversation or a Persona-started task Agent).
func (n *Node) isManagedAgySession(id string) bool {
	return agy.IdleManagedSession(n.idleCompactDeps(), id)
}

func (n *Node) agySessionSafeIdle(h *runtimeConn, row proto.Session) bool {
	return n.agySessionSafeIdleCheck(h, row, true)
}

func (n *Node) agySessionSafeIdleCheck(h *runtimeConn, row proto.Session, checkGuestCwd bool) bool {
	return agy.IdleSessionSafe(n.idleCompactDeps(), idleCompactHostOf(h), row, checkGuestCwd)
}

func (n *Node) deleteAgyIdleCandidates(drop []agyIdlePruneCandidate) {
	if len(drop) == 0 {
		return
	}
	n.agyIdleMu.Lock()
	for _, c := range drop {
		cur, ok := n.agyIdleSessions[c.id]
		if !ok || cur != c.state {
			continue
		}
		if cur != nil && cur.gen != c.gen {
			continue
		}
		delete(n.agyIdleSessions, c.id)
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) observeAgySessions(h *runtimeConn, list []proto.Session) {
	agy.IdleObserveSessions(n.idleCompactDeps(), idleCompactHostOf(h), list)
}

// updateAgyIdleState records one observation of row. settled reports that it began a safe-idle period on a session
// already observed: the end of a turn (or of whatever kept the session busy) that this node saw happen.
func (n *Node) updateAgyIdleState(h *runtimeConn, row proto.Session, safe bool, limits agyIdleThresholds, now time.Time) (idleSince time.Time, settled bool) {
	var saved sessionState
	if n.state != nil && row.SessionID != "" {
		saved, _ = n.state.get(row.SessionID)
	}
	hasPersisted, hasCompacted := saved.AgyIdleUncompactable != nil, saved.AgyIdleCompacted != nil
	var clearPersisted, clearCompacted bool
	n.agyIdleMu.Lock()
	if n.agyIdleSessions == nil {
		n.agyIdleSessions = map[string]*agyIdleState{}
	}
	st := n.agyIdleSessions[row.SessionID]
	known := st != nil
	if st == nil {
		st = &agyIdleState{}
		n.agyIdleSessions[row.SessionID] = st
	}
	record := st.idleRecord()
	var persistedRowAt, compactedRowAt time.Time
	if saved.AgyIdleUncompactable != nil {
		persistedRowAt = saved.AgyIdleUncompactable.RowUpdatedAt
	}
	if saved.AgyIdleCompacted != nil {
		compactedRowAt = saved.AgyIdleCompacted.RowUpdatedAt
	}
	idleSince, settled, clearPersisted, clearCompacted = agy.IdleApplyObservation(&record, agy.IdleObserveInput{
		Known:          known,
		HasPersisted:   hasPersisted,
		PersistedRowAt: persistedRowAt,
		HasCompacted:   hasCompacted,
		CompactedRowAt: compactedRowAt,
		Row:            row,
		Safe:           safe,
		Limits:         limits,
		Now:            now,
	})
	if h != nil {
		st.host = h
	}
	st.applyIdleRecord(record)
	n.agyIdleMu.Unlock()
	if (clearPersisted || clearCompacted) && n.state != nil && row.SessionID != "" {
		n.state.update(row.SessionID, func(v *sessionState) bool {
			changed := clearPersisted && v.AgyIdleUncompactable != nil || clearCompacted && v.AgyIdleCompacted != nil
			if clearPersisted {
				v.AgyIdleUncompactable = nil
			}
			if clearCompacted {
				v.AgyIdleCompacted = nil
			}
			return changed
		})
	}
	return idleSince, settled
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	return agy.IdleQuotaScope(row.Launcher, h.helloLauncher(), h.id(), agyAgent, runtimeQuotaScope)
}

type agyIdleMatch struct {
	explicit  bool
	scope     string
	idleFor   time.Duration
	threshold int
	warm      bool
}

// agyIdleReady returns a zero threshold when no automatic compaction may start.
func (n *Node) agyIdleReady(h *runtimeConn, row proto.Session, policy agyIdleThresholds, now time.Time, proactive bool) agyIdleMatch {
	match := agy.IdleReady(n.idleCompactDeps(), idleCompactHostOf(h), row, policy, now, proactive)
	return idleMatchFromRecord(match)
}

func (n *Node) beginAgyIdleAttempt(h *runtimeConn, id string, now time.Time, match agyIdleMatch) (agyIdleAttempt, bool) {
	permit, ok := n.agyQuota.Reserve(match.scope, now)
	if !ok {
		return agyIdleAttempt{}, false
	}
	// A reservation can cross a manager round trip. Recheck the owner before
	// marking the session or dispatching work to a superseded companion.
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		n.agyQuota.Finish(permit, id, n.agyNow(), false, false)
		return agyIdleAttempt{}, false
	}
	attempt := n.markAgyAttempt(h, id, now, match)
	attempt.quota = permit
	return attempt, true
}

func (n *Node) markAgyAttempt(h *runtimeConn, id string, now time.Time, match agyIdleMatch) agyIdleAttempt {
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleSessions == nil {
		n.agyIdleSessions = map[string]*agyIdleState{}
	}
	st := n.agyIdleSessions[id]
	if st == nil {
		st = &agyIdleState{}
		n.agyIdleSessions[id] = st
	}
	n.agyAttemptSeq++
	token := n.agyAttemptSeq
	record := st.idleRecord()
	previous := agy.IdleMarkAttempt(&record, token, now, match.idleRecord())
	if h != nil {
		st.host = h
	}
	st.applyIdleRecord(record)
	return agyIdleAttempt{
		token:             token,
		previousAttempted: previous.PreviousAttempted,
		previousAt:        previous.PreviousAt,
		previousWarm:      previous.PreviousWarm,
	}
}

func (n *Node) recordAgyIdleSuccess(h *runtimeConn, id string, attempt agyIdleAttempt, rowUpdatedAt time.Time) {
	staleOwner := runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h)
	n.agyQuota.Finish(attempt.quota, id, n.agyNow(), !staleOwner, false)
	watermark := rowUpdatedAt
	if !staleOwner && h != nil {
		if cur, ok := h.row(id); ok && cur.UpdatedAt.After(watermark) {
			watermark = cur.UpdatedAt
		}
	}
	persist := false
	n.agyIdleMu.Lock()
	if st := n.agyIdleSessions[id]; st != nil {
		record := st.idleRecord()
		matched, shouldPersist, nextWatermark := agy.IdleSuccessTransition(&record, attempt.idleRecord(), staleOwner, watermark)
		if matched {
			st.applyIdleRecord(record)
			persist = shouldPersist
			watermark = nextWatermark
		}
	}
	n.agyIdleMu.Unlock()
	if persist && n.state != nil && id != "" {
		n.state.update(id, func(v *sessionState) bool {
			if v.AgyIdleCompacted != nil && v.AgyIdleCompacted.RowUpdatedAt.Equal(watermark) {
				return false
			}
			v.AgyIdleCompacted = &agyIdleCompactedState{RowUpdatedAt: watermark}
			return true
		})
	}
}

// A rejected send and a later settlement must drive the same retry policy.
func (n *Node) completeAgyIdleAttempt(h *runtimeConn, id string, rowUpdatedAt time.Time, attempt agyIdleAttempt, err error, trigger string) {
	if err == nil {
		n.recordAgyIdleSuccess(h, id, attempt, rowUpdatedAt)
		return
	}
	permanent := agy.UnreadableError(err)
	n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, agy.QuotaFailure(err), rowUpdatedAt)
	if permanent {
		n.logger.Printf("agy %s: %s auto-compact skipped until activity (unreadable session): %v", id, trigger, err)
	} else {
		n.logger.Printf("agy %s: %s auto-compact failed: %v", id, trigger, err)
	}
}

func (n *Node) recordAgyIdleFailure(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt) {
	n.recordAgyIdleFailureWithCause(h, id, now, attempt, false, false, time.Time{})
}

func (n *Node) recordAgyIdleFailureWithCause(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt, permanent, quota bool, rowUpdatedAt time.Time) {
	staleOwner := runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h)
	n.agyQuota.Finish(attempt.quota, id, now, false, quota && !staleOwner)
	persist := false
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[id]
	if st == nil || attempt.token == 0 || st.attemptToken != attempt.token {
		n.agyIdleMu.Unlock()
		return
	}
	record := st.idleRecord()
	matched, shouldPersist := agy.IdleFailureTransition(&record, attempt.idleRecord(), now, staleOwner, permanent, quota, attempt.quota.IsProbe(), rowUpdatedAt)
	if matched {
		st.applyIdleRecord(record)
		persist = shouldPersist
	}
	n.agyIdleMu.Unlock()
	if persist && n.state != nil && id != "" {
		n.state.update(id, func(v *sessionState) bool {
			if v.AgyIdleUncompactable != nil && v.AgyIdleUncompactable.RowUpdatedAt.Equal(rowUpdatedAt) {
				return false
			}
			v.AgyIdleUncompactable = &agyIdleUncompactableState{RowUpdatedAt: rowUpdatedAt}
			return true
		})
	}
}

func (n *Node) pruneStaleAgyIdleStates(snaps []agyRuntimeSnapshot) {
	agySnaps := make([]agy.IdleRuntimeSnapshot, len(snaps))
	for i, snap := range snaps {
		agySnaps[i] = agy.IdleRuntimeSnapshot{Host: idleCompactHostOf(snap.host), Session: snap.row}
	}
	agy.IdlePruneStates(n.idleCompactDeps(), agySnaps)
}

// sweepAgyIdleCompactions proactively compacts Persona-managed Antigravity sessions whose context and safe-idle
// duration have both crossed their thresholds.
func (n *Node) sweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	agy.IdleSweep(ctx, n.idleCompactDeps(), now)
}

// runAgyIdleCompaction runs with an idle slot, which it hands to the compaction, under the session's write lock as
// take gives it: the sweep's TryTake, or the turn end's TakeIdle.
func (n *Node) runAgyIdleCompaction(ctx context.Context, h *runtimeConn, id string, take func(string) (func(), bool)) {
	agy.IdleRunCompaction(ctx, n.idleCompactDeps(), idleCompactHostOf(h), id, take)
}

// compactAgyAtTurnEnd starts the silent compaction of the Assistant conversations whose turn just ended at or above
// their soft window, in the pause after it rather than in front of the next input. An input on its way goes first,
// and the end of its own turn tries again; a session list being built holds the write lock only for a moment, so that
// is waited for (TakeIdle). runAgyIdleCompaction checks the session again under the lock. The start is bounded by its
// own call timeout, as the companion's runtime.sessions that report the end carry no context of their own.
func (n *Node) compactAgyAtTurnEnd(h *runtimeConn, ids []string) {
	agy.IdleCompactAtTurnEnd(context.Background(), n.idleCompactDeps(), idleCompactHostOf(h), ids)
}

// agyHardLimit is the model window an Antigravity row's context runs into: the one agy reports with its usage, else
// what the launcher, the model catalog or the known model rules give (agyContextWindowFor); 0 when none is known.
func (n *Node) agyHardLimit(row proto.Session) int {
	return n.agyContextWindowFor(&row, row.Model, int(row.ContextWindow), int(row.ContextTokens))
}

// awaitAgySilentCompaction waits for the checkpoint or end of an automatic silent compaction in flight, for example one
// the idle sweep started right before this input. A warm one, started at a turn's end, does not hold the input unless
// the context is close to the hard limit: the input goes on to the runtime, which queues it behind the compaction
// prompt and runs it as a turn of its own once that prompt ends, or steers it in once the prompt goes on working past
// its checkpoint (docs/integrations/runtimes.md). The node sends it no steer while the compaction runs (steerBlocked).
func (n *Node) awaitAgySilentCompaction(ctx context.Context, h *runtimeConn, id string) error {
	return agy.IdleAwaitSilentCompaction(ctx, n.idleCompactDeps(), idleCompactHostOf(h), id)
}

// agyIdleCompactBeforeInput ensures a safe-idle Antigravity session over its idle thresholds—or an Assistant
// conversation at its warm compaction window and close to its model's hard limit—is compacted before delivering new
// input. If a silent compaction is in flight, a checkpoint lets the runtime queue or steer input while the prompt
// finishes (awaitAgySilentCompaction). Failures are logged and never block delivering the caller's message.
func (n *Node) agyIdleCompactBeforeInput(ctx context.Context, h *runtimeConn, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	return agy.IdleCompactBeforeInput(ctx, n.idleCompactDeps(), idleCompactHostOf(h), id, text, images, isAssistant, lockHeld)
}

func agyCompactFailed(ctx context.Context, detail string) error {
	return refusal(proto.CodeCompactFailed, i18n.T(i18n.From(ctx), "assistant-start.compact_if_full_failed", i18n.Args{"detail": detail}), nil)
}

func (n *Node) eligibleAgyCompact(h *runtimeConn, row proto.Session) bool {
	id := row.SessionID
	return row.Capabilities != nil && row.Capabilities.IdleCompactIfFull && row.Capabilities.Send &&
		localAgyCompactionRuntime(h) && h.id() == agyRuntimeID && row.PaneID == "" &&
		!row.Assistant && !n.agyIdleAssistant(id) && !row.Compaction.Running() && n.agySessionSafeIdle(h, row)
}

// compactIdleAgyTask runs inside the delivery receipt and input lock. It owns
// only the maintenance prompt. The original send still owns the user's input.
func (n *Node) compactIdleAgyTask(ctx context.Context, h *runtimeConn, id string, gen, closeGen uint64) (string, error) {
	return agy.IdleCompactIdleTask(ctx, n.idleCompactDeps(), idleCompactHostOf(h), id, gen, closeGen)
}

// The automatic path admits input at a checkpoint. Explicit sends verify
// ownership again after quota admission and wait for the matching final result.
func (n *Node) compactAgyInput(ctx context.Context, h *runtimeConn, row proto.Session, limits agyIdleThresholds, live func() bool) (string, error) {
	return agy.IdleCompactInput(ctx, n.idleCompactDeps(), idleCompactHostOf(h), row, limits, live)
}
