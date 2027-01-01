package assistant

import (
	"cmp"
	"context"
	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// supervisequeue.SigCheck's kinds of news (supervisequeue.Signal.Report).
const (
	checkNoProgressReport = "no_progress"
	checkErrorReport      = "error"
)

var (
	// superviseGather is how long a first signal waits for others to go out with it.
	superviseGather = 15 * time.Second
	// Notices respect the minimum interval. Decisions and retries use the shorter cadence.
	superviseEvery       = 10 * time.Minute
	superviseUrgentEvery = 2 * time.Minute
	// newSuperviseTimes are the timings the services made next take as their own (SetSuperviseTimings; nil: these).
	newSuperviseTimes atomic.Pointer[superviseTimings]
	// Throttle diagnostics while the watcher retries without an available conversation.
	superviseNoMainLogEvery = time.Hour
	// Quiet tasks bypass the ordinary wait for the user's answer.
	superviseNeedsAfter = 3 * time.Minute
	// superviseTick is how often the tasks are looked at.
	superviseTick = 30 * time.Second
	// superviseHoldMax bounds how long a supervision message can hold a conversation's pushes.
	superviseHoldMax = 2 * time.Hour
)

// Do snapshot I/O outside the book and relay locks. A failed or incomplete
// read cannot authorize replacing an incomparable pending or taken key.
func (s *Service) verifyStop(g supervisequeue.Signal, other string) bool {
	if supervisequeue.MayReplaceStop(g.Key, other, nil, false) || supervisequeue.StaleStop(g.Key, other, nil) {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false
	}
	_, holds := s.checkedAllStopped(context.Background(), t, g)
	return holds
}

// breakerNote is g's circuit-breaker fallback note in language (answerLanguage), or "" when it has none.
func breakerNote(g supervisequeue.Signal, language string) string {
	if b := g.Breaker; b != nil {
		return prompts.RenderBreakerNote(prompts.BreakerNote{Language: language, Kind: b.Kind, Tool: b.Tool,
			Rounds: b.Rounds, Reason: b.Reason})
	}
	return g.BreakerNote
}

const (
	supervisionUser = "user"
)

type superviseBook struct {
	parkWatchAsking sync.Mutex   // serialize watch approval cards across reviews
	progress        progressBook // progress watches have their own lock (supervise_progress.go)
	routingMu       sync.RWMutex // moves and card creation exclude routing/delivery; ordinary deliveries may run concurrently
	askTickMu       sync.Mutex   // one askTick pass at a time: a refusal starts a pass of its own beside the tick (#38697)
	mu              sync.Mutex
	writeMu         sync.Mutex // one ledger write at a time (updateSupervision)
	sentinelMu      sync.Mutex // serializes read-modify-write of the #18675 sentinel recovery budget document
	// sentinelMem is the process-memory fallback for the sentinel budget when the Service has no Store
	// (storeless build). The published map is treated as immutable after publication: loadSentinelRecovery
	// copies it under the atomic pointer and mutateSentinelDoc builds a new map and publishes it via save, so a
	// lock-free sweep read cannot race an off-loop nudge worker's settlement write under `go test -race`
	// (#19627 ARK R10 P2, inline 4813936924). sentinelMu still serializes the load-mutate-save RMW.
	sentinelMem atomic.Pointer[sentinelRecoveryDoc]
	// sentinelInflight tracks tasks whose bounded nudge delivery (a stopped-agent resume can take minutes plus
	// compaction) is running on a worker goroutine, so a later 30 s sweep does not dispatch a duplicate attempt while
	// the first delivery is still out (#19627 ARK R6 P2). Guarded by sentinelInflightMu; sentinelWg drains the
	// workers (tests wait on it at cleanup).
	sentinelInflightMu  sync.Mutex
	sentinelInflight    map[string]struct{}
	sentinelWg          sync.WaitGroup
	roundEpochs         map[string]uint64 // by todo, protected by writeMu; distinguishes a new round from a scope's state reset
	digestMu            sync.Mutex        // one whole digest, including todo and durable-pending restoration; teardown drains it
	stopScans           supervisequeue.StopScans
	dedupMu             sync.Mutex // serializes digest reservations and delivery
	dedup               map[string]superviseFingerprint
	saving              map[string]bool
	lastStopReservation time.Time // monotonic delivery generation under dedupMu
	// failedBatchMu serializes the durable leader-failure cooldown document. failedBatches is its memory-only
	// fallback when this manager has no store; failedBatchesLoaded says whether deferred members were restored.
	failedBatchMu       sync.Mutex
	failedBatches       failedStartBatchDoc
	failedBatchesLoaded bool
	pending             map[string]supervisequeue.Signal // by todo|kind
	retiring            supervisequeue.PendingRetirements[supervisequeue.Signal]
	pendingLoadMu       sync.Mutex                         // one durable pending restoration at a time
	pendingLoaded       bool                               // the durable pending has been merged into pending
	sent                map[string]string                  // todo|kind → the key last told
	taken               map[string]string                  // todo|kind → the key a running digest took and has not marked sent yet (#17838)
	heldBack            supervisequeue.HeldBack            // the to-dos signalAgain held a signal back for in this pass
	asks                map[string]string                  // todo → what its agent last asked (InteractionRaised)
	last                time.Time                          // when the last supervision message went out
	queued              map[string][]supervisequeue.Signal // conversation → the signals of the message still waiting in its queue
	batch               map[string]time.Time               // conversation → its routine batch's first-signal deadline
	// legacyBackground: relay.LegacyKey(conversation, todo) → an old notice reached this background conversation,
	// so it may finish that task. the relay ledger keeps the same grant across manager restarts.
	legacyBackground map[string]bool
	batchInterval    time.Duration         // last scheduled optional interval, to release it when disabled
	rounds           supervisequeue.Rounds // how often each conversation is followed up
	told             map[string]time.Time  // conversation → last accepted supervision message
	todoTold         map[string]time.Time  // conversation + to-do → last wake carrying that to-do's routine news (digest on)
	timer            *time.Timer
	timerAt          time.Time
	lastOutageSince  time.Time              // monotonic outage-episode anchor for distinct recovery digest keys (#13158)
	stopped          bool                   // set by stopSuperviseTimers under mu; stops timer callbacks and prevents re-arming
	off              supervisionOff         // the automatic-supervision switch's memory (supervise_switch.go)
	resuming         map[[2]string]struct{} // fingerprints of offline leader sends in flight, under dedupMu
	// staleTodoMu guards lastStaleSweep. It is only an I/O throttle; durable per-phase delivery dedup lives in
	// dedup/supervision_dedup and therefore survives restarts and manager replacement.
	staleTodoMu    sync.Mutex
	lastStaleSweep time.Time
	staleOwnerMu   sync.Mutex // serializes the durable per-phase owner-notice ledger
	// noMainSince is when digests started leaving signals waiting for a main conversation (zero: the last one left none
	// waiting), noMainLogged when that was last logged (sendDigest).
	noMainSince, noMainLogged time.Time
	absenceStreaks            taskapp.AbsenceStreaks // consecutive watches confirming a soft list absence per side (#33509)
	holds                     map[string]supervisionHold
	holdsLoaded, holdsDirty   bool
	retirements               supervisequeue.Retirements
	activeHolds               map[string]map[time.Time]supervisionHold
	pendingHolds              map[string]map[string]pendingSupervisionHold
	// endedUncertainHolds keeps an unconfirmed delivery's removed pending hold for the rest of this process.
	// Unlike the persisted holds it cannot survive a restart; it prevents the finish tool from treating that exact
	// just-ended turn as an ordinary conversation before a newer turn starts.
	endedUncertainHolds map[string]supervisionHold
	stallsHandled       map[string]handledStall
	// failSeen: tasks whose failed start a supervision message carried, when, and for which conversation
	// (start_remedy.go remedyTurnEnded)
	failSeen      map[string]failSeen
	retryReceipts supervisequeue.RetryReceipts
	// closeoutScanned bounds startup reconciliation; durable Automatic.Turn prevents replay across restarts.
	closeoutScanned map[string]bool
	// lines are the reports being paraphrased for the Progress row (reports.go; the tests wait on them), paced
	// by reportLines.
	lines       sync.WaitGroup
	reportLines reportline.Lines
	// inboxReminders answers the Inbox's side of a queued reminder's recheck (supervise_digest.go); the Inbox module
	// sets it when it registers (inbox_module.go), before any digest runs.
	inboxReminders inboxReminderReader
	// investigationWakes bounds repeated supervisor wakes when owner Pass/Close/Delete
	// hits the same unconfirmed or stale investigation findings version. Protected by mu.
	investigationWakes  map[string]investigationWakeRecord
	closeoutRejectSweep closeoutgate.SweepThrottle
}

const closeoutRejectSweepEvery = time.Minute

type investigationWakeRecord struct {
	key string
	at  time.Time
	seq uint64
}

func (b *superviseBook) init() {
	if b.pending == nil {
		b.pending, b.sent, b.asks = map[string]supervisequeue.Signal{}, map[string]string{}, map[string]string{}
		b.legacyBackground = map[string]bool{}
		b.retiring = supervisequeue.PendingRetirements[supervisequeue.Signal]{}
	}
	if b.failSeen == nil {
		b.failSeen = map[string]failSeen{}
	}
	if b.batch == nil {
		b.batch = map[string]time.Time{}
	}
	if b.todoTold == nil {
		b.todoTold = map[string]time.Time{}
	}
	if b.taken == nil {
		b.taken = map[string]string{}
	}
}

// Allow a handoff to repeat only this stretch. The caller holds supervise.mu.
func (b *superviseBook) forgetToldLocked(g supervisequeue.Signal) {
	if b.sent[g.ID()] == g.Key {
		delete(b.sent, g.ID())
	}
	if b.taken[g.ID()] == g.Key {
		delete(b.taken, g.ID())
	}
}

// Merge durable and local signals once, after retracting provisional starts. Retry unreadable snapshots.
func (s *Service) restoreSupervisePending(ctx context.Context) {
	b := &s.supervise
	b.mu.Lock()
	loaded := b.pendingLoaded
	b.mu.Unlock()
	if loaded {
		return
	}
	if !s.retractToldStartUnknowns(ctx) {
		s.retrySupervisionSoon()
		return
	}
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.mu.Lock()
	loaded = b.pendingLoaded
	b.mu.Unlock()
	if loaded {
		return
	}
	// A crash between an older queue write and its ACK could leave both. The exact queued stretch wins, even after
	// the shorter deduplication window has expired; it must not be restored for a second queue admission.
	r, ok := s.relays.RestoreSignals(ctx, s.signalMachines(ctx), s.tasks.replyWaits.RetireMerged)
	if !ok {
		s.retrySupervisionSoon()
		return
	}
	var wakeKeys []string
	for _, g := range slices.Concat(r.Queued, slices.Collect(maps.Values(r.Pending))) {
		if g.Kind == supervisequeue.SigAgentSendReplies {
			wakeKeys = append(wakeKeys, g.Key)
		}
	}
	s.tasks.replyWaits.ObserveRestored(wakeKeys, r.Rekeyed)
	verified := map[string]string{}
	for id, saved := range r.Pending {
		if saved.Kind == supervisequeue.SigAllStopped {
			b.mu.Lock()
			local := b.pending[id]
			b.mu.Unlock()
			if local.Key != "" && s.verifyStop(local, saved.Key) {
				verified[id] = local.Key
			}
		}
	}
	b.mu.Lock()
	b.init()
	now := time.Now()
	for id, g := range r.Pending {
		to, until, urg, hasMeta := s.writerLease.Handover().ConsumeSuperviseMeta(id, now)
		if cur, newer := b.pending[id]; newer && (g.Kind != supervisequeue.SigAllStopped || supervisequeue.MayReplaceStop(cur.Key, g.Key, g.PendingPredecessors, verified[id] == cur.Key)) {
			b.pending[id] = cur.MergeWait(g)
		} else {
			if hasMeta {
				g.BatchTo, g.BatchUntil, g.DigestUrgency = to, until, urg
			}
			b.pending[id] = g
		}
	}
	b.pendingLoaded = true
	if len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
	b.mu.Unlock()
}

// signalMachines are the names of today of the computers the saved signals name, by the name they have there.
func (s *Service) signalMachines(ctx context.Context) map[string]string {
	names := map[string]string{}
	v, _ := s.relays.ReadSignals(ctx)
	note := func(g supervisequeue.Signal) {
		if g.Machine != "" {
			names[g.Machine] = s.canonical(g.Machine)
		}
	}
	for _, g := range v.Pending {
		note(g)
	}
	for _, signals := range v.Digests() {
		for _, g := range signals {
			note(g)
		}
	}
	return names
}

// Use the CAS winner for both dispatch and its timer.
func (s *Service) savedStop(g supervisequeue.Signal) supervisequeue.Signal {
	if v, ok := s.relays.ReadSignals(context.Background()); ok {
		if saved := v.Pending[g.ID()]; saved.Key != "" {
			return saved
		}
	}
	return g
}

// Require a matching durable row before sending or acknowledging any member of the digest.
func (s *Service) supervisePendingDurably(list []supervisequeue.Signal) bool {
	for _, g := range list {
		if _, valid := s.agentSendReplyStillValid(g, false); !valid {
			return false
		}
	}
	if s.store() == nil {
		return true
	}
	v, ok := s.relays.ReadSignals(context.Background())
	return ok && !slices.ContainsFunc(list, func(g supervisequeue.Signal) bool {
		cur, waits := v.Pending[g.ID()]
		return !waits || cur.Key != g.Key || !cur.SameJobWake(g)
	})
}

// Under supervise.mu for stops, apply the very same intent to both books.
func (s *Service) retirePending(list []supervisequeue.Signal) bool {
	for _, g := range list {
		if g.Kind == supervisequeue.SigAllStopped {
			supervisequeue.AckPending(s.supervise.pending, []supervisequeue.Signal{g})
		}
	}
	saved, err := s.relays.SettleSignals(context.Background(), list)
	if err != nil {
		return false
	}
	// Whoever settles stops holds supervise.mu, so nobody saw a book of pending signals that is behind the saved one.
	if b := &s.supervise; slices.ContainsFunc(list, supervisequeue.Signal.IsStop) {
		b.init()
		supervisequeue.PublishRetirements(b.pending, saved, list, supervisequeue.Signal.Identity, supervisequeue.Signal.IsStop, supervisequeue.Signal.SameStopOwner, b.forgetToldLocked)
	}
	return true
}

func (s *Service) ackSupervisePending(list []supervisequeue.Signal) {
	if len(list) == 0 {
		return
	}
	b := &s.supervise
	stops := slices.ContainsFunc(list, supervisequeue.Signal.IsStop)
	if stops {
		b.mu.Lock()
	}
	if !s.retirePending(list) {
		for _, g := range list {
			if g.Kind == supervisequeue.SigAllStopped {
				at := time.Now().Add(s.superviseTimings().urgent)
				b.retiring.Defer(g.ID(), g.Key, g, at)
				s.armDigestLocked(at)
			}
		}
	}
	if stops {
		b.mu.Unlock()
	}
	s.applyReplyWakes(nil, s.tasks.replyWaits.Retire(replyNotices(list), time.Now()))
}

// startUnknownArmed reports whether any durable or in-memory form still needs retraction. The read-only check keeps
// repeated sightings of an already-recognized done session from writing an empty acknowledgment on every sync.
func (s *Service) startUnknownArmed(g supervisequeue.Signal) bool {
	exact := func(candidate supervisequeue.Signal) bool {
		return candidate.Todo == g.Todo && candidate.Kind == g.Kind && candidate.Key == g.Key
	}
	pendingMatch := func(candidate supervisequeue.Signal) bool {
		return exact(candidate) || slices.Contains(candidate.PendingPredecessors, g.Key)
	}
	b := &s.supervise
	b.mu.Lock()
	armed := pendingMatch(b.pending[g.ID()])
	for _, queue := range b.queued {
		for _, candidate := range queue {
			armed = armed || exact(candidate)
		}
	}
	b.mu.Unlock()
	if armed {
		return true
	}
	v, ok := s.relays.ReadSignals(context.Background())
	if !ok || pendingMatch(v.Pending[g.ID()]) {
		return true // also when the store is unreadable: it cannot prove that retraction is a no-op
	}
	for _, queue := range v.Queues {
		for _, msg := range queue {
			signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
			// A legacy text queue has no structured key: only its unambiguous provisional-start text is retractable.
			if !structured && relay.LegacyStartUnknownMessage(msg.Text, g.Todo) || slices.ContainsFunc(signals, exact) {
				return true
			}
		}
	}
	return s.tasks.turns.UnknownSignalArmed(g.Todo, g.Kind, g.Key)
}

// retractStartUnknown retires the provisional start result once its exact session has been linked. A newer unjudged
// stop on the same task has another key and remains pending; queued mixed digests keep and regather their other signals.
func (s *Service) retractStartUnknown(ctx context.Context, todoID string) bool {
	return s.retractStartUnknowns(ctx, []string{todoID})
}

// retractStartUnknowns serializes a whole confirmation batch with durable restoration and digest admission. Otherwise
// restoreSupervisePending can snapshot the old outbox before cleanup and insert that snapshot after it, or a digest can
// slip between two confirmed ids. pendingLoadMu precedes dedupMu, matching simulateSupervisionRestart.
func (s *Service) retractStartUnknowns(ctx context.Context, todoIDs []string) bool {
	b := &s.supervise
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	for _, todoID := range todoIDs {
		if !s.retractStartUnknownLocked(ctx, todoID) {
			return false
		}
	}
	return true
}
func (s *Service) retractStartUnknownLocked(ctx context.Context, todoID string) bool {
	g := supervisequeue.Signal{Todo: todoID, Kind: supervisequeue.SigUnjudged, Key: "start-unknown@" + todoID}
	// sendDigest holds dedupMu through queueDigest. Confirmation therefore either precedes a new digest's snapshot or
	// waits for its queue admission and retracts that message too; a post-confirmation queue cannot slip between them.
	if !s.startUnknownArmed(g) {
		return true
	}
	// Persist the exact ledger receipt before discarding every other durable form. A read/write failure leaves the
	// outbox, queue and in-memory signal available for a later exact-session sync or watchTurn to retry.
	if !s.tasks.turns.ConfirmTold(ctx, turnReceipts([]supervisequeue.Signal{g}), turns.Batch{}) {
		return false
	}
	s.retractSuperviseSignalLocked(g)
	return true
}

// retractSuperviseSignalLocked removes exactly g from pending and queue-admitted supervision. The caller holds
// dedupMu, so no new digest can be admitted between the key scan and the queue write. unsent: a queued message that
// carried g left its queue before any send of it began, and none whose send is under way or in doubt carried it too.
func (s *Service) retractSuperviseSignalLocked(g supervisequeue.Signal) (unsent bool) {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	supervisequeue.AckPending(b.pending, []supervisequeue.Signal{g})
	for to, queue := range b.queued {
		found := false
		for _, candidate := range queue {
			found = found || candidate.Todo == g.Todo && candidate.Kind == g.Kind && candidate.Key == g.Key
		}
		if found {
			b.setQueuedLocked(to, nil)
		}
	}
	b.mu.Unlock()
	// Queue removal, exact outbox acknowledgment and regathering the rest share each relay-state write. Do not hold
	// supervise.mu across that I/O; a newer durable stretch with the same id wins over anything regathered here.
	left, open, replay := s.relays.RetractSignal(context.Background(), g)
	b.mu.Lock()
	for id, candidate := range replay {
		if _, exists := b.pending[id]; !exists {
			b.pending[id] = candidate
		}
	}
	if len(b.pending) > 0 {
		s.scheduleDigestLocked(time.Now())
	}
	b.mu.Unlock()
	return left > 0 && open == 0
}

// turnSaid projects the facts of one signal the ledger reads, without judging whether it is suppressed.
func turnSaid(g supervisequeue.Signal) turns.Said {
	receipt := turns.NewReceipt(g.Todo, g.Kind, g.Key, g.Recipient, g.To)
	return turns.NewSaid(receipt, g.Machine, g.Session, g.Kind == supervisequeue.SigIdle, g.TurnTime(), g.TurnScoped())
}

// turnSaidBatch projects the delivery batch NoticeSuppressed reads for its queued-notice exception.
func turnSaidBatch(list []supervisequeue.Signal) []turns.Said {
	batch := make([]turns.Said, len(list))
	for i := range list {
		batch[i] = turnSaid(list[i])
	}
	return batch
}

// turnReceipts projects the expanded turn receipts of list and one unexpanded Said per original signal.
func turnReceipts(list []supervisequeue.Signal) turns.Batch {
	receipts := make([]turns.Receipt, 0, len(list))
	scopes := make([]turns.Said, 0, len(list))
	for _, g := range list {
		if g.Kind == supervisequeue.SigOutageRecovery && g.Outage != nil {
			for _, tk := range g.Outage.TurnKeys {
				receipts = append(receipts, turns.NewReceipt(g.Todo, tk.Kind, tk.Key, "", ""))
			}
		} else if g.TurnSignalKind() {
			receipts = append(receipts, turns.NewReceipt(g.Todo, g.Kind, g.Key, g.Recipient, g.To))
		}
	}
	for _, g := range list {
		scopes = append(scopes, turnSaid(g))
	}
	return turns.NewBatch(receipts, scopes)
}

// turnNotice projects the persisted turn-signal fields the ledger stores, with the delivery target passed separately.
func turnNotice(g supervisequeue.Signal) turns.TurnSignal {
	return turns.TurnSignal{
		Kind: g.Kind, Key: g.Key, Machine: g.Machine, Session: g.Session, Recipient: g.Recipient, Detail: g.Detail, Handoff: g.Handoff,
		JudgeDown: g.JudgeDown, Unfinished: g.Unfinished, Unlinked: len(g.Unlinked) > 0,
	}
}

// retractSupervisedIdle retires every idle stretch and prior-turn report that exists when an agent resumes. The
// turn-ledger receipt lands before any other durable form is discarded, so a restart cannot replay an idle or stale
// report that was only recorded there. A later signal has a new key and stays pending; mixed queue messages keep and
// regather their unrelated signals. False leaves every durable form available for retry when the ledger cannot be
// read or written. What still waited is kept as taken back, not as told (turns.TurnSignal.TakenBack): a start heard late
// leaves the same turn at rest, and its judgment, put back, tells the supervisor what nobody got (#42491).
func (s *Service) retractSupervisedIdle(ctx context.Context, t Todo) bool {
	mid, sid := codereview.TurnStartSourceFrom(ctx) // the agent whose turn started (taskWorking)
	return s.retractSupervisedTurnSignals(ctx, t.ID, supervisequeue.StartRetraction(supervisequeue.ScopedTurnAgent(len(t.Agents), s.canonical(mid), sid)))
}

// retractSupervisedTurnSignals retracts pending/queued/outbox supervisequeue.SigIdle and turn-scoped supervisequeue.SigReport signals for todoID
// belonging to the prior/same turn, as r says (supervisequeue.TurnRetraction.Retires): a directive's retraction only
// those emitted at or before its cutoff, so newer reports emitted after the supervisor directive stay pending; a start's
// (working resume) not the reports emitted after their agent's latest directive whose turn has not yet ended. One for
// one agent leaves what the task's other agents said (#48903).
func (s *Service) retractSupervisedTurnSignals(ctx context.Context, todoID string, r supervisequeue.TurnRetraction) bool {
	b, fromDirective := &s.supervise, r.Directive()
	// A restore holds pendingLoadMu from its durable snapshot through insertion. Take it before dedupMu, matching
	// retractStartUnknowns and simulateSupervisionRestart, so an older snapshot cannot land after this retraction.
	b.pendingLoadMu.Lock()
	defer b.pendingLoadMu.Unlock()
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	// One read-only ledger snapshot under L; everything after reads only it, never the ledger again.
	basis, ok := s.tasks.turns.RetractionBasis(ctx, todoID)
	if !ok {
		return false
	}
	ledgerSig := basis.Notice()
	shouldRetract := func(g supervisequeue.Signal) bool {
		if g.Todo != todoID {
			return false
		}
		said := turnSaid(g)
		agent, repAt := basis.Agent(said), g.TurnTime()
		return r.Retires(g.TurnScoped().Of(agent), g.Kind == supervisequeue.SigIdle && !g.DecisionHandback(), g.SupervisorFollowUp(), func() bool {
			// On working resume, preserve a report emitted AFTER a supervisor directive if no turn has ended since
			// that report (e.g. a delayed taskWorking callback for the turn initiated by the directive).
			directiveAt := basis.DirectiveAt(agent)
			return !directiveAt.IsZero() && repAt.After(directiveAt) && !basis.Ended(agent, repAt)
		})
	}
	type signalRef struct {
		id  string
		key string
	}
	collected := map[signalRef]supervisequeue.Signal{}
	collect := func(g supervisequeue.Signal) bool {
		if shouldRetract(g) {
			collected[signalRef{id: g.ID(), key: g.Key}] = g
			return true
		}
		return false
	}
	if ledgerSig != nil {
		collect(supervisequeue.Signal{Todo: todoID, Kind: ledgerSig.Kind, Key: ledgerSig.Key, Machine: ledgerSig.Machine, Session: ledgerSig.Session, Recipient: ledgerSig.Recipient})
	}
	// waits are the signals that still gather: no digest took them, so no send of them is under way (a digest holds
	// dedupMu, a leader's send in the background keeps its signals out of pending). Before the durable pending is
	// merged nothing was sent by this manager, and the stored signals say the same.
	waits, rest := map[[2]string]bool{}, []supervisequeue.Signal(nil) // rest: what the struck messages tell besides
	b.mu.Lock()
	gathers := !b.pendingLoaded
	for _, g := range b.pending {
		waits[[2]string{g.Kind, g.Key}] = collect(g) || waits[[2]string{g.Kind, g.Key}]
	}
	for _, queue := range b.queued {
		for _, g := range queue {
			collect(g)
		}
	}
	b.mu.Unlock()
	if v, ok := s.relays.ReadSignals(context.Background()); ok {
		for _, g := range v.Pending {
			waits[[2]string{g.Kind, g.Key}] = collect(g) && gathers || waits[[2]string{g.Kind, g.Key}]
		}
		for _, queue := range v.Queues {
			for _, msg := range queue {
				signals, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
				if !structured && relay.LegacyIdleMessage(msg.Text, todoID) {
					collect(supervisequeue.Signal{Todo: todoID, Kind: supervisequeue.SigIdle, Key: "legacy-idle@" + todoID, At: msg.At})
				}
				rest = append(rest, supervisequeue.StruckRest(signals, collect)...)
			}
		}
	}
	refs := make([]signalRef, 0, len(collected))
	for ref := range collected {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(a, b signalRef) int {
		if c := strings.Compare(a.id, b.id); c != 0 {
			return c
		}
		return strings.Compare(a.key, b.key)
	})
	var old, told, back []supervisequeue.Signal
	for _, ref := range refs {
		g := collected[ref]
		old = append(old, g)
		if isTold, isBack := supervisequeue.RetractedStop(fromDirective, waits[[2]string{g.Kind, g.Key}], ledgerSig != nil && ledgerSig.TakenBack && taskapp.TurnSignalMatches(ledgerSig.Kind, ledgerSig.Key, ledgerSig.Recipient, g.Kind, g.Key, g.Recipient, g.To)); isBack {
			back = append(back, g)
		} else if isTold {
			told = append(told, g)
		}
	}
	if !s.tasks.turns.ConfirmTold(ctx, turnReceipts(told), turnReceipts(back)) {
		return false
	}
	back = back[:0]
	for _, g := range old {
		if s.retractSuperviseSignalLocked(g) && !fromDirective {
			back = append(back, g)
		}
	}
	if len(back)+len(rest) > 0 {
		// Queued where a restart keeps it counted as told: taken out before any send began, nobody got it. Its
		// reservation in the deduplication history goes first, or the same words would count as said when the
		// judgment is put back; while that cannot be written the stop stays told, as the ledger has it. So it is
		// with the rest of a struck message, which is gathered again: what another agent or another task said.
		if err := s.forgetWithdrawnStops(ctx, back, rest...); err != nil {
			s.logf("task %s: could not release its queued stop's deduplication entry; it stays told: %v", todoID, err)
		} else if !s.tasks.turns.ConfirmWithdrawal(ctx, turnReceipts(back)) {
			s.logf("task %s: could not note that its queued stop was taken back; it stays told", todoID)
		}
	}
	return true
}

// retractToldStartUnknowns runs before restoreSupervisePending takes its snapshot. Taking the same
// pendingLoadMu → dedupMu order as every other retraction keeps a concurrent restore or digest from reinserting it.
func (s *Service) retractToldStartUnknowns(ctx context.Context) bool {
	ids, ok := s.tasks.turns.ToldStartUnknownIDs(ctx)
	return ok && s.retractStartUnknowns(ctx, ids)
}

// retractConfirmedStartUnknowns reconciles every start whose exact outcome is already known before a session-list
// drain or digest can deliver an old signal. A persisted told receipt is confirmation even when the task Agent is
// listed by another computer or no relay message is queued; a non-offline creation id also confirms before the
// asynchronous auto-link write. False holds the drain so an unreadable relay or ledger cannot get a second chance to
// deliver the stale start result before retraction.
func (s *Service) retractConfirmedStartUnknowns(ctx context.Context, sessions []proto.Session) bool {
	if !s.relays.EnsureLoaded(context.Background()) {
		return false // drainRelays must not get a second, successful read before retraction.
	}
	ids, ok := s.tasks.turns.ToldStartUnknownIDs(ctx)
	if !ok {
		return false
	}
	confirmed := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		confirmed[id] = struct{}{}
	}
	for _, session := range sessions {
		if session.Status == proto.StatusOffline {
			continue
		}
		if id := session.CreationID(); id != "" {
			confirmed[id] = struct{}{}
		}
	}
	ids = ids[:0]
	for id := range confirmed {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return s.retractStartUnknowns(ctx, ids)
}

// replaceSupervisePending atomically turns an undelivered leader signal into the escalation that replaces it.
func (s *Service) replaceSupervisePending(old, next supervisequeue.Signal) {
	s.relays.ReplaceSignal(context.Background(), old, next)
}

// forgetSupervisePending removes signals answered or silenced elsewhere, whether or not they were restored in memory.
// A working/review sweep calls this even when the outbox has no matching entry; do not turn those no-ops into writes.
func (s *Service) forgetSupervisePending(keys ...string) {
	s.relays.DropSignalIDs(context.Background(), keys, "")
}
func forgetPendingLocked(s *Service, keys ...string) {
	supervisequeue.DeletePendingSlots(s.supervise.pending, keys...)
	s.forgetSupervisePending(keys...)
}

// forgetSupervisePendingPrefix removes any durable outbox entries whose signal id begins with prefix.
func (s *Service) forgetSupervisePendingPrefix(prefix string) {
	s.relays.DropSignalIDs(context.Background(), nil, prefix)
}

// superviseTimings are how supervision messages gather and space out (Service.superviseTimes; a zero field: the
// package's superviseGather, superviseEvery or superviseUrgentEvery).
type superviseTimings struct {
	gather, every, urgent time.Duration
	// cooldown: how long routine signals for a conversation wait after a supervision message went to it (zero:
	// routineCooldown's default).
	cooldown time.Duration
}

// superviseTimings are s's own timings, the package's for each one it does not set. Tests set them on their Service
// (SetSuperviseTimings as it is made), so that a digest timer left over from one test never reads another test's.
func (s *Service) superviseTimings() superviseTimings {
	p := s.superviseTimes
	if p.gather <= 0 {
		p.gather = superviseGather
	}
	if p.every <= 0 {
		p.every = superviseEvery
	}
	if p.urgent <= 0 {
		p.urgent = superviseUrgentEvery
	}
	return p
}

// digestWait is how long until the pending signals are due (false: none): most wait p.gather after they came, and
// p.every after the last message (last; zero: none yet), except an immediate one (relay.SignalClass: Return or Decision).
func digestWait(now, last time.Time, pending []supervisequeue.Signal, p superviseTimings) (time.Duration, bool) {
	return digestWaitWithUrgency(now, last, pending, p, false)
}

// The legacy scheduler ignores cached urgency verdicts when the digest policy is off.
func digestWaitWithUrgency(now, last time.Time, pending []supervisequeue.Signal, p superviseTimings, digestEnabled bool) (time.Duration, bool) {
	var due supervisequeue.DigestDue
	var cooldown time.Time
	if !last.IsZero() {
		cooldown = last.Add(p.every)
	}
	for _, g := range pending {
		atOnce := relay.SignalClass(g).AtOnce() || (digestEnabled && relay.DigestAtOnce(g))
		due.Add(g.GatherAt(p.gather), g.RetryHold.Due(g.NotBefore), cooldown, g.BatchUntil, atOnce)
	}
	return due.Wait(now)
}

// Schedule a newly observed stretch unless it was already told.
func (s *Service) signal(g supervisequeue.Signal) {
	if s.interceptAgentWaitReview(g) {
		return
	}
	s.signalReplacing(nil, g)
}

// signalReplacing records g and, when old is still pending, atomically replaces that older stretch in the outbox.
// It reports whether the outbox write succeeded, or for one that only asks (askOnly) whether it would be added.
func (s *Service) signalReplacing(old *supervisequeue.Signal, g supervisequeue.Signal) bool {
	if !s.supervisionAllowed(context.Background(), g) {
		return false // the mode drops it (off, or a routine check under outcomes): nothing is gathered, scheduled or told (supervise_switch.go)
	}
	if g.Todo != "" {
		if t, ok := s.todoNow(g.Todo); ok && s.reporterStopped(context.Background(), t.Origin) {
			return false // /stop silences the reporting task's notices on every route until the user speaks again (#3308)
		}
	}
	if g.Level() == supervisequeue.SupervisionInfo && g.Kind != supervisequeue.SigParkedSummary {
		return false // Progress is already recorded on the task card; it never wakes the assistant.
	}
	if g.Machine != "" {
		g.Machine = s.canonical(g.Machine)
	}
	if g.At.IsZero() {
		g.At = time.Now()
	}
	if g.Rewound.IsZero() {
		if _, dealt := s.tasks.turns.SignalNotice(context.Background(), turnSaid(g), g.QueuedCopy); dealt {
			return false
		}
	}
	s.restoreSupervisePending(context.Background())
	g, allowed := s.taskResultReviewSignal(context.Background(), g)
	if !allowed {
		return false
	}
	b := &s.supervise
	if g.TurnSignalKind() && !g.Handoff && g.Rewound.IsZero() {
		if told, held := s.tasks.turns.RegisterSignal(g.Todo, g.To, turnNotice(g)); told {
			// How its turn ended was told already, by this manager or by the one before a restart (task_turns.go).
			b.mu.Lock()
			b.init()
			b.sent[g.ID()] = g.Key
			b.mu.Unlock()
			return false
		} else if held {
			return false // still owed: told once the ledger has it
		}
	}
	stopM, stopS := g.Machine, g.Session
	if g.TurnSignalKind() && !g.Handoff && g.Todo != "" && (stopM == "" || stopS == "") {
		stopM, stopS, _ = s.noticeTurnSource(context.Background(), g)
	}
	return s.queueSignalReplacing(old, g, stopM, stopS)
}

// queueSignal only adds a validated signal to the in-memory digest. It does not change the turn ledger.
func (s *Service) queueSignal(g supervisequeue.Signal) {
	s.queueSignalReplacing(nil, g, g.Machine, g.Session)
}

// Wait briefly for a turn-end signal so it and the report can share a single digest entry.
var reportStopHold = 2 * time.Minute

// activeAutoReviewDeadlines returns effective deadlines for todos with an actively running auto-review.
// Callers MUST invoke this before locking s.supervise.mu (lock order: todos.mu -> supervise.mu).
func (s *Service) activeAutoReviewDeadlines(now time.Time, fallbackTimeout time.Duration) map[string]time.Time {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var out map[string]time.Time
	for id, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Supervision == nil || t.Supervision.AutoReview == nil {
			continue
		}
		a := t.Supervision.AutoReview
		if !codereview.IsActivelyRunning(a.State, a.StartedAt, a.DeadlineAt, now, fallbackTimeout) {
			continue
		}
		until := a.DeadlineAt
		if until.IsZero() {
			until = a.StartedAt.Add(fallbackTimeout)
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[id] = until
	}
	return out
}
func (s *Service) holdDoneReportForAutoReview(todoID string, until time.Time) {
	if todoID == "" || until.IsZero() {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	var updated []string
	for id, g := range b.pending {
		if g.Todo == todoID && g.DoneReport() && g.NotBefore.Before(until) {
			g.NotBefore = until
			b.pending[id] = g
			updated = append(updated, id)
		}
	}
	if len(updated) > 0 {
		s.relays.HoldReports(context.Background(), updated, until)
	}
	b.mu.Unlock()
}
func (s *Service) dropDoneReportForAutoReview(todoID string) {
	if todoID == "" {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	for id, g := range b.pending {
		if g.Todo == todoID && g.DoneReport() {
			delete(b.pending, id)
		}
	}
	s.relays.DropDoneReport(context.Background(), todoID)
	b.mu.Unlock()
}

func (s *Service) releaseScopeFor(g supervisequeue.Signal, turn bool) (supervisequeue.ReportReleaseScope, string) {
	if g.Todo == "" || !turn && (g.Kind != supervisequeue.SigReview || g.Recipient != "") {
		return supervisequeue.ReportReleaseScope{}, ""
	}
	t, ok := s.todoNow(g.Todo)
	var supervisor, soleM, soleS string
	if ok && g.Kind == supervisequeue.SigReview && g.Recipient == "" && t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
	}
	if ok && len(t.Agents) == 1 {
		soleM, soleS = s.canonical(t.Agents[0].MachineID), t.Agents[0].SessionID
	}
	return supervisequeue.NewReportReleaseScope(ok, len(t.Agents), soleM, soleS), supervisor
}

// queueSignalReplacing also removes the older stretch it supersedes from the durable outbox.
func (s *Service) queueSignalReplacing(old *supervisequeue.Signal, g supervisequeue.Signal, stopM, stopS string) bool {
	if !s.supervisionAllowed(context.Background(), g) {
		return false // the same for a signal that skipped signal (supervise_switch.go)
	}
	if g.Kind != supervisequeue.SigAsk {
		g = s.currentSupervisorSignal(g)
	}
	turn := g.TurnSignalKind() && !g.Handoff
	releaseScope, currentSupervisor := s.releaseScopeFor(g, turn)
	if g.Machine != "" {
		g.Machine = s.canonical(g.Machine)
	}
	if g.At.IsZero() {
		g.At = time.Now()
	}
	b := &s.supervise
	verified := ""
	if g.Kind == supervisequeue.SigAllStopped {
		cfg := s.settings(context.Background())
		g.RetryHold = g.RetryHold.RememberRoute(g.To, cfg.BackgroundSupervisor)
		b.mu.Lock()
		other := cmp.Or(b.pending[g.ID()].Key, b.taken[g.ID()], b.sent[g.ID()])
		b.mu.Unlock()
		if s.verifyStop(g, other) {
			verified = other
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	var valid bool
	if g, valid = s.agentSendReplyStillValid(g, false); !valid {
		return false // a newer send registered before this completed batch reached the gather
	}
	if g.Kind == supervisequeue.SigReport && g.GenerationKey == "" {
		if v, ok := s.relays.ReadSignals(context.Background()); ok {
			g.GenerationKey = supervisequeue.ReportGeneration(g.Todo, g.ID(), g.Key, func(id string) (string, bool) {
				cur, ok := v.Pending[id]
				if !ok || cur.Key == g.Key {
					return cur.Key, false
				}
				_, waiting := b.pending[id]
				return cur.Key, !waiting || supervisequeue.BoundReport(s.store(), superviseDedupKey, v.Open(), cur.Todo, id, cur.Key, cur.At, readFingerprint)
			})
		} else {
			_, g.GenerationKey = supervisequeue.EventFingerprint(g.Todo, g.ID(), g.Key)
		}
	}
	// Source-backed events need a durable receipt. Their fingerprints deduplicate delivery even
	// after the digest has dequeued the signal and the source retries its cursor write.
	sourceBacked := g.BgJob != nil || g.Kind == supervisequeue.SigAcceptanceRecheck || g.Kind == supervisequeue.SigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.PREventID != "" || g.InboxForwardFailed()
	current, waits := b.pending[g.ID()]
	other := cmp.Or(current.Key, b.taken[g.ID()], b.sent[g.ID()])
	if g.Kind == supervisequeue.SigAllStopped && !supervisequeue.MayReplaceStop(g.Key, other, current.PendingPredecessors, verified == other) {
		return false
	}
	if g.Untold && waits || !g.Untold && (b.sent[g.ID()] == g.Key || b.taken[g.ID()] == g.Key) && !sourceBacked && g.Key != "" {
		return false // told, or being told by the digest that took it (#17838); or rewound, and its task raised it anew
	}
	if g.AskOnly {
		return true
	}
	var absorbedIDs []string
	if cur, ok := b.pending[g.ID()]; ok {
		if g.Kind == supervisequeue.SigAllStopped && cur.Key == g.Key {
			// An observer may have captured the row before a predecessor ACK.
			g.PendingPredecessors = nil
		}
		g = s.mergeReplyPolicies(cur, g)
		if g.Kind == supervisequeue.SigOutageRecovery && g.Outage != nil {
			g = supervisequeue.JoinOutageRecovery(cur, g)
		} else if g.Kind == supervisequeue.SigFailed {
			if cur.Key != g.Key && cur.NewerFailureThan(g) {
				return false // a restored or delayed old attempt cannot replace the newer pending one
			}
			if cur.Key == g.Key {
				g.At = cur.At // the same failed attempt keeps its queue position and delivery generation
				g.Generation = cmp.Or(g.Generation, cur.Generation)
				g.NotBefore = cmp.Or(g.NotBefore, cur.NotBefore)
			}
		} else if g.Kind == supervisequeue.SigReport {
			// Keep the queue position and the newer report's own timestamp.
			g = supervisequeue.JoinReports(cur, g)
			g.At = cur.At
		} else if g.Key == cur.Key || (g.Kind != supervisequeue.SigParkedSummary && g.Kind != supervisequeue.SigAgentSendReplies) {
			g.At = cur.At // still waiting: it keeps its place; a new summary day or batch keeps its own date
		}
		g = g.MergeWait(cur)
		g.Ask = cmp.Or(g.Ask, cur.Ask)
		if g.Detail == "" && cur.Key == g.Key {
			g.Detail = cur.Detail // the watch's sight of what an event told already
		}
		if len(g.Deliveries) == 0 && cur.Key == g.Key {
			g.Deliveries = cur.Deliveries
		}
		if g.Recipient == "" && cur.Recipient != "" && cur.Key == g.Key &&
			(g.To == "" || g.To == cur.Recipient) &&
			(cur.To == "" || g.To == "" || cur.To == g.To) &&
			(currentSupervisor == "" || currentSupervisor == cur.Recipient) {
			g.Recipient = cur.Recipient
		}
		g = supervisequeue.PreserveIdleHandoff(cur, g)
		g.ParkWake = g.ParkWake || cur.ParkWake
		if g.Kind == supervisequeue.SigInbox {
			if cur.Key != g.Key {
				g = supervisequeue.JoinInbox(cur, g) // more messages before the message went: the newest, with how many came
			} else {
				g.Inbox = cur.Inbox // the same message again: counted once
			}
		}
		if g.Kind == supervisequeue.SigReport && cur.NotBefore.Before(g.NotBefore) {
			g.NotBefore = cur.NotBefore // either report can release the batch
		}
		g.BatchTo, g.BatchUntil = cur.BatchTo, cur.BatchUntil
	} else if g.Kind == supervisequeue.SigOutageRecovery && g.Outage != nil {
		meta := g.Outage.Clone()
		since := meta.Since
		if since.IsZero() {
			since = g.At.UTC()
		}
		if !since.After(b.lastOutageSince) {
			since = b.lastOutageSince.Add(time.Nanosecond)
		}
		b.lastOutageSince = since
		meta.Since = since
		g.Outage = meta
		if g.Key == "" {
			g.Key = outageSignalKey(meta.Provider, since)
		}
		g, absorbedIDs = absorbPendingOutageSiblingLocked(b, g)
	}
	held := supervisequeue.ReleaseHeldReports(b.pending, g.Todo, turn, releaseScope, s.canonical(stopM), stopS, func(cur supervisequeue.Signal) (bool, string, string, string, time.Time) {
		return cur.Kind == supervisequeue.SigReport, cur.Todo, s.canonical(cur.Machine), cur.Session, cur.NotBefore
	}, func(cur supervisequeue.Signal) supervisequeue.Signal { cur.NotBefore = time.Time{}; return cur })
	stale, persisted := false, false
	if g.Kind != supervisequeue.SigAllStopped || b.pendingLoaded {
		g, stale, persisted = s.relays.QueueSignal(context.Background(), g, old, held, absorbedIDs, verified)
	}
	if stale {
		return false
	}
	if g.Kind == supervisequeue.SigAllStopped {
		if persisted {
			original := g.Key
			g = s.savedStop(g)
			stale = original != g.Key
		}
		b.retiring.Supersede(g.ID(), g.Key)
	}
	if !persisted && (g.Kind == supervisequeue.SigAllStopped || !current.RetrySave.IsZero()) {
		g.RetrySave = time.Now().Add(s.superviseTimings().urgent)
	}
	b.pending[g.ID()] = g
	s.scheduleDigestLocked(time.Now())
	return persisted && !stale
}

// releaseHolds lets the signals held for a recipient's turn go once list shows it out of that turn.
func (s *Service) releaseHolds(list []proto.Session) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, g := range b.pending {
		if h, ok := g.RetryHold.Release(list); ok {
			g.RetryHold = h
			if g.DeadlineWake() {
				g.NotBefore = time.Time{}
				s.relays.ReplaceCurrent(context.Background(), map[string]supervisequeue.Signal{id: g})
			}
			b.pending[id] = g
			s.scheduleDigestLocked(time.Now())
		}
	}
}

// defers reports whether g stays pending while another recipient or an urgent signal is delivered.
func (p supervisionDigestPolicy) defers(g supervisequeue.Signal, now time.Time) bool {
	if p.Interval > 0 {
		return relay.WaitsForRound(g) && g.BatchUntil.After(now.Add(time.Second))
	}
	return supervisionBatchDeferred(g, now, p.Enabled)
}

func (p supervisionDigestPolicy) wait(now, last time.Time, list []supervisequeue.Signal, timing superviseTimings) (time.Duration, bool) {
	if p.Interval > 0 {
		var due supervisequeue.DigestDue
		for _, g := range list {
			due.Add(g.GatherAt(timing.gather), g.RetryHold.Due(g.NotBefore), time.Time{}, g.BatchUntil, !relay.WaitsForRound(g))
		}
		return due.Wait(now)
	}
	if p.Enabled {
		return digestWaitForPolicy(now, list, timing)
	}
	return digestWaitWithBatch(now, last, list, timing, p.Batch)
}

// Both the timer and the dispatch check use the same per-key deadlines.
func (s *Service) scheduleDigestLocked(now time.Time) {
	b := &s.supervise
	policy := s.supervisionDigestPolicy(context.Background())
	b.syncBatchInterval(policy.Batch)
	list := slices.Collect(maps.Values(b.pending))
	list = slices.DeleteFunc(list, func(g supervisequeue.Signal) bool {
		if g.RetrySave.IsZero() {
			return false
		}
		if !b.saving[g.ID()] {
			s.armDigestLocked(g.RetrySave)
		}
		return true
	})
	if wait, ok := policy.wait(now, b.last, list, s.superviseTimings()); ok {
		s.armDigestLocked(now.Add(wait))
	}
}

func (s *Service) retryDigestLocked(d time.Duration) {
	s.armDigestLocked(time.Now().Add(d))
}

func (s *Service) armDigestLocked(at time.Time) {
	b := &s.supervise
	if b.stopped || s.runCtx().Err() != nil || !s.autoSupervisionOn(context.Background()) {
		return
	}
	if b.timer != nil {
		if !b.timerAt.After(at) {
			return
		}
		b.timer.Stop()
	}
	b.timerAt = at
	b.timer = time.AfterFunc(time.Until(at), s.runDigestTimer)
}

// runDigestTimer runs a timer-scheduled digest while supervision timers remain active. Checking b.stopped under
// b.digestMu closes the window where a timer fired just before stopSuperviseTimers and would otherwise run after it returns.
func (s *Service) runDigestTimer() {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	b.mu.Lock()
	stopped := b.stopped
	b.mu.Unlock()
	if stopped {
		return
	}
	s.sendDigestLocked(s.runCtx())
}

// stopSuperviseTimers prevents new digest timers from arming, disarms any pending timer, and waits for any in-flight
// digest callback to finish; it drops the report lines waiting for their window the same way. Explicit sendDigest
// calls with a live context still run.
func (s *Service) stopSuperviseTimers() {
	b := &s.supervise
	b.mu.Lock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer, b.timerAt = nil, time.Time{}
	}
	b.mu.Unlock()
	b.digestMu.Lock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer, b.timerAt = nil, time.Time{}
	}
	b.mu.Unlock()
	b.digestMu.Unlock()
	b.reportLines.Stop()
}

// watchSignals are what t and its agents show now that the supervisor should hear of, by their state alone: a task
// waiting for review (told once per review: the turns' ledger keeps that it was told across a restart of the
// assistant, task_turns.go; a review no turn on the ledger raised is told again after one), an
// agent waiting for an answer (at once for a quiet task), working without progress for long, or in any other state
// with nothing new in its transcript for longer still (silentAfter, #5124). Nothing more for a
// task waiting for review or for the user, only that its time came for a parked one, and nothing for one done or not
// supervised. A task nobody works on any more
// is told from what the minute pass found (orphanSignal, tasks_orphan.go), since that asks whether its computers answer.
func watchSignals(t Todo, agents []proto.Session, now time.Time, groups ...superviseGroup) []supervisequeue.Signal {
	v := t.Supervision
	if v == nil || t.DoneAt != nil {
		return nil
	}
	if v.AutoReview != nil && v.AutoReview.State == todobook.AutoRunning {
		return nil
	}
	if signals := supervisorFollowUpSignals(t, agents, now); len(signals) > 0 {
		return signals
	}
	switch v.StateOf(t) {
	case reviewClosing, todobook.ReviewUserCheck:
		return nil
	case reviewTimedOut:
		return []supervisequeue.Signal{{Todo: t.ID, Kind: supervisequeue.SigTimedOut, Key: reviewKey(v)}}
	case todobook.ReviewPending:
		if h := v.HandoffResult(); h != nil {
			if h.ToldAt.IsZero() {
				return []supervisequeue.Signal{handoffResultSignal(t.ID, h)}
			}
			return nil
		}
		return []supervisequeue.Signal{{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(v)}}
	case todobook.ReviewParked:
		signals := parkFollowUpSignals(t, now)
		if g, ok := parkedDueSignal(t, now); ok {
			signals = append(signals, g)
		}
		return signals
	}
	if b := t.StoppedRuntimeBlock(agents); b != nil && !b.Due.IsZero() && v.StateOf(t) != todobook.ReviewNeedsUser {
		if !now.Before(b.Due) {
			return []supervisequeue.Signal{blockStalledSignal(*b, t, now)}
		}
		if len(todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents))) == 1 {
			return nil // this worker has a bounded recheck already
		}
	}
	group := superviseGroup{tasks: []Todo{t}, sessions: agents}
	if len(groups) > 0 {
		group = groups[0]
	}
	if g, ok := allStoppedSignal(t, group.tasks, group.sessions, now, group.proven); ok && !group.unknown {
		return []supervisequeue.Signal{g} // one group diagnosis, not another silent signal for each member
	}
	if v.StateOf(t) == todobook.ReviewNeedsUser {
		return nil
	}
	var out []supervisequeue.Signal
	// An Agent-declared quiet window (a long build or test run) pauses only the working-Agent
	// stall signals until it ends; needs_you and the other wait signals above still fire.
	quiet := stallpolicy.Active(v.QuietUntil, now)
	// An agent the task was handed over from is not watched: it would raise stalled from its last update forever (#6483).
	for _, c := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
		base := supervisequeue.Signal{Todo: t.ID, Machine: c.MachineID, Session: c.SessionID}
		switch {
		case c.State == proto.StateNeedsYou || c.PendingInteractions > 0:
			since := cmp.Or(c.StateSince, c.UpdatedAt)
			if wait := now.Sub(since); t.Quiet || wait >= superviseNeedsAfter {
				g := base
				g.Kind, g.Key, g.Minutes = supervisequeue.SigNeedsYou, c.SessionID+"@"+since.UTC().Format(time.RFC3339), int(wait.Minutes())
				out = append(out, g)
			}
		case c.Assistant && (c.State != proto.StateWorking || c.BackgroundWorking):
			// An assistant conversation (a task leader) waits on its workers, each told of on its own; a message always reaches it.
		default:
			if taskapp.CleanlyStoppedAgent(c) || taskprojection.AliveBackgroundWork(c, now) {
				continue
			}
			moved := taskprojection.LastSessionProgress(c)
			// Quiet covers only a working-but-silent Agent; idle/offline keep the #5124 fallback.
			quietWorking := quiet && c.State == proto.StateWorking
			// Unresolved waits and unreachable agents still use the silentAfter fallback (#5124).
			after := silentAfter(v.ExpectMinutes)
			if c.State == proto.StateWorking {
				after = stallAfter(v.ExpectMinutes)
			}
			if still := v.ActiveTimeSince(moved, now); !quietWorking && !moved.IsZero() && still >= after {
				g := base
				g.Kind, g.Key, g.Minutes = supervisequeue.SigStalled, stalledSignalKey(c.SessionID, moved), int(still.Minutes())
				g.Detail = strings.TrimSpace(c.Activity)
				out = append(out, g)
			} else if !quietWorking {
				if since := taskprojection.ForegroundStallSince(&c, now); !since.IsZero() &&
					(v.StateOf(t) == "" || v.StateOf(t) == todobook.ReviewRework) {
					g := base
					g.Kind, g.Key, g.Minutes = supervisequeue.SigForegroundStalled, stalledSignalKey(c.SessionID, since), int(now.Sub(since).Minutes())
					g.Detail = "The Agent may be stuck. Its terminal and work history have stopped changing. Let the owner know and leave the Agent running."
					out = append(out, g)
				}
			}
		}
	}
	return out
}

func stalledSignalKey(session string, moved time.Time) string {
	return session + "@" + moved.UTC().Format(time.RFC3339)
}

// reviewKey names one review a task waits for: when it began to wait. The time is cut to the microsecond the database
// keeps: a manager that loaded the task again (a restart) reads UpdatedAt back at that precision, and a key of the
// nanosecond one would name the same review differently than the pending copy the manager before it left in the
// outbox, so both would be told.
func reviewKey(v *Supervision) string {
	if r := v.ExternalPRWake(); r != nil {
		return supervisequeue.ExternalPRReviewPrefix + r.At.UTC().Format(time.RFC3339Nano)
	}
	return taskapp.OrdinaryReviewKey(v.UpdatedAt)
}

// stallAfter / silentAfter are the root names for the shared stallpolicy thresholds.
const (
	superviseStallMin  = stallpolicy.MinStall
	superviseSilentMin = stallpolicy.MinSilent
)

func stallAfter(expect int) time.Duration  { return stallpolicy.StallAfter(expect) }
func silentAfter(expect int) time.Duration { return stallpolicy.SilentAfter(expect) }

// superviseLoop looks at the supervised tasks every superviseTick, and lets the supervision messages go out.
func (s *Service) superviseLoop(ctx context.Context) {
	ctx = db.Background(ctx)
	t := time.NewTicker(superviseTick)
	defer t.Stop()
	s.tasks.turns.Lookup(ctx, "") // the turns' ledger is kept from the manager's start, not from its first tick (task_turns.go)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.tasks.replyWaits.Prune(now)
			s.sweepAgentSendReplyWaits(now)
		}
		s.rehomeLeaderlessWorkers(ctx) // a worker whose leader's task closed is rehomed even with no signal of its own
		s.handOverFormerMainTasks(ctx) // what a replaced main conversation still holds goes to the main one (main_handover.go)
		s.backgroundStranded(ctx)      // what waits for a background supervisor that is gone is told again (supervise_background.go)
		s.superviseWatch(ctx, time.Now())
		s.drainHeldRelays(ctx, time.Now()) // nothing held for the owner is left behind (relay_drain.go)
		s.RunConversationPatrol(ctx, time.Now())
		s.sweepKeptRelays(ctx, time.Now()) // kept messages unread past their look-by, or gone unread, are told (keptwatch)
	}
}

// superviseWatch records what the supervised tasks' agents show now (watchSignals), hands a review a side
// conversation left waiting to the main conversation's follow-up (handOverUnreviewed), and lets go of a hold on the
// main conversation's pushes that outlived superviseHoldMax.
func (s *Service) superviseWatch(ctx context.Context, now time.Time) {
	s.logicalHistory().SettleRewinds(ctx)
	if !s.syncAutoSupervision(ctx) { // a switch left off, also across a restart, empties what automatic supervision holds
		s.releaseOwnerAgentCards(ctx)
	}
	s.sweepAcceptanceRechecks(ctx)
	s.watchOutboundCommitments(ctx, now)
	s.checkInboxReplyApprovals(ctx, now)
	checkInboxAutoAgents(ctx, s, now)
	s.autoReviewTick(ctx, now)
	s.sessionReviewTick(ctx, now)
	s.pruneCodeReviewBudgets(ctx)
	s.recheckOutageHolds(ctx, now)
	s.askTick(now)                 // cards held past their time go up a rung (ask_route.go)
	s.handOverUnreviewed(ctx, now) // a review a side conversation left waiting goes to the main one's follow-up (side_handover.go)
	routed := s.routedSessions()
	escalated := s.escalatedUserSessions()
	s.pruneTurns(ctx) // the turns' ledger: read before the first signal (what was told before a restart is not told again), closed tasks off it
	s.recoverTaskInboxEvents(ctx)
	// Only the open tasks: everything below passes the finished ones by, and there can be thousands of them.
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil })
	openIDs := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		openIDs[t.ID] = true
	}
	s.recoverOutsideDirectionDigests(ctx)
	s.pruneAllStoppedDedup(ctx)
	s.todos.markers.PruneMerged(ctx, s.todos.closedWakeIDs)
	s.startParkWatchSweep(ctx, now)
	s.startAgentWaitSweep(ctx, now)
	s.sweepTodoAfterReady(ctx)
	s.sweepParentCloseout(ctx)
	s.sweepCoveredByLookbacks(ctx)
	s.sweepStaleTodos(ctx, now)
	s.sweepCloseoutRejectionReminders(ctx, now)
	if err := s.replayPRStatusClaims(ctx); err != nil {
		s.logf("PR status: replay observations: %v", err)
	}
	if err := s.replayTodoOutbox(ctx); err != nil {
		s.logf("to-do Outbox: replay: %v", err)
	}
	lists := machineSessions{}                 // each machine listed once for all the supervised tasks (#3029)
	history := s.planHistoryOnce()             // and the plans read once, when a task's start needs them (start_remedy.go)
	_, _ = loadTodoPlans(ctx, s, tasks)        // batch open tasks' plans once for remedyWatch and stuckWatch
	sentinelDoc := s.loadSentinelRecovery(ctx) // #18675: the sentinel budget is one shared settings row; read once per sweep
	var remediedPlans []string                 // plan ids remedied this sweep, so the stuck watch sees post-remedy history
	s.backfillBriefs(ctx, tasks)               // tasks from before briefs get one from what they still have (task_brief.go)
	groups := allStoppedTaskGroups(tasks)
	if err := s.runRestartRecovery(ctx, s.settings(ctx), now, lists); err != nil {
		s.logf("restart recovery: %v", err)
	}
	backfilled := 0
	for _, t := range tasks {
		if undispatchedExternalWait(t) || t.Supervision.Parking() != nil && t.Supervision.Parking().By == todoWaitReviewBy {
			t = s.reconcileUndispatchedWait(ctx, t, now)
		}
		t = s.reconcileContinuationPark(ctx, t) // heal post-park replacement binds an older build left stuck
		if t.Supervision == nil && t.DoneAt == nil {
			_, rep := s.reporterOf(ctx, t.Origin)
			e, hasTurn, readable := s.tasks.turns.Lookup(ctx, t.ID)
			cfg, dirLeader := s.settings(ctx), s.isLeader(ctx, t.DirectionID)
			taskapp.RecoverUnsupervisedTask(ctx, t.Origin, t.DirectionID, t.Cancelled(), rep, dirLeader,
				dirLeader && s.runtimeWithoutSupervisionPolicy(ctx, s.directionMachine(ctx, cfg, t.DirectionID), t.DirectionID),
				cfg.Main, taskapp.CountActiveItems(t.Agents, func(a TodoAgent) bool { return a.Active() }),
				func() []proto.Session { return s.taskAgentsIn(ctx, t, lists) },
				readable, hasTurn, hasTurn && e.State == turns.Done, hasTurn && e.Judged != nil, hasTurn && e.Settled(),
				func(agents []proto.Session) { s.watchTurn(ctx, t, agents) },
				func(sup string, agents []proto.Session) {
					if attached, err := s.superviseTodoGuarded(ctx, t.ID, sup, nil, 0, true); err == nil && attached {
						if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil {
							s.watchTurn(ctx, cur, agents)
						}
					}
				})
			continue
		}
		if t.Supervision == nil || t.DoneAt != nil {
			continue
		}
		s.watchMissingDeliveryPR(ctx, t, now)
		if planID := s.remedyWatch(ctx, t, now, history); planID != "" && !slices.Contains(remediedPlans, planID) {
			remediedPlans = append(remediedPlans, planID)
		}
		t = s.checkTaskHandoff(ctx, t, now)
		agents := s.taskAgentsIn(ctx, t, lists)
		for _, c := range agents {
			if c.State == proto.StateWorking {
				s.observeProgressForTask(t, c, now)
			}
			if c.State == proto.StateWorking || strings.EqualFold(strings.TrimSpace(c.Status), proto.StatusWorking) {
				if err := s.RecordSupervisedTaskActive(ctx, t.ID, c.MachineID, c.SessionID, s.runtimeBootEpoch()); err != nil {
					s.logf("restart recovery checkpoint %s: %v", t.ID, err)
				}
			}
		}
		if t.Check != nil && t.Check.Verdict == verdictDone ||
			t.Supervision != nil && t.Supervision.Progress != nil && t.Supervision.Progress.Kind == "done" {
			if err := s.ResetSupervisedTaskRecovery(ctx, t.ID); err != nil {
				s.logf("restart recovery reset %s: %v", t.ID, err)
			}
		}
		s.closeStalledTask(ctx, t, agents, now)
		if current, ok := s.todoNow(t.ID); ok {
			t = current
		} else {
			continue
		}
		if backfilled < closeoutBackfillMost {
			var scanned bool
			t, scanned = s.backfillCloseout(ctx, t, lists, now)
			if scanned {
				backfilled++
			}
		}
		group := s.allStoppedGroup(ctx, t, groups[t.ID], lists)
		allStopped := false
		stalled := map[string]bool{}
		for _, g := range watchSignals(t, agents, now, group) {
			if !g.ReportedBlock() {
				s.projectReviewStall(ctx, g, agents)
			}
			allStopped = allStopped || g.Kind == supervisequeue.SigAllStopped
			stalled[g.Session] = stalled[g.Session] || g.Kind == supervisequeue.SigStalled
			if g.Kind == supervisequeue.SigNeedsYou && (routed[[2]string{g.Machine, g.Session}] || escalated[[2]string{g.Machine, g.Session}]) {
				continue // its card is with the supervisor as an ask or already escalated to the user
			}
			s.signalAgain(ctx, g, now)
		}
		if !allStopped && t.Supervision.StateOf(t) == "" { // going on: neither parked nor with the owner nor waiting for review
			for _, c := range todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents)) {
				if g, ok := s.noProgressSignal(t, c, now); ok && !stalled[c.SessionID] {
					s.projectReviewStall(ctx, g, []proto.Session{c})
					s.signalAgain(ctx, g, now)
				}
			}
		}
		if g, ok := s.orphanSignal(t); ok && !allStopped { // a fresh complete group outranks the minute pass's orphan snapshot
			s.signalAgain(ctx, g, now)
		}
		ownerEvidencePending := s.parkDecidedRetry(ctx, t) // a stored owner answer outranks legacy reconciliation
		t = s.reconcileLegacyOwnerPriority(ctx, t, ownerEvidencePending)
		if g, ok := s.automaticParkSummary(ctx, t, now.In(s.location(ctx))); ok {
			s.signal(g)
		}
		if g, ok := parkDecidedSignal(t); ok { // a decision ended its parking, and no message carried that yet (parked.go)
			s.signal(g)
		}
		if !ownerEvidencePending { // a stored or unreadable answer must not be replaced with another question
			if g, ok := s.undecidableSignal(ctx, t, now); ok {
				s.signal(g)
			}
			s.signalCardlessWait(ctx, t, agents, lists, now) // a review the owner cannot answer (#12648)
			s.signalPendingReviewNudge(ctx, t, agents, lists, now)
		}
		if g, ok := s.deliveryHoldSignal(ctx, t, now); ok { // an owner hold with no card goes to its supervisor first
			s.signal(g)
		}
		s.briefClock(ctx, t, now) // past its brief's clock with no end (task_brief_scope.go)
		s.signalNativeLoopNoop(ctx, t)
		s.watchTurn(ctx, t, agents)                                         // a turn that ended with no working heard, or was left half handled (task_turns.go)
		s.maybeSentinelRecoveryDoc(ctx, t, agents, lists, now, sentinelDoc) // #18675 bounded resume for the sentinel
	}
	s.sweepMatters(ctx, now, lists)
	s.stuckWatch(ctx, now, &stuckWatchReads{lists: lists, history: s.planHistoryAfterRemedies(ctx, history, remediedPlans)})
	if s.expireSupervisionHolds(ctx, now) {
		s.publish(ctx)
	}
	if s.todosLoaded() {
		s.pruneHandledStalls(ctx, openIDs)
		s.pruneSentinelRecovery(ctx, openIDs) // #19627 r4: drop episodes of finished/deleted tasks
	}
	s.queueTodoBlockerSweep(ctx, now)
}

// planHistoryAfterRemedies refreshes only the plans the tick edited. An edit moves the plan timestamp used by all
// its tasks without their own dispatch receipt, not just the task whose remedy expired.
func (s *Service) planHistoryAfterRemedies(ctx context.Context, history func(context.Context) ([]*TaskPlan, error), planIDs []string) func(context.Context) ([]*TaskPlan, error) {
	if len(planIDs) == 0 {
		return history
	}
	read := sync.OnceValues(func() ([]*TaskPlan, error) {
		plans, err := history(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range planIDs {
			fresh, err := s.loadPlan(ctx, id)
			if err != nil {
				return nil, err
			}
			if index := slices.IndexFunc(plans, func(plan *TaskPlan) bool { return plan.ID == id }); index >= 0 {
				plans[index] = fresh
			} else {
				plans = append(plans, fresh)
			}
		}
		return plans, nil
	})
	return func(context.Context) ([]*TaskPlan, error) { return read() }
}

// SetSuperviseTimings makes the supervision messages of the services made from now on gather for gather and come at
// most every every (urgent: urgent), and answers what puts them back: for end-to-end tests outside the package.
func SetSuperviseTimings(gather, every, urgent time.Duration) (restore func()) {
	was := newSuperviseTimes.Swap(&superviseTimings{gather: gather, every: every, urgent: urgent})
	return func() { newSuperviseTimes.Store(was) }
}

// A sweep may have read its tasks before the park committed. Recheck the
// live ledger both when queuing its result and when rendering a queued wake.
func (s *Service) parkedMatter(id string, now time.Time) bool {
	t, ok := s.todoNow(id)
	if !ok {
		return false
	}
	p := t.Supervision.Parking()
	return p != nil && (now.Before(p.Until) || s.matterReviewActive(t, now))
}

func (s *Service) sweepMatters(ctx context.Context, now time.Time, lists machineSessions) {
	st, ok := s.store().(truth.MatterWriter)
	if !ok || !s.autoSupervisionOn(ctx) || !s.todosLoaded() {
		return
	}
	cfg := s.settings(ctx)
	var tasks []Todo
	satisfiedDependencies := map[string]bool{}
	parents := map[string]string{}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		parents[t.ID] = t.PartOf
		if t.DoneAt != nil || t.Cancelled() {
			satisfiedDependencies[t.ID] = true
		}
		if t.DoneAt == nil && !t.Cancelled() && !t.IsConcern() && !isAskTodo(t.ID) && !isOutsideDecisionTodo(t.ID) && t.ItemType != db.ItemTypePersonal && (t.PartOf != "" || supervisorOf(*t) != "") {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return
	}
	if lists = maps.Clone(lists); lists == nil {
		lists = machineSessions{}
	}
	waits := truth.Read(ctx, waitHost{s, tasks, cfg.mainRouteMachine(), cfg.Main, nil, nil, lists})
	scheduled, _, _, err := s.schedule().PeekSchedule(ctx)
	if err != nil {
		waits.Missing("schedule")
	}
	sweep := truth.NewSweep(waits, now, satisfiedDependencies).WithMatterRoots(truth.MatterRoots(parents))
	for _, f := range scheduled {
		if f.Repeat == schedule.RepeatOnce && f.Enabled && f.LastRun.IsZero() {
			sweep.Follow(f.TodoID, f.At)
		}
	}
	s.supervise.mu.Lock()
	pending := slices.Collect(maps.Values(s.supervise.pending))
	s.supervise.mu.Unlock()
	pendingWake := s.supervise.heldBack.Take() // a signal held back counts as one that waits
	for _, g := range pending {
		if g.Todo != "" && !g.MatterWake() && g.Level() != supervisequeue.SupervisionInfo && supervisionSignalAllowed(supervisionModeOf(cfg), g) && !s.routineSignalSuppressedByWait(g) {
			pendingWake[g.Todo] = true
		}
	}
taskLoop:
	for _, t := range tasks {
		var until time.Time
		if p := t.Supervision.Parking(); p != nil && p.Reason != "" && (slices.Contains(parkWaitingOn, p.WaitingOn) || p.WaitingOn == parkTodoHandoff) {
			until = p.Until
		}
		v := t.Supervision
		working := pendingWake[t.ID] || s.matterReviewActive(t, now) || s.taskStartInFlight(t.ID) || v != nil && v.Progress != nil && truth.ProgressLive(v.Progress.At, now, stallAfter(v.ExpectMinutes))
		if !waits.Complete() && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { _, ok := lists[a.MachineID]; return !ok && a.Active() }) {
			sweep.Observe(t.ID, working, until, t.WaitState, t.After) // A timed-out scan must not start new unbounded node reads.
			continue taskLoop
		}
		for _, c := range s.taskAgentsIn(ctx, t, lists) {
			c.State = c.FoldedState()
			_, _ = s.noProgressSignal(t, c, now)
			if truth.AgentLive(c, now, superviseAllStoppedAfter) {
				working = true
				break
			}
		}
		if !working {
			working = truth.StartupGraceActive(t.CreatedAt, now, truth.StartupGrace, len(t.Agents) > 0, t.StartError != "",
				v != nil && (v.StateOf(t) != "" || v.Waits != nil || v.ResumedAt != nil || len(v.Reviews) > 0))
			if !working && !waits.IsLaunching(t.ID) {
				inFlight := s.taskStartInFlight(t.ID)
				if cur, ok := s.todoNow(t.ID); inFlight || !ok || cur.DoneAt != nil || cur.Cancelled() || len(cur.Agents) > len(t.Agents) {
					continue taskLoop // concurrent close or agent launch/link invalidated this snapshot
				}
			}
		}
		sweep.Observe(t.ID, working, until, t.WaitState, t.After)
	}
	if err := sweep.Apply(ctx, st, cfg.Main, func(id, kind, key, to string) {
		if kind == truth.Unattended && s.parkedMatter(id, now) {
			return
		}
		s.signal(supervisequeue.Signal{Todo: id, Kind: kind, Key: key, To: to, At: now})
	}); err != nil {
		s.logf("matter watch: %v", err)
	}
}
func (s *Service) matterReviewActive(t Todo, now time.Time) bool {
	v := t.Supervision
	if v == nil {
		return false
	}
	w, dp, lp, state := v.Waits, v.DecidedPark(), v.LegacyOwnerPriorityReview(), v.StateOf(t)
	waitActive := w != nil && w.CardlessToldAt == nil && (w.InteractionID != "" || now.Sub(w.At) < cardlessSettle)
	if truth.ReviewActive(v.AutoReviewRunning, waitActive, dp != nil && dp.DecidedTold.IsZero(), lp != nil && lp.Decided == "" && lp.RestateAt.IsZero(), state, cardlessSince(t), v.UpdatedAt, now, cardlessSettle, superviseAllStoppedAfter) {
		return true
	}
	p := v.Parking()
	if state != todobook.ReviewParked || p == nil {
		return false
	}
	if p.WaitingOn == parkCoveredBy {
		_, err := s.validateCoveredByTarget(t.ID, t.CoveredBy)
		return err == nil
	}
	_, due := parkedDueSignal(t, now)
	return truth.ParkDueActive(due, p.DueAt, p.Until, p.DueDeliveredAt, p.DueResends, maxParkedDueResends, parkedDueResendAfter, now)
}
