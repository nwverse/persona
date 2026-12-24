package agy

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle-compaction state machine for Antigravity sessions. The node
// root owns the session map, its mutex, the quota gate, the runtime registry
// and persistence; this file holds the lock-free decisions and transitions and
// reaches node-local helpers through IdleCompactDeps.

// IdleHost is the narrow view of one connected Antigravity runtime the idle
// compaction logic reads. The node root adapts its concrete connection.
type IdleHost interface {
	Agent() string
	ID() string
	Row(id string) (proto.Session, bool)
	HelloLauncher() string
	CloseGenOf(id string) uint64
	// Closed reports whether the connection's peer is done (runtimeConnClosed).
	Closed() bool
	// Ready reports whether the peer channel exists (h.peer != nil).
	Ready() bool
}

// IdleCompaction is the running compaction handle the pre-input and idle
// paths wait on.
type IdleCompaction interface {
	Done() <-chan struct{}
	Checkpoint() <-chan struct{}
	Result() error
	Generation() string
}

// IdleActiveCompaction is the registry's running compaction for a session.
type IdleActiveCompaction interface {
	Silent() bool
	Checkpoint() <-chan struct{}
	Done() <-chan struct{}
}

type idleThresholds struct {
	assistantwire.AgyIdleThresholds
	Assistant        bool
	SkipIdleBackstop bool
	WarmTokens       int
}

// IdleThresholds is the exported alias of the unexported threshold record.
type IdleThresholds = idleThresholds

type idleState struct {
	Gen                uint64
	AttemptToken       uint64
	WarmAttempt        bool
	Explicit           bool
	SafeIdleSince      time.Time
	WarmIdleSince      time.Time
	LastRowTime        time.Time
	LastTokens         int
	Attempted          bool
	CompactedRowAt     time.Time
	LastAttempt        time.Time
	Failures           int // failed attempts in a row, for RetryDelay
	Uncompactable      bool
	UncompactableRowAt time.Time
}

// IdleState is the exported alias of the unexported idle state record. The
// node root keeps its own pointer-identity state struct and converts at the
// boundary because white-box tests reach its fields.
type IdleState = idleState

type idleMatch struct {
	Explicit  bool
	Scope     string
	IdleFor   time.Duration
	Threshold int
	Warm      bool
}

// IdleMatch is the exported alias of the unexported ready-match record.
type IdleMatch = idleMatch

type idleAttempt struct {
	Token             uint64
	PreviousAttempted bool
	PreviousAt        time.Time
	PreviousWarm      bool
	// Ref carries the node root's quota-bearing attempt value across the
	// boundary; the root is the only owner of its permit type.
	Ref any
}

// IdleAttempt is the exported alias of the unexported attempt record.
type IdleAttempt = idleAttempt

type idleStateStatus struct {
	Attempted     bool
	Uncompactable bool
	LastAttempt   time.Time
	Failures      int
}

// IdleStateStatus is the exported alias of the latched-state snapshot.
type IdleStateStatus = idleStateStatus

type idleGuestState struct {
	SegmentRetired     bool
	Tasks              int
	IsSubagent         bool
	GuestPresent       bool
	GuestKind          string
	GuestRoomID        string
	RevokedGuestRoomID string
}

// IdleGuestState is the exported alias of the sessionState guest/task view.
type IdleGuestState = idleGuestState

type idlePruneCandidate struct {
	ID    string
	Host  IdleHost
	State any // *node.agyIdleState identity token for the compare-and-swap
	Gen   uint64
}

// IdlePruneCandidate is the exported alias of the prune candidate record.
type IdlePruneCandidate = idlePruneCandidate

type idleRuntimeSnapshot struct {
	Host    IdleHost
	Session proto.Session
}

// IdleRuntimeSnapshot is the exported alias of a runtime session snapshot.
type IdleRuntimeSnapshot = idleRuntimeSnapshot

type idleAdopt struct {
	ID      string
	NewHost IdleHost
	State   any
	Gen     uint64
}

// IdleAdopt is the exported alias of a host-adoption record.
type IdleAdopt = idleAdopt

type idleCompactDeps struct {
	AgentName string

	Now                func() time.Time
	Policy             func() assistantwire.AgyIdleCompaction
	Limits             func(p assistantwire.AgyIdleCompaction, id string, assistant bool) IdleThresholds
	ResolveAssistant   func(id string) bool
	IsAssistantSession func(id string) bool
	SessionRole        func(id string) (runtimeAssistant bool, taskExecution bool, isMain bool, ok bool)
	StatePresent       func() bool
	StateExists        func(id string) bool
	IsKept             func(id string) bool
	Backstop           func(p assistantwire.AgyIdleCompaction, assistant, mainLead bool) bool

	OwnerOf           func(id string, h IdleHost) bool
	OwnerPresent      func(id string) bool
	HostUnlisted      func(h IdleHost) bool
	RuntimeCompacting func(id string) bool
	RuntimeWasStarted func(id string) bool
	RuntimesPresent   func() bool
	RuntimeSnapshots  func() []IdleRuntimeSnapshot
	ActiveCompaction  func(id string) IdleActiveCompaction
	OwnsLiveAtGen     func(h IdleHost, id string, gen uint64) bool
	StartCompaction   func(ctx context.Context, h IdleHost, id string, assistant, silent, onlyRunning bool) (IdleCompaction, error)
	QuotaFlush        func()

	ReloadPreparing       func() bool
	RecordsLoaded         func() bool
	RevokedGuestKind      func(id string) (string, bool)
	HasGuestRoomID        func(id string) bool
	GuestState            func(id string) (IdleGuestState, bool)
	GuestInfoFast         func(id, cwd string) bool
	OpenInHeld            func(id string) bool
	SwarmWorks            func(id string) bool
	ActiveAsk             func(id string) bool
	HasPendingInteraction func(id string) bool
	GuestMeetingKind      string
	RoomRecordErr         error
	GuestAgentErr         error

	QuotaReady func(scope string, row proto.Session, now time.Time) (ready, retry bool)
	MaxIdleAge func(idleMinutes int) time.Duration
	HardLimit  func(row proto.Session) int
	Scope      func(h IdleHost, row proto.Session) string

	SessionSafe func(h IdleHost, row proto.Session, checkGuestCwd bool) bool
	UpdateState func(h IdleHost, row proto.Session, safe bool, limits IdleThresholds, now time.Time) (idleSince time.Time, settled bool)
	StateStatus func(id string) (IdleStateStatus, bool)
	StateWarm   func(id string) bool

	AcquireSlot      func() bool
	ReleaseSlot      func()
	BeginAttempt     func(h IdleHost, id string, now time.Time, match IdleMatch) (IdleAttempt, bool)
	CompleteAttempt  func(h IdleHost, id string, rowUpdatedAt time.Time, attempt IdleAttempt, err error, trigger string)
	CompactAtTurnEnd func(h IdleHost, ids []string)
	RunCompaction    func(ctx context.Context, h IdleHost, id string, take func(string) (func(), bool))
	CollectPrune     func(snaps []IdleRuntimeSnapshot, live map[string]bool) (adopt []IdleAdopt, check []IdlePruneCandidate)
	CollectStale     func(h IdleHost, seen map[string]bool) []IdlePruneCandidate
	CommitAdopt      func(verified []IdleAdopt)
	DeleteCandidates func(drop []IdlePruneCandidate)
	TakeWrite        func(id string) func()
	TryTakeWrite     func(id string) (func(), bool)
	TakeIdleWrite    func(id string) (func(), bool)
	AwaitSilent      func(ctx context.Context, h IdleHost, id string) error
	CompactInput     func(ctx context.Context, h IdleHost, row proto.Session, limits IdleThresholds, live func() bool) (string, error)
	EligibleCompact  func(h IdleHost, row proto.Session) bool
	CompactFailed    func(ctx context.Context, detail string) error
	WaitInput        func(ctx context.Context, done, checkpoint <-chan struct{}, finish func() error) error
	Logf             func(format string, args ...any)
}

// IdleCompactDeps is the exported alias of the node-local port the idle
// compaction cores bind.
type IdleCompactDeps = idleCompactDeps

// IdleHostClosed reports whether the connection's peer is done.
func IdleHostClosed(h IdleHost) bool {
	if h == nil {
		return false
	}
	return h.Closed()
}

// IdleQuotaScope builds the quota scope for a runtime-backed launcher.
func IdleQuotaScope(rowLauncher, helloLauncher, hostID, agent string, scopeOf func(runtime, launcher string) string) string {
	launcher := cmp.Or(rowLauncher, helloLauncher, agent)
	return proto.AgyAccountScope(launcher, scopeOf(hostID, launcher))
}

// IdleLimits computes the thresholds one session is held to.
func IdleLimits(d IdleCompactDeps, p assistantwire.AgyIdleCompaction, id string, assistant bool) IdleThresholds {
	mainOrLead := slices.Contains(p.MainCompactSessions, id)
	assistant = assistant || mainOrLead || d.ResolveAssistant(id)
	limits := IdleThresholds{
		AgyIdleThresholds: p.For(assistant),
		Assistant:         assistant,
		SkipIdleBackstop:  d.Backstop(p, assistant, mainOrLead),
	}
	// Every Assistant conversation compacts between turns at the window (#24940); task Agents keep their thresholds.
	if assistant && p.MainCompactWindow > 0 {
		limits.WarmTokens = p.MainCompactWindow
	}
	return limits
}

// IdleAssistant recognizes assistant conversations that run in project directories, including scheduled ones
// started before the node saved the runtime's assistant role.
func IdleAssistant(d IdleCompactDeps, id string) bool {
	if role, task, main, ok := d.SessionRole(id); ok && (role || task || main) {
		return true
	}
	return d.IsAssistantSession(id)
}

// IdleManagedSession reports whether id is a Persona-managed Antigravity session (either an assistant/direction
// conversation or a Persona-started task Agent).
func IdleManagedSession(d IdleCompactDeps, id string) bool {
	if id == "" {
		return false
	}
	if d.IsAssistantSession(id) {
		return true
	}
	if d.StateExists(id) {
		return true
	}
	if d.RuntimeWasStarted(id) {
		return true
	}
	return d.IsKept(id)
}

// IdleSessionSafe reports whether the session is quiescent and owned by h
// enough for an automatic idle compaction. checkGuestCwd additionally rules
// out a guest session resolved by its working directory.
func IdleSessionSafe(d IdleCompactDeps, h IdleHost, row proto.Session, checkGuestCwd bool) bool {
	if h == nil || !h.Ready() || h.Closed() || h.Agent() != d.AgentName {
		return false
	}
	if !RowSafeIdle(row) {
		return false
	}
	if d.ReloadPreparing() {
		return false
	}
	id := row.SessionID
	if !d.OwnerOf(id, h) {
		return false
	}
	if !IdleManagedSession(d, id) {
		return false
	}
	if d.RuntimeCompacting(id) {
		return false
	}
	if d.ActiveAsk(id) || d.HasPendingInteraction(id) {
		return false
	}
	if d.StatePresent() {
		if !d.RecordsLoaded() {
			return false
		}
		if _, revoked := d.RevokedGuestKind(id); revoked {
			return false
		}
		if d.HasGuestRoomID(id) {
			return false
		}
		if st, ok := d.GuestState(id); ok && (st.SegmentRetired || st.Tasks > 0 || st.IsSubagent || st.GuestPresent ||
			strings.TrimSpace(st.GuestKind) != "" || st.GuestRoomID != "" || st.RevokedGuestRoomID != "") {
			return false
		}
	}
	if checkGuestCwd && d.GuestInfoFast(id, row.Cwd) {
		return false
	}
	if d.OpenInHeld(id) {
		return false
	}
	return !d.SwarmWorks(id) // its workers post to it
}

// IdleApplyObservation records one observation of row on the state machine.
// known reports whether an entry already existed. It returns the safe-idle
// timestamp and whether the observation settled a begin/end, plus which
// persisted markers the node should clear after the lock is released.
func IdleApplyObservation(st *IdleState, in idleObserveInput) (idleSince time.Time, settled, clearPersisted, clearCompacted bool) {
	hasPersisted := in.HasPersisted
	hasCompacted := in.HasCompacted
	clearPersisted = false
	clearCompacted = false
	if hasPersisted && !st.Uncompactable {
		st.Uncompactable = true
		st.UncompactableRowAt = in.PersistedRowAt
	}
	if hasCompacted && !st.Attempted && st.LastAttempt.IsZero() {
		st.Attempted = true
		st.CompactedRowAt = in.CompactedRowAt
	}
	tokenThreshold := in.Limits.ContextTokens
	if in.Limits.WarmTokens > 0 {
		if st.WarmAttempt {
			tokenThreshold = in.Limits.WarmTokens
		} else if (hasPersisted || hasCompacted) && st.LastAttempt.IsZero() {
			// A session restored after a restart could have been compacted under either trigger.
			tokenThreshold = min(tokenThreshold, in.Limits.WarmTokens)
		}
	}
	if st.Explicit && (st.AttemptToken != 0 || PreInputDue(int(in.Row.ContextTokens), int(in.Row.ContextWindow))) {
		// A small model can be full below the automatic idle threshold.
		tokenThreshold = 0
	}
	if int(in.Row.ContextTokens) < tokenThreshold {
		st.Attempted = false
		st.CompactedRowAt = time.Time{}
		st.LastAttempt = time.Time{}
		st.AttemptToken = 0
		st.WarmAttempt = false
		st.Failures = 0
		if st.Uncompactable || hasPersisted {
			st.Uncompactable = false
			st.UncompactableRowAt = time.Time{}
			clearPersisted = true
		}
		if hasCompacted {
			clearCompacted = true
		}
	} else if st.Uncompactable && !in.Row.UpdatedAt.IsZero() && in.Row.UpdatedAt.After(st.UncompactableRowAt) {
		st.Uncompactable = false
		st.UncompactableRowAt = time.Time{}
		st.Attempted = false
		st.CompactedRowAt = time.Time{}
		st.LastAttempt = time.Time{}
		st.Failures = 0
		st.WarmAttempt = false
		clearPersisted = true
		if hasCompacted {
			clearCompacted = true
		}
	} else if st.Attempted && !st.CompactedRowAt.IsZero() && st.AttemptToken == 0 &&
		(in.Row.Status == proto.StatusWorking || in.Row.Status == proto.StatusBlocked || (!in.Row.UpdatedAt.IsZero() && in.Row.UpdatedAt.After(st.CompactedRowAt.Add(5*time.Second)))) {
		// Real activity (a new working/blocked turn or a timestamp past post-compact settlement) clears the compaction watermark.
		st.Attempted = false
		st.CompactedRowAt = time.Time{}
		st.LastAttempt = time.Time{}
		st.Failures = 0
		st.WarmAttempt = false
		clearCompacted = true
	} else if !st.Attempted && st.Failures > 0 && in.Row.UpdatedAt.After(st.LastRowTime) && in.Row.UpdatedAt.After(st.LastAttempt) {
		st.LastAttempt = time.Time{}
		st.Failures = 0
		st.WarmAttempt = false
	}
	if !in.Safe {
		st.SafeIdleSince = time.Time{}
		st.WarmIdleSince = time.Time{}
		st.LastRowTime = in.Row.UpdatedAt
		st.LastTokens = int(in.Row.ContextTokens)
		st.Gen++
		return time.Time{}, false, clearPersisted, clearCompacted
	}
	// Note when we actually observe safe idle begin. The row timestamp alone may predate a guard clearing (for
	// example a pending interaction), and newer activity begins it again.
	if st.WarmIdleSince.IsZero() || st.WarmIdleSince.After(in.Now) || in.Row.UpdatedAt.After(st.LastRowTime) {
		st.WarmIdleSince = in.Now
		settled = in.Known
	}
	if st.SafeIdleSince.IsZero() {
		if !in.Row.UpdatedAt.IsZero() && !in.Row.UpdatedAt.After(in.Now) {
			st.SafeIdleSince = in.Row.UpdatedAt
		} else {
			st.SafeIdleSince = in.Now
		}
	} else if st.SafeIdleSince.After(in.Now) {
		// On a wall-clock rollback, reset safeIdleSince to now rather than an older row.UpdatedAt so
		// rollback cannot immediately trip IdleMinutes and trigger a false compaction.
		st.SafeIdleSince = in.Now
	} else if !in.Row.UpdatedAt.IsZero() && in.Row.UpdatedAt.After(st.LastRowTime) && in.Row.UpdatedAt.After(st.SafeIdleSince) {
		if in.Row.UpdatedAt.After(in.Now) {
			st.SafeIdleSince = in.Now
		} else {
			st.SafeIdleSince = in.Row.UpdatedAt
		}
	}
	st.LastRowTime = in.Row.UpdatedAt
	st.LastTokens = int(in.Row.ContextTokens)
	st.Gen++
	idleSince = st.SafeIdleSince
	return idleSince, settled, clearPersisted, clearCompacted
}

// IdleObserveInput is the exported alias of the observation input record.
type IdleObserveInput = idleObserveInput

type idleObserveInput struct {
	Known          bool
	HasPersisted   bool
	PersistedRowAt time.Time
	HasCompacted   bool
	CompactedRowAt time.Time
	Row            proto.Session
	Safe           bool
	Limits         IdleThresholds
	Now            time.Time
}

// IdleMarkAttempt records the attempt token and trigger on the state. It
// returns the previous attempt fields the root needs to roll back on a stale
// owner callback.
func IdleMarkAttempt(st *IdleState, token uint64, now time.Time, match IdleMatch) IdleAttempt {
	previous := IdleAttempt{
		Token:             0,
		PreviousAttempted: st.Attempted,
		PreviousAt:        st.LastAttempt,
		PreviousWarm:      st.WarmAttempt,
	}
	st.AttemptToken = token
	st.WarmAttempt = match.Warm
	st.Explicit = match.Explicit
	st.Attempted = true
	st.LastAttempt = now
	st.Gen++
	return previous
}

// IdleSuccessTransition applies a successful compaction result to the state.
// matched reports whether the token still identifies this attempt. The
// returned watermark may be advanced to the state's last observed row time.
func IdleSuccessTransition(st *IdleState, attempt IdleAttempt, staleOwner bool, watermark time.Time) (matched bool, persist bool, outWatermark time.Time) {
	if st == nil || attempt.Token == 0 || st.AttemptToken != attempt.Token {
		return false, false, watermark
	}
	st.AttemptToken = 0
	if staleOwner {
		st.Attempted = attempt.PreviousAttempted
		st.LastAttempt = attempt.PreviousAt
		st.WarmAttempt = attempt.PreviousWarm
	} else {
		if st.LastRowTime.After(watermark) {
			watermark = st.LastRowTime
		}
		st.CompactedRowAt = watermark
		persist = true
	}
	st.Gen++
	return true, persist, watermark
}

// IdleFailureTransition applies a failed compaction result. permanent latches
// the session uncompactable; quota/probe failures defer to the account cooldown.
func IdleFailureTransition(st *IdleState, attempt IdleAttempt, now time.Time, staleOwner, permanent, quota, probe bool, rowUpdatedAt time.Time) (matched bool, persist bool) {
	if st == nil || attempt.Token == 0 || st.AttemptToken != attempt.Token {
		return false, false
	}
	st.AttemptToken = 0
	if staleOwner {
		st.Attempted = attempt.PreviousAttempted
		st.LastAttempt = attempt.PreviousAt
		st.WarmAttempt = attempt.PreviousWarm
	} else if permanent && (st.LastRowTime.IsZero() || !st.LastRowTime.After(rowUpdatedAt)) {
		st.Attempted = false
		st.LastAttempt = now
		st.Failures = 0
		st.Uncompactable = true
		st.UncompactableRowAt = rowUpdatedAt
		persist = true
	} else if quota || probe {
		// The account cooldown owns this retry. The ordinary session delay
		// could otherwise grow past the two-hour quota ceiling.
		st.Attempted = false
		st.LastAttempt = time.Time{}
		st.Failures = 0
	} else {
		st.Attempted = false
		st.LastAttempt = now
		st.Failures++
	}
	st.Gen++
	return true, persist
}

// IdleReady returns a zero threshold when no automatic compaction may start.
func IdleReady(d IdleCompactDeps, h IdleHost, row proto.Session, policy IdleThresholds, now time.Time, proactive bool) IdleMatch {
	tokens := int(row.ContextTokens)
	age := now.Sub(row.UpdatedAt)
	// A proactive check runs at a turn's end or on the reaper's sweep; one before an input only near the hard limit.
	warm := policy.Assistant && WarmDue(policy.WarmTokens, tokens, d.HardLimit(row), row.UpdatedAt, now, proactive)
	if !policy.Enabled || (!warm && tokens < policy.ContextTokens) {
		return IdleMatch{}
	}
	// Main/leads-only: proactive long-idle backstop skips one-off Assistant chats; warm and pre-input stay.
	if policy.SkipIdleBackstop && proactive && !warm {
		return IdleMatch{}
	}
	maxAge := d.MaxIdleAge(policy.IdleMinutes)
	// Skip dormant sessions (or rows with unknown last activity) before running disk I/O in
	// IdleSessionSafe on every periodic sweep. Pre-input compaction (proactive == false)
	// still runs when the session is explicitly woken by a new message.
	if proactive && !warm && (row.UpdatedAt.IsZero() || age > maxAge) {
		return IdleMatch{}
	}
	if h == nil || !h.Ready() || h.Closed() || h.Agent() != d.AgentName {
		return IdleMatch{}
	}
	if !d.OwnerOf(row.SessionID, h) {
		return IdleMatch{}
	}
	scope := d.Scope(h, row)
	ready, retry := d.QuotaReady(scope, row, now)
	if !ready {
		return IdleMatch{}
	}
	safe := d.SessionSafe(h, row, true)
	if h.Closed() || !d.OwnerOf(row.SessionID, h) {
		return IdleMatch{}
	}
	idleSince, _ := d.UpdateState(h, row, safe, policy, now)
	if !safe || idleSince.IsZero() {
		return IdleMatch{}
	}
	match := IdleMatch{IdleFor: now.Sub(idleSince)}
	minIdle := time.Duration(policy.IdleMinutes) * time.Minute
	idleEligible := tokens >= policy.ContextTokens && (match.IdleFor >= minIdle || retry)
	if idleEligible && proactive && (row.UpdatedAt.IsZero() || age < 0 || age > maxAge || match.IdleFor > maxAge) {
		idleEligible = false
	}
	switch {
	case idleEligible:
		match.Threshold = policy.ContextTokens
	case warm:
		match.Threshold, match.Warm = policy.WarmTokens, true
	default:
		return match
	}
	status, ok := d.StateStatus(row.SessionID)
	latched := ok && status.Attempted
	uncompactable := ok && status.Uncompactable
	cooling := ok && !status.LastAttempt.IsZero() && now.Sub(status.LastAttempt) < RetryDelay(status.Failures)
	if latched || uncompactable || cooling {
		return IdleMatch{IdleFor: match.IdleFor}
	}
	match.Scope = scope
	return match
}

// IdleObserveSessions records every listed row's state and starts turn-end
// compactions. It then asks the node root to prune state belonging to other
// companions under the root lock.
func IdleObserveSessions(d IdleCompactDeps, h IdleHost, list []proto.Session) {
	if h == nil || h.Closed() || h.Agent() != d.AgentName {
		return
	}
	now := d.Now()
	policy := d.Policy()
	seen := make(map[string]bool, len(list))
	var ended []string
	for _, row := range list {
		if row.SessionID == "" {
			continue
		}
		// Multiple AGY companions can be connected on one node (e.g. CLI + Desktop); only the current
		// owner of a session updates its idle compaction state so a non-owner cannot reset latch/cooldown.
		if !d.OwnerOf(row.SessionID, h) {
			continue
		}
		seen[row.SessionID] = true
		thresholds := d.Limits(policy, row.SessionID, false)
		safe := d.SessionSafe(h, row, false)
		// Re-check ownership after SessionSafe (which performs agyOpenIn disk I/O) so an older
		// companion returning late cannot overwrite a newer owner's st.host or reset its latch/cooldown.
		if h.Closed() {
			return
		}
		if !d.OwnerOf(row.SessionID, h) {
			delete(seen, row.SessionID)
			continue
		}
		// A turn that ended at or above the soft window compacts now, not before the next input (#35565).
		if _, settled := d.UpdateState(h, row, safe, thresholds, now); settled && thresholds.Enabled && thresholds.Assistant &&
			WarmDue(thresholds.WarmTokens, int(row.ContextTokens), 0, row.UpdatedAt, now, true) {
			ended = append(ended, row.SessionID)
		}
	}
	d.CompactAtTurnEnd(h, ended)
	IdlePruneForHost(d, h, seen)
}

// IdleSweep proactively compacts Persona-managed Antigravity sessions whose
// context and safe-idle duration have both crossed their thresholds.
func IdleSweep(ctx context.Context, d IdleCompactDeps, now time.Time) {
	if !d.RuntimesPresent() || d.ReloadPreparing() {
		return
	}
	d.QuotaFlush()
	snaps := d.RuntimeSnapshots()
	IdlePruneStates(d, snaps)
	policy := d.Policy()
	if !policy.Enabled {
		return
	}
	for _, snap := range snaps {
		limits := d.Limits(policy, snap.Session.SessionID, false)
		if match := IdleReady(d, snap.Host, snap.Session, limits, now, true); match.Threshold == 0 {
			continue
		}
		if !d.AcquireSlot() {
			break
		}
		go d.RunCompaction(ctx, snap.Host, snap.Session.SessionID, d.TryTakeWrite)
	}
}

// IdleRunCompaction runs with an idle slot, which it hands to the compaction,
// under the session's write lock as take gives it: the sweep's TryTake, or the
// turn end's TakeIdle.
func IdleRunCompaction(ctx context.Context, d IdleCompactDeps, h IdleHost, id string, take func(string) (func(), bool)) {
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			d.ReleaseSlot()
		}
	}()
	unlock, ok := take(id)
	if !ok {
		return
	}
	defer unlock()
	if ctx.Err() != nil {
		return
	}
	if h.Closed() || !d.OwnerOf(id, h) {
		return
	}
	row, ok := h.Row(id)
	if !ok {
		return
	}
	now := d.Now()
	limits := d.Limits(d.Policy(), id, false)
	match := IdleReady(d, h, row, limits, now, true)
	if match.Threshold == 0 {
		return
	}
	attempt, ok := d.BeginAttempt(h, id, now, match)
	if !ok {
		return
	}
	rowUpdatedAt := row.UpdatedAt
	compaction, err := d.StartCompaction(ctx, h, id, limits.Assistant, true, false)
	if err != nil {
		d.CompleteAttempt(h, id, rowUpdatedAt, attempt, err, "idle")
		return
	}
	d.Logf("agy %s: idle %s with %d tokens (>= %d), auto-compacting", id, match.IdleFor.Round(time.Second), row.ContextTokens, match.Threshold)
	handOffSlot = true
	go func() {
		defer d.ReleaseSlot()
		<-compaction.Done()
		d.CompleteAttempt(h, id, rowUpdatedAt, attempt, compaction.Result(), "idle")
	}()
}

// IdleCompactAtTurnEnd starts the silent compaction of the Assistant
// conversations whose turn just ended at or above their soft window.
func IdleCompactAtTurnEnd(ctx context.Context, d IdleCompactDeps, h IdleHost, ids []string) {
	for _, id := range ids {
		if !d.AcquireSlot() {
			return // the reaper's sweep tries again while the turn is recent
		}
		go d.RunCompaction(ctx, h, id, d.TakeIdleWrite)
	}
}

// IdleAwaitSilentCompaction waits for the checkpoint or end of an automatic
// silent compaction in flight, for example one the idle sweep started right
// before this input.
func IdleAwaitSilentCompaction(ctx context.Context, d IdleCompactDeps, h IdleHost, id string) error {
	active := d.ActiveCompaction(id)
	if active == nil || !active.Silent() {
		return nil
	}
	warm := d.StateWarm(id)
	if row, _ := h.Row(id); warm && !PreInputDue(int(row.ContextTokens), d.HardLimit(row)) {
		return nil
	}
	select {
	case <-active.Checkpoint():
	case <-active.Done():
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// IdleCompactBeforeInput ensures a safe-idle Antigravity session over its idle
// thresholds—or an Assistant conversation at its warm compaction window and
// close to its model's hard limit—is compacted before delivering new input.
// Failures are logged and never block delivering the caller's message.
func IdleCompactBeforeInput(ctx context.Context, d IdleCompactDeps, h IdleHost, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	if h == nil || h.Agent() != d.AgentName || id == "" || (strings.TrimSpace(text) == "" && len(images) == 0) || SkipPreInputCommand(text, len(images)) {
		return nil
	}
	if err := d.AwaitSilent(ctx, h, id); err != nil {
		return err
	}
	if !lockHeld {
		unlock := d.TakeWrite(id)
		defer unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := d.AwaitSilent(ctx, h, id); err != nil {
			return err
		}
	}
	if kind, revoked := d.RevokedGuestKind(id); revoked {
		if kind == d.GuestMeetingKind {
			return d.RoomRecordErr
		}
		return d.GuestAgentErr
	}
	if d.GuestInfoFast(id, "") {
		return nil
	}
	row, ok := h.Row(id)
	if !ok {
		return nil
	}
	limits := d.Limits(d.Policy(), id, isAssistant)
	_, err := d.CompactInput(ctx, h, row, limits, nil)
	if err != nil {
		if _, revoked := d.RevokedGuestKind(id); revoked {
			return err
		}
	}
	return ctx.Err()
}

// IdleCompactIdleTask runs inside the delivery receipt and input lock. It owns
// only the maintenance prompt. The original send still owns the user's input.
func IdleCompactIdleTask(ctx context.Context, d IdleCompactDeps, h IdleHost, id string, gen, closeGen uint64) (string, error) {
	row, ok := h.Row(id)
	live := func() bool {
		return ctx.Err() == nil && h.CloseGenOf(id) == closeGen && d.OwnerOf(id, h) && d.OwnsLiveAtGen(h, id, gen)
	}
	if !ok || !live() || !d.EligibleCompact(h, row) {
		return "", d.CompactFailed(ctx, "a running, idle local task is required")
	}
	if !PreInputDue(int(row.ContextTokens), d.HardLimit(row)) {
		return "", nil
	}

	// Explicit input replaces the automatic time and size thresholds only.
	var limits IdleThresholds
	limits.Enabled, limits.ContextTokens = true, int(row.ContextTokens)
	return d.CompactInput(ctx, h, row, limits, live)
}

// IdleCompactInput is the pre-input compaction admission and wait. The
// automatic path admits input at a checkpoint. Explicit sends verify ownership
// again after quota admission and wait for the matching final result.
func IdleCompactInput(ctx context.Context, d IdleCompactDeps, h IdleHost, row proto.Session, limits IdleThresholds, live func() bool) (string, error) {
	id, now := row.SessionID, d.Now()
	match := IdleReady(d, h, row, limits, now, false)
	match.Explicit = live != nil
	if match.Threshold == 0 || !d.AcquireSlot() {
		if match.Explicit {
			return "", d.CompactFailed(ctx, "the account or session is cooling down, already compacted or busy")
		}
		return "", nil
	}
	attempt, ok := d.BeginAttempt(h, id, now, match)
	if !ok {
		d.ReleaseSlot()
		if match.Explicit {
			return "", d.CompactFailed(ctx, "compaction quota is unavailable")
		}
		return "", nil
	}
	finish := func(err error) error {
		defer d.ReleaseSlot()
		d.CompleteAttempt(h, id, row.UpdatedAt, attempt, err, "pre-input")
		return err
	}
	if match.Explicit {
		current, ok := h.Row(id)
		if !ok || !live() || !d.EligibleCompact(h, current) || current.Rev != row.Rev {
			return "", finish(d.CompactFailed(ctx, "the session changed during admission"))
		}
	}
	compaction, err := d.StartCompaction(ctx, h, id, limits.Assistant, true, match.Explicit)
	if err != nil {
		finish(err)
	} else {
		checkpoint := compaction.Checkpoint()
		if match.Explicit {
			checkpoint = nil
		}
		d.Logf("agy %s: pre-input compaction with %d tokens (explicit=%t, warm=%t)", id, row.ContextTokens, match.Explicit, match.Warm)
		err = d.WaitInput(ctx, compaction.Done(), checkpoint, func() error { return finish(compaction.Result()) })
	}
	if !match.Explicit {
		return "", err
	}
	if err != nil {
		return "", d.CompactFailed(ctx, err.Error())
	}
	if !live() || d.HasPendingInteraction(id) || d.ActiveAsk(id) {
		return "", d.CompactFailed(ctx, "the session changed during compaction")
	}
	return compaction.Generation(), nil
}

// IdlePruneForHost drops state for sessions a listed scan no longer owns on
// h, after confirming no other companion owns them and no reconnecting
// companion for the same runtime id is still awaiting its initial list.
func IdlePruneForHost(d IdleCompactDeps, h IdleHost, seen map[string]bool) {
	stale := d.CollectStale(h, seen)
	if len(stale) == 0 {
		return
	}
	var drop []IdlePruneCandidate
	for _, c := range stale {
		if d.OwnerPresent(c.ID) {
			continue
		}
		if c.Host != nil && d.HostUnlisted(c.Host) {
			continue
		}
		drop = append(drop, c)
	}
	d.DeleteCandidates(drop)
}

// IdlePruneStates adopts a newer companion's host for live sessions and
// drops state absent from every snapshot once ownership and host liveness
// checks confirm the entry is stale. The root performs the locked map scan
// and compare-and-swap because it owns the state map and pointer identity.
func IdlePruneStates(d IdleCompactDeps, snaps []IdleRuntimeSnapshot) {
	live := make(map[string]bool, len(snaps))
	for _, snap := range snaps {
		live[snap.Session.SessionID] = true
	}
	adopt, check := d.CollectPrune(snaps, live)
	if len(adopt) > 0 {
		var verified []IdleAdopt
		for _, a := range adopt {
			if !a.NewHost.Closed() && d.OwnerOf(a.ID, a.NewHost) {
				verified = append(verified, a)
			}
		}
		if len(verified) > 0 {
			d.CommitAdopt(verified)
		}
	}
	if len(check) == 0 {
		return
	}
	var drop []IdlePruneCandidate
	for _, c := range check {
		if d.OwnerPresent(c.ID) {
			continue
		}
		if c.Host != nil {
			if !c.Host.Closed() {
				if _, ok := c.Host.Row(c.ID); ok {
					continue
				}
			}
			if d.HostUnlisted(c.Host) {
				continue
			}
		}
		drop = append(drop, c)
	}
	d.DeleteCandidates(drop)
}
