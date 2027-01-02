package book

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ReviewDecisionFacts is the immutable decision text carried into a review commit.
type ReviewDecisionFacts struct {
	key            string
	depth          string
	whyOwner       string
	headline       string
	reason         string
	evidenceDetail string
	recommend      string
	costOfWaiting  string
	canWait        bool
	options        []DecisionOption
	visualEvidence *acceptance.VisualEvidence
}

// ReviewStopCheck is the detached stopped-worker check captured before a review write.
type ReviewStopCheck interface {
	StillStopped() bool
}

// ReviewHost supplies root-owned facts and side effects that remain outside the book's row and ledger state.
type ReviewHost interface {
	ValidateFindingDropOptions(Todo, []DecisionOption, time.Time) error
	CriteriaChangedError() error
	OwnerDeliveryCurrent(Todo, *OwnerResultDelivery) bool
	CompleteGapCriteriaError([]string, []ReviewCheck, string, string, acceptgap.Disposition) error
	AcceptanceGapDisposition([]string) acceptgap.Disposition
	IsLeaderRef(string) bool
	CanReviewLedger(context.Context, Todo, string, *Supervision) bool
	VerifiedOwnerAutoReviewDecision(context.Context, Todo, string, time.Time) string
	RequireMatterReport(context.Context, Todo) error
	DeliveryHoldAcceptError(Todo, string, bool, bool, bool, string, string) error
	AcceptMatterStep(context.Context, Todo, acceptgap.Disposition, bool, bool) error
	InvestigationTransitionError(context.Context, Todo, *Supervision, *ParkEvidence, []TodoAgent, bool) error
	InvestigationCancelAllowed(t Todo, checked []TodoAgent, gone, leader bool) bool
	ReceivedFindingsCloseError(Todo, []ReviewCheck) error
	ReceivedFindingsCancelError(context.Context, Todo) error
	ValidateFollowUpDisposition(context.Context, Todo, string, string) (Todo, error)
	ValidateCoveredByTarget(string, string) (Todo, error)
	TaskWorkCurrent(string, time.Time) bool
	TaskStartOnWay(string) bool
	WatchStallSettings(context.Context) watchstall.Settings
	MachineFresh(string) bool
	ProofEpoch(string) (uint64, time.Time)
	SupervisorIsLeader(context.Context, string) bool
	FormerMainSupervisor(context.Context, string) bool
	AcceptWriteRefusal(context.Context, Todo, bool, *time.Time, ReviewStopCheck) error
	ParkDecision(context.Context, string, string, string, time.Time, time.Time) (bool, error)
	VerifyParkTarget(Todo, ParkTarget) error
	DeliveryRecheckKey(time.Time, *ReviewDelivery) string
	ChainCancelHandoffGuard(db.TodoReviewGuard, Todo) db.TodoReviewGuard
	ScheduledReviewBy(context.Context) string
	HasReceivedFindings(string) bool
	PrepareReviewNotice(ReviewClose, time.Time, bool, bool) (*db.FeedRow, error)
	ValidateReviewClose(context.Context, Todo, ReviewClose) error
}

// ReviewFacts contains the resolved review arguments and pre-lock facts needed inside the write boundary.
type ReviewFacts struct {
	before Todo
	self   string
	link   string
	links  []VisualLink

	verdict string
	note    string
	reason  string
	checks  []ReviewCheck

	userCheck   bool
	outcome     string
	withdraw    bool
	findingDrop bool
	// givenChecks and givenNote are the review as it was written; checks and note are what the record keeps of it.
	givenChecks []ReviewCheck
	givenNote   string
	// ownerClaimID is the owner decision the reviewer named; ownerDecisionID the one that was verified before the write.
	ownerClaimID string
	decided      bool
	decision     ReviewDecisionFacts

	reworkKind             string
	qualityDefect          bool
	deferredScope          string
	reversible             *bool
	pipelinePlannedVerdict string
	autoReviewWaiver       *assistantwire.AutoReviewWaiver
	acceptDisposition      codereview.AcceptDisposition
	delivery               *ReviewDelivery

	park              Parked
	parkTarget        ParkTarget
	parkConnections   taskapp.ParkConnections
	parkChecked       time.Time
	parkDelayConsent  bool
	hasPriorReply     bool
	deadline          time.Time
	preparedImages    []db.DecisionImageInput
	modelLed          bool
	isMain            bool
	reworkCap         int
	reviewFallback    time.Duration
	autoReviewID      assistantwire.AutoReviewID
	autoReviewRound   int
	autoTaskRound     int
	autoStartedAt     time.Time
	ownerDecisionID   string
	followUpID        string
	followUpMode      string
	coverTargetID     string
	coverFingerprint  string
	gapDisposition    acceptgap.Disposition
	selectorsResolved bool
	doneWhen          []string
	restartUserCheck  bool
	structuredDrop    bool
	terminating       bool
	terminationAt     time.Time
	reviewer          string

	cancelChecked []TodoAgent
	cancelGone    bool
	staleChecked  []TodoAgent
	staleGone     bool

	reviewEvidence        *assistantwire.DeliveryVerification
	deliveryReviewKey     string
	rechecking            bool
	acceptedGaps          acceptgap.AcceptedGapCheck
	pipelineRerouted      bool
	pipelineReadOnlyBlock bool
	pipelineWrite         *db.TodoRolePipelineWrite

	stopCheck ReviewStopCheck
}

// ReviewInput is one immutable review commit request. Tool selects the tool review's ledger rules; false selects
// the task-leader review rules.
type ReviewInput struct {
	id           string
	at           time.Time
	sg           db.TodoSupervisionGuard
	close        *ReviewClose
	store        roundbind.SupervisionStore
	persisted    bool
	hasStore     bool
	needsWrite   bool
	hasGuard     bool
	tool         bool
	rehomeCancel bool
	host         ReviewHost
	facts        ReviewFacts
}

// ReviewClose is the immutable closure request carried by a review commit.
type ReviewClose struct {
	reason        string
	accepted      bool
	exempt        TaskCloseExempt
	ownerDelivery *OwnerResultDelivery
	expected      db.TodoReviewGuard
}

// ReviewEffects are detached root publication facts from a committed close.
type ReviewEffects struct {
	before     Todo
	row        db.TodoRow
	notice     *db.FeedRow
	doneKeys   [][2]string
	accepted   bool
	persisted  bool
	rowEffects RowEffects
}

type reviewEffects struct {
	before     Todo
	row        db.TodoRow
	notice     *db.FeedRow
	doneKeys   [][2]string
	accepted   bool
	persisted  bool
	rowEffects RowEffects
}

// ReviewOutcome is the detached result of a review commit.
type ReviewOutcome struct {
	ledger    Supervision
	changed   bool
	closed    bool
	row       *db.TodoRow
	progress  taskapp.TerminalEvent
	published LedgerResult

	verdict         string
	reviewedAt      time.Time
	ownerDecisionID string
	expected        db.TodoReviewGuard

	curOpen            bool
	carryFindings      bool
	findingErr         error
	criteriaErr        error
	followUpErr        error
	coverTargetErr     error
	parkTargetErr      error
	autoReviewErr      error
	resumedErr         error
	unauthorized       bool
	ownerResultChanged bool
	withdrawGone       bool
	refused            bool
	refusedSafetyCap   bool
	refusedCount       int
	over               bool
	overSafetyCap      bool
	overCount          int
	parks              int
	waiting            *OwnerWait
	waitReading        *ParkWaitReading
	waitProgressErr    error
	judgedDone         bool
	wasNeedsUser       bool
	supersededReason   string
	autoDisposition    *assistantwire.AutoReviewDisposition
	pipelineSkipped    bool
	pipelineWrite      *db.TodoRolePipelineWrite
	gapDisposition     acceptgap.Disposition

	effects *reviewEffects
}

// ReviewCommitter runs the root-owned close transaction when a review only needs Book.CommitReviewed.
type ReviewCommitter interface {
	CommitReviewClose(context.Context) (*db.TodoRow, error)
}

// ReviewEffectPublisher receives close publication facts after book locks are released.
type ReviewEffectPublisher interface {
	PublishReviewEffects(context.Context, ReviewEffects)
}

// CommitReviewed runs a root-owned close transaction under W and returns its committed row.
func (b *Book) CommitReviewed(ctx context.Context, id string, commit ReviewCommitter) (ReviewOutcome, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	row, err := commit.CommitReviewClose(ctx)
	if err != nil {
		return ReviewOutcome{}, err
	}
	return ReviewOutcome{closed: row != nil, row: row}, nil
}

// PublishReview releases the four close side effects outside W/reviewWriting.
func (b *Book) PublishReview(ctx context.Context, out ReviewOutcome, publisher ReviewEffectPublisher) {
	if out.effects == nil || publisher == nil {
		return
	}
	e := out.effects
	publisher.PublishReviewEffects(ctx, ReviewEffects{
		before: e.before, row: e.row, notice: e.notice, doneKeys: e.doneKeys,
		accepted: e.accepted, persisted: e.persisted, rowEffects: e.rowEffects,
	})
}

// Review commits a review decision under W -> reviewWriting.
func (b *Book) Review(ctx context.Context, in ReviewInput) (ReviewOutcome, error) {
	// What the review's rules found stays in the answer when the write then fails: the caller words its refusal by it.
	out := ReviewOutcome{
		verdict:         in.facts.verdict,
		ownerDecisionID: in.facts.ownerDecisionID,
		gapDisposition:  in.facts.gapDisposition, pipelineWrite: in.facts.pipelineWrite,
	}
	tx, err := b.beginLedger(ctx, in.id, in.at, in.sg, in.store, in.persisted, in.needsWrite)
	if err != nil {
		return out, err
	}
	var closeReq *ReviewClose
	if in.close != nil {
		c := *in.close
		closeReq = &c
		out.expected = c.expected
	}
	if in.rehomeCancel {
		changed := b.applyRehomeCancel(tx.v)
		if !changed {
			tx.abort()
			return out, nil
		}
	} else if in.hasGuard {
		ok := b.checkReviewGuard(ctx, tx, in, &out)
		if !ok {
			out.ledger = *tx.v
			tx.abort()
			return out, nil
		}
		changed := b.applyReviewMutation(ctx, tx, in, closeReq, &out)
		if !changed {
			out.ledger = *tx.v
			tx.abort()
			return out, nil
		}
	} else {
		changed := b.applyReviewMutation(ctx, tx, in, closeReq, &out)
		if !changed {
			out.ledger = *tx.v
			tx.abort()
			return out, nil
		}
	}
	tx.finalize()

	if closeReq != nil && !tx.t.IsConcern() {
		closeReq.expected.PriorSupervisionAt = &tx.priorAt
		row, effects, err := b.commitReviewClose(ctx, tx, *closeReq, in)
		if err != nil {
			b.noteSupervisionConflict(ctx, in.id, in.store, err)
			tx.abort()
			return out, err
		}
		out.expected = closeReq.expected
		if row != nil { // the row and the ledger were published together
			tx.releaseLedger(true)
			out.ledger, out.changed, out.closed, out.row, out.effects = *tx.v, true, true, row, effects
			return out, nil
		}
		// ReviewTodo also commits the ledger when the task was already closed.
		if in.persisted {
			tx.revision = b.supervisionRevision(ctx, in.id)
		}
		published, err := tx.publish()
		if err != nil {
			return out, err
		}
		out.ledger, out.changed, out.progress, out.published = published.ledger, true, published.progress, published
		return out, nil
	}

	published, err := tx.commitChanged()
	if err != nil {
		return out, err
	}
	out.ledger = published.ledger
	out.changed = true
	out.progress = published.progress
	out.published = published
	return out, nil
}

func (b *Book) applyRehomeCancel(v *Supervision) bool {
	v.State = ReviewCancelled
	return true
}

// CancelRehomed records the cancellation of a leaderless worker without a parent supervisor.
func (b *Book) CancelRehomed(ctx context.Context, id, reason string, store roundbind.SupervisionStore, persisted, hasStore bool, host ReviewHost) (ReviewOutcome, error) {
	return b.Review(ctx, ReviewInput{
		id: id, at: time.Now().UTC(),
		close:        &ReviewClose{reason: reason},
		store:        store,
		persisted:    persisted,
		hasStore:     hasStore,
		rehomeCancel: true,
		needsWrite:   true,
		host:         host,
	})
}

func (b *Book) commitReviewClose(ctx context.Context, tx *ledgerTx, closeReq ReviewClose, in ReviewInput) (*db.TodoRow, *reviewEffects, error) {
	stillCloses := func() error {
		if t, ok := b.Now(in.id); ok {
			return in.host.ValidateReviewClose(ctx, t, closeReq)
		}
		return nil
	}
	if err := stillCloses(); err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	notice, err := in.host.PrepareReviewNotice(closeReq, now, in.persisted, in.hasStore)
	if err != nil {
		return nil, nil, err
	}
	b.cancelRework(in.id)

	var row db.TodoRow
	if in.persisted {
		review := tx.v.Row(in.id)
		committed, newlyClosed, err := in.store.ReviewTodo(ctx, in.id, closeReq.reason, closeReq.accepted, now, &review, notice, closeReq.expected, stillCloses)
		if err != nil {
			return nil, nil, err
		}
		tx.v.Reviews = records.ReviewTail(tx.v.Reviews, review.Reviews)
		if !newlyClosed {
			return nil, nil, nil
		}
		row = *committed
	} else {
		// An accepted review can arrive again after the task closed. Without a durable supervision store the old
		// row setter skips the DoneAt/UpdatedAt rewrite; only the detached ledger changes.
		if tx.t.DoneAt != nil && tx.t.StartError == "" && in.store == nil {
			return nil, nil, nil
		}
		t, ok := b.Now(in.id)
		if !ok {
			return nil, nil, db.ErrTodoNotFound
		}
		reviewed := t.ReviewedRow(closeReq.expected.CoveredBy)
		doneBy := db.DoneByReview
		if !closeReq.accepted {
			doneBy = db.DoneByCancelled
		}
		closed := t
		closed.ApplyCompletion(&now, doneBy, closeReq.reason, "")
		row = RowFromTodo(closed)
		row.UpdatedAt = now
		row.StateRevision = reviewed.StateRevision
		row.CoveredBy = reviewed.CoveredBy
	}

	var closeErr error
	published, ok := b.PublishRow(RowUpdateRequest{
		id: in.id, row: row, ledger: tx.v,
		guard: func(t Todo) bool {
			if in.persisted {
				return true
			}
			if err := in.host.ValidateReviewClose(ctx, t, closeReq); err != nil {
				closeErr = err
				return false
			}
			return true
		},
	})
	if closeErr != nil {
		return nil, nil, closeErr
	}
	if !ok {
		return nil, nil, nil
	}

	if notice != nil && !in.persisted {
		// The root memory recorder is invoked by PublishReview after the row section.
		_ = notice
	}
	return &row, &reviewEffects{
		before: published.before, row: row, notice: notice, doneKeys: published.doneKeys,
		accepted: closeReq.accepted, persisted: in.persisted, rowEffects: published,
	}, nil
}

// WithAt sets At on a new ReviewInput.
func WithReviewInputAt(v time.Time) func(*ReviewInput) {
	return func(o *ReviewInput) { o.at = v }
}

// WithClose sets Close on a new ReviewInput.
func WithReviewInputClose(v *ReviewClose) func(*ReviewInput) {
	return func(o *ReviewInput) { o.close = v }
}

// WithFacts sets Facts on a new ReviewInput.
func WithReviewInputFacts(v ReviewFacts) func(*ReviewInput) {
	return func(o *ReviewInput) { o.facts = v }
}

// WithHasGuard sets HasGuard on a new ReviewInput.
func WithReviewInputHasGuard(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.hasGuard = v }
}

// WithHasStore sets HasStore on a new ReviewInput.
func WithReviewInputHasStore(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.hasStore = v }
}

// WithHost sets Host on a new ReviewInput.
func WithReviewInputHost(v ReviewHost) func(*ReviewInput) {
	return func(o *ReviewInput) { o.host = v }
}

// WithID sets ID on a new ReviewInput.
func WithReviewInputID(v string) func(*ReviewInput) {
	return func(o *ReviewInput) { o.id = v }
}

// WithNeedsWrite sets NeedsWrite on a new ReviewInput.
func WithReviewInputNeedsWrite(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.needsWrite = v }
}

// WithPersisted sets Persisted on a new ReviewInput.
func WithReviewInputPersisted(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.persisted = v }
}

// WithRehomeCancel sets RehomeCancel on a new ReviewInput.
func WithReviewInputRehomeCancel(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.rehomeCancel = v }
}

// WithSG sets SG on a new ReviewInput.
func WithReviewInputSG(v db.TodoSupervisionGuard) func(*ReviewInput) {
	return func(o *ReviewInput) { o.sg = v }
}

// WithStore sets Store on a new ReviewInput.
func WithReviewInputStore(v roundbind.SupervisionStore) func(*ReviewInput) {
	return func(o *ReviewInput) { o.store = v }
}

// WithTool sets Tool on a new ReviewInput.
func WithReviewInputTool(v bool) func(*ReviewInput) {
	return func(o *ReviewInput) { o.tool = v }
}

// NewReviewInput builds a ReviewInput request with explicit options.
func NewReviewInput(opts ...func(*ReviewInput)) ReviewInput {
	var v ReviewInput
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Close returns Close without exposing request storage.
func (v ReviewInput) Close() *ReviewClose { return v.close }

// HasStore returns HasStore without exposing request storage.
func (v ReviewInput) HasStore() bool { return v.hasStore }

// ID returns ID without exposing request storage.
func (v ReviewInput) ID() string { return v.id }

// Persisted returns Persisted without exposing request storage.
func (v ReviewInput) Persisted() bool { return v.persisted }

// RehomeCancel returns RehomeCancel without exposing request storage.
func (v ReviewInput) RehomeCancel() bool { return v.rehomeCancel }

// Store returns Store without exposing request storage.
func (v ReviewInput) Store() roundbind.SupervisionStore { return v.store }

// WithCanWait sets CanWait on a new ReviewDecisionFacts.
func WithReviewDecisionFactsCanWait(v bool) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.canWait = v }
}

// WithCostOfWaiting sets CostOfWaiting on a new ReviewDecisionFacts.
func WithReviewDecisionFactsCostOfWaiting(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.costOfWaiting = v }
}

// WithDepth sets Depth on a new ReviewDecisionFacts.
func WithReviewDecisionFactsDepth(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.depth = v }
}

// WithEvidenceDetail sets EvidenceDetail on a new ReviewDecisionFacts.
func WithReviewDecisionFactsEvidenceDetail(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.evidenceDetail = v }
}

// WithHeadline sets Headline on a new ReviewDecisionFacts.
func WithReviewDecisionFactsHeadline(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.headline = v }
}

// WithKey sets Key on a new ReviewDecisionFacts.
func WithReviewDecisionFactsKey(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.key = v }
}

// WithOptions sets Options on a new ReviewDecisionFacts.
func WithReviewDecisionFactsOptions(v []DecisionOption) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.options = v }
}

// WithReason sets Reason on a new ReviewDecisionFacts.
func WithReviewDecisionFactsReason(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.reason = v }
}

// WithRecommend sets Recommend on a new ReviewDecisionFacts.
func WithReviewDecisionFactsRecommend(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.recommend = v }
}

// WithVisualEvidence sets VisualEvidence on a new ReviewDecisionFacts.
func WithReviewDecisionFactsVisualEvidence(v *acceptance.VisualEvidence) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.visualEvidence = v }
}

// WithWhyOwner sets WhyOwner on a new ReviewDecisionFacts.
func WithReviewDecisionFactsWhyOwner(v string) func(*ReviewDecisionFacts) {
	return func(o *ReviewDecisionFacts) { o.whyOwner = v }
}

// NewReviewDecisionFacts builds a ReviewDecisionFacts request with explicit options.
func NewReviewDecisionFacts(opts ...func(*ReviewDecisionFacts)) ReviewDecisionFacts {
	var v ReviewDecisionFacts
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// AutoReviewErr returns AutoReviewErr without exposing request storage.
func (v ReviewOutcome) AutoReviewErr() error { return v.autoReviewErr }

// Changed returns Changed without exposing request storage.
func (v ReviewOutcome) Changed() bool { return v.changed }

// Closed returns Closed without exposing request storage.
func (v ReviewOutcome) Closed() bool { return v.closed }

// CoverTargetErr returns CoverTargetErr without exposing request storage.
func (v ReviewOutcome) CoverTargetErr() error { return v.coverTargetErr }

// CriteriaErr returns CriteriaErr without exposing request storage.
func (v ReviewOutcome) CriteriaErr() error { return v.criteriaErr }

// Expected returns Expected without exposing request storage.
func (v ReviewOutcome) Expected() db.TodoReviewGuard { return v.expected }

// FindingErr returns FindingErr without exposing request storage.
func (v ReviewOutcome) FindingErr() error { return v.findingErr }

// FollowUpErr returns FollowUpErr without exposing request storage.
func (v ReviewOutcome) FollowUpErr() error { return v.followUpErr }

// JudgedDone returns JudgedDone without exposing request storage.
func (v ReviewOutcome) JudgedDone() bool { return v.judgedDone }

// Ledger returns Ledger without exposing request storage.
func (v ReviewOutcome) Ledger() Supervision { return v.ledger }

// Over returns Over without exposing request storage.
func (v ReviewOutcome) Over() bool { return v.over }

// OverCount returns OverCount without exposing request storage.
func (v ReviewOutcome) OverCount() int { return v.overCount }

// OverSafetyCap returns OverSafetyCap without exposing request storage.
func (v ReviewOutcome) OverSafetyCap() bool { return v.overSafetyCap }

// OwnerDecisionID returns OwnerDecisionID without exposing request storage.
func (v ReviewOutcome) OwnerDecisionID() string { return v.ownerDecisionID }

// OwnerResultChanged returns OwnerResultChanged without exposing request storage.
func (v ReviewOutcome) OwnerResultChanged() bool { return v.ownerResultChanged }

// ParkTargetErr returns ParkTargetErr without exposing request storage.
func (v ReviewOutcome) ParkTargetErr() error { return v.parkTargetErr }

// Parks returns Parks without exposing request storage.
func (v ReviewOutcome) Parks() int { return v.parks }

// PipelineSkipped returns PipelineSkipped without exposing request storage.
func (v ReviewOutcome) PipelineSkipped() bool { return v.pipelineSkipped }

// PipelineWrite returns PipelineWrite without exposing request storage.
func (v ReviewOutcome) PipelineWrite() *db.TodoRolePipelineWrite { return v.pipelineWrite }

// Published returns the detached generic-ledger commit facts.
func (v ReviewOutcome) Published() LedgerResult { return v.published }

// Progress returns Progress without exposing request storage.
func (v ReviewOutcome) Progress() taskapp.TerminalEvent { return v.progress }

// Refused returns Refused without exposing request storage.
func (v ReviewOutcome) Refused() bool { return v.refused }

// RefusedCount returns RefusedCount without exposing request storage.
func (v ReviewOutcome) RefusedCount() int { return v.refusedCount }

// RefusedSafetyCap returns RefusedSafetyCap without exposing request storage.
func (v ReviewOutcome) RefusedSafetyCap() bool { return v.refusedSafetyCap }

// ResumedErr returns ResumedErr without exposing request storage.
func (v ReviewOutcome) ResumedErr() error { return v.resumedErr }

// ReviewedAt returns ReviewedAt without exposing request storage.
func (v ReviewOutcome) ReviewedAt() time.Time { return v.reviewedAt }

// Row returns Row without exposing request storage.
func (v ReviewOutcome) Row() *db.TodoRow { return v.row }

// SupersededReason returns SupersededReason without exposing request storage.
func (v ReviewOutcome) SupersededReason() string { return v.supersededReason }

// Unauthorized returns Unauthorized without exposing request storage.
func (v ReviewOutcome) Unauthorized() bool { return v.unauthorized }

// Verdict returns Verdict without exposing request storage.
func (v ReviewOutcome) Verdict() string { return v.verdict }

// Waiting returns Waiting without exposing request storage.
func (v ReviewOutcome) Waiting() *OwnerWait { return v.waiting }

// WaitProgressErr says why the wait could not be parked again.
func (v ReviewOutcome) WaitProgressErr() error { return v.waitProgressErr }

// WasNeedsUser returns WasNeedsUser without exposing request storage.
func (v ReviewOutcome) WasNeedsUser() bool { return v.wasNeedsUser }

// WithdrawGone returns WithdrawGone without exposing request storage.
func (v ReviewOutcome) WithdrawGone() bool { return v.withdrawGone }

// Accepted returns Accepted without exposing request storage.
func (v ReviewEffects) Accepted() bool { return v.accepted }

// Before returns Before without exposing request storage.
func (v ReviewEffects) Before() Todo { return v.before }

// DoneKeys returns DoneKeys without exposing request storage.
func (v ReviewEffects) DoneKeys() [][2]string { return v.doneKeys }

// Notice returns Notice without exposing request storage.
func (v ReviewEffects) Notice() *db.FeedRow { return v.notice }

// Persisted returns Persisted without exposing request storage.
func (v ReviewEffects) Persisted() bool { return v.persisted }

// Row returns Row without exposing request storage.
func (v ReviewEffects) Row() db.TodoRow { return v.row }

// RowEffects returns RowEffects without exposing request storage.
func (v ReviewEffects) RowEffects() RowEffects { return v.rowEffects }

// WithAccepted sets Accepted on a new ReviewClose.
func WithReviewCloseAccepted(v bool) func(*ReviewClose) {
	return func(o *ReviewClose) { o.accepted = v }
}

// WithExempt sets Exempt on a new ReviewClose.
func WithReviewCloseExempt(v TaskCloseExempt) func(*ReviewClose) {
	return func(o *ReviewClose) { o.exempt = v }
}

// WithExpected sets Expected on a new ReviewClose.
func WithReviewCloseExpected(v db.TodoReviewGuard) func(*ReviewClose) {
	return func(o *ReviewClose) { o.expected = v }
}

// WithOwnerDelivery sets OwnerDelivery on a new ReviewClose.
func WithReviewCloseOwnerDelivery(v *OwnerResultDelivery) func(*ReviewClose) {
	return func(o *ReviewClose) { o.ownerDelivery = v }
}

// WithReason sets Reason on a new ReviewClose.
func WithReviewCloseReason(v string) func(*ReviewClose) {
	return func(o *ReviewClose) { o.reason = v }
}

// NewReviewClose builds a ReviewClose request with explicit options.
func NewReviewClose(opts ...func(*ReviewClose)) ReviewClose {
	var v ReviewClose
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// NewReviewClosePtr builds a pointer ReviewClose request with explicit options.
func NewReviewClosePtr(opts ...func(*ReviewClose)) *ReviewClose {
	v := NewReviewClose(opts...)
	return &v
}

// Accepted returns Accepted without exposing request storage.
func (v ReviewClose) Accepted() bool { return v.accepted }

// Exempt returns Exempt without exposing request storage.
func (v ReviewClose) Exempt() TaskCloseExempt { return v.exempt }

// OwnerDelivery returns OwnerDelivery without exposing request storage.
func (v ReviewClose) OwnerDelivery() *OwnerResultDelivery { return v.ownerDelivery }

// Reason returns Reason without exposing request storage.
func (v ReviewClose) Reason() string { return v.reason }

// WithAcceptDisposition sets AcceptDisposition on a new ReviewFacts.
func WithReviewFactsAcceptDisposition(v codereview.AcceptDisposition) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.acceptDisposition = v }
}

// WithAcceptedGaps sets AcceptedGaps on a new ReviewFacts.
func WithReviewFactsAcceptedGaps(v acceptgap.AcceptedGapCheck) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.acceptedGaps = v }
}

// WithAutoReviewID sets AutoReviewID on a new ReviewFacts.
func WithReviewFactsAutoReviewID(v assistantwire.AutoReviewID) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.autoReviewID = v }
}

// WithAutoReviewRound sets AutoReviewRound on a new ReviewFacts.
func WithReviewFactsAutoReviewRound(v int) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.autoReviewRound = v }
}

// WithAutoReviewWaiver sets AutoReviewWaiver on a new ReviewFacts.
func WithReviewFactsAutoReviewWaiver(v *assistantwire.AutoReviewWaiver) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.autoReviewWaiver = v }
}

// WithAutoStartedAt sets AutoStartedAt on a new ReviewFacts.
func WithReviewFactsAutoStartedAt(v time.Time) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.autoStartedAt = v }
}

// WithAutoTaskRound sets AutoTaskRound on a new ReviewFacts.
func WithReviewFactsAutoTaskRound(v int) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.autoTaskRound = v }
}

// WithBefore sets Before on a new ReviewFacts.
func WithReviewFactsBefore(v Todo) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.before = v }
}

// WithCancelChecked sets CancelChecked on a new ReviewFacts.
func WithReviewFactsCancelChecked(v []TodoAgent) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.cancelChecked = v }
}

// WithCancelGone sets CancelGone on a new ReviewFacts.
func WithReviewFactsCancelGone(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.cancelGone = v }
}

// WithChecks sets Checks on a new ReviewFacts.
func WithReviewFactsChecks(v []ReviewCheck) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.checks = v }
}

// WithCoverFingerprint sets CoverFingerprint on a new ReviewFacts.
func WithReviewFactsCoverFingerprint(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.coverFingerprint = v }
}

// WithCoverTargetID sets CoverTargetID on a new ReviewFacts.
func WithReviewFactsCoverTargetID(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.coverTargetID = v }
}

// WithDeadline sets Deadline on a new ReviewFacts.
func WithReviewFactsDeadline(v time.Time) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.deadline = v }
}

// WithDecided sets Decided on a new ReviewFacts.
func WithReviewFactsDecided(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.decided = v }
}

// WithDecision sets Decision on a new ReviewFacts.
func WithReviewFactsDecision(v ReviewDecisionFacts) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.decision = v }
}

// WithDeferredScope sets DeferredScope on a new ReviewFacts.
func WithReviewFactsDeferredScope(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.deferredScope = v }
}

// WithDelivery sets Delivery on a new ReviewFacts.
func WithReviewFactsDelivery(v *ReviewDelivery) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.delivery = v }
}

// WithDeliveryReviewKey sets DeliveryReviewKey on a new ReviewFacts.
func WithReviewFactsDeliveryReviewKey(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.deliveryReviewKey = v }
}

// WithDoneWhen sets DoneWhen on a new ReviewFacts.
func WithReviewFactsDoneWhen(v []string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.doneWhen = v }
}

// WithReviewFactsGiven sets the checks and note as the reviewer wrote them.
func WithReviewFactsGiven(checks []ReviewCheck, note string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.givenChecks, o.givenNote = checks, note }
}

// WithReviewFactsOwnerClaimID sets the owner decision the reviewer named.
func WithReviewFactsOwnerClaimID(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.ownerClaimID = v }
}

// WithFindingDrop sets FindingDrop on a new ReviewFacts.
func WithReviewFactsFindingDrop(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.findingDrop = v }
}

// WithFollowUpID sets FollowUpID on a new ReviewFacts.
func WithReviewFactsFollowUpID(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.followUpID = v }
}

// WithFollowUpMode sets FollowUpMode on a new ReviewFacts.
func WithReviewFactsFollowUpMode(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.followUpMode = v }
}

// WithGapDisposition sets GapDisposition on a new ReviewFacts.
func WithReviewFactsGapDisposition(v acceptgap.Disposition) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.gapDisposition = v }
}

// WithHasPriorReply sets HasPriorReply on a new ReviewFacts.
func WithReviewFactsHasPriorReply(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.hasPriorReply = v }
}

// WithIsMain sets IsMain on a new ReviewFacts.
func WithReviewFactsIsMain(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.isMain = v }
}

// WithLink sets Link on a new ReviewFacts.
func WithReviewFactsLink(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.link = v }
}

// WithLinks sets Links on a new ReviewFacts.
func WithReviewFactsLinks(v []VisualLink) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.links = v }
}

// WithModelLed sets ModelLed on a new ReviewFacts.
func WithReviewFactsModelLed(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.modelLed = v }
}

// WithNote sets Note on a new ReviewFacts.
func WithReviewFactsNote(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.note = v }
}

// WithOutcome sets Outcome on a new ReviewFacts.
func WithReviewFactsOutcome(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.outcome = v }
}

// WithOwnerDecisionID sets OwnerDecisionID on a new ReviewFacts.
func WithReviewFactsOwnerDecisionID(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.ownerDecisionID = v }
}

// WithPark sets Park on a new ReviewFacts.
func WithReviewFactsPark(v Parked) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.park = v }
}

// WithParkChecked sets ParkChecked on a new ReviewFacts.
func WithReviewFactsParkChecked(v time.Time) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.parkChecked = v }
}

// WithParkConnections sets ParkConnections on a new ReviewFacts.
func WithReviewFactsParkConnections(v taskapp.ParkConnections) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.parkConnections = v }
}

// WithParkDelayConsent sets ParkDelayConsent on a new ReviewFacts.
func WithReviewFactsParkDelayConsent(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.parkDelayConsent = v }
}

// WithParkTarget sets ParkTarget on a new ReviewFacts.
func WithReviewFactsParkTarget(v ParkTarget) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.parkTarget = v }
}

// WithPipelinePlannedVerdict sets PipelinePlannedVerdict on a new ReviewFacts.
func WithReviewFactsPipelinePlannedVerdict(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.pipelinePlannedVerdict = v }
}

// WithPipelineReadOnlyBlock sets PipelineReadOnlyBlock on a new ReviewFacts.
func WithReviewFactsPipelineReadOnlyBlock(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.pipelineReadOnlyBlock = v }
}

// WithPipelineRerouted sets PipelineRerouted on a new ReviewFacts.
func WithReviewFactsPipelineRerouted(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.pipelineRerouted = v }
}

// WithPipelineWrite sets PipelineWrite on a new ReviewFacts.
func WithReviewFactsPipelineWrite(v *db.TodoRolePipelineWrite) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.pipelineWrite = v }
}

// WithPreparedImages sets PreparedImages on a new ReviewFacts.
func WithReviewFactsPreparedImages(v []db.DecisionImageInput) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.preparedImages = v }
}

// WithQualityDefect sets QualityDefect on a new ReviewFacts.
func WithReviewFactsQualityDefect(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.qualityDefect = v }
}

// WithReason sets Reason on a new ReviewFacts.
func WithReviewFactsReason(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reason = v }
}

// WithRechecking sets Rechecking on a new ReviewFacts.
func WithReviewFactsRechecking(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.rechecking = v }
}

// WithRestartUserCheck sets RestartUserCheck on a new ReviewFacts.
func WithReviewFactsRestartUserCheck(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.restartUserCheck = v }
}

// WithReversible sets Reversible on a new ReviewFacts.
func WithReviewFactsReversible(v *bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reversible = v }
}

// WithReviewEvidence sets ReviewEvidence on a new ReviewFacts.
func WithReviewFactsReviewEvidence(v *assistantwire.DeliveryVerification) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reviewEvidence = v }
}

// WithReviewFallback sets ReviewFallback on a new ReviewFacts.
func WithReviewFactsReviewFallback(v time.Duration) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reviewFallback = v }
}

// WithReviewer sets Reviewer on a new ReviewFacts.
func WithReviewFactsReviewer(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reviewer = v }
}

// WithReworkCap sets ReworkCap on a new ReviewFacts.
func WithReviewFactsReworkCap(v int) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reworkCap = v }
}

// WithReworkKind sets ReworkKind on a new ReviewFacts.
func WithReviewFactsReworkKind(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.reworkKind = v }
}

// WithSelectorsResolved sets SelectorsResolved on a new ReviewFacts.
func WithReviewFactsSelectorsResolved(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.selectorsResolved = v }
}

// WithSelf sets Self on a new ReviewFacts.
func WithReviewFactsSelf(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.self = v }
}

// WithStaleChecked sets StaleChecked on a new ReviewFacts.
func WithReviewFactsStaleChecked(v []TodoAgent) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.staleChecked = v }
}

// WithStaleGone sets StaleGone on a new ReviewFacts.
func WithReviewFactsStaleGone(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.staleGone = v }
}

// WithStopCheck sets StopCheck on a new ReviewFacts.
func WithReviewFactsStopCheck(v ReviewStopCheck) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.stopCheck = v }
}

// WithStructuredDrop sets StructuredDrop on a new ReviewFacts.
func WithReviewFactsStructuredDrop(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.structuredDrop = v }
}

// WithTerminating sets Terminating on a new ReviewFacts.
func WithReviewFactsTerminating(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.terminating = v }
}

// WithTerminationAt sets TerminationAt on a new ReviewFacts.
func WithReviewFactsTerminationAt(v time.Time) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.terminationAt = v }
}

// WithUserCheck sets UserCheck on a new ReviewFacts.
func WithReviewFactsUserCheck(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.userCheck = v }
}

// WithVerdict sets Verdict on a new ReviewFacts.
func WithReviewFactsVerdict(v string) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.verdict = v }
}

// WithWithdraw sets Withdraw on a new ReviewFacts.
func WithReviewFactsWithdraw(v bool) func(*ReviewFacts) {
	return func(o *ReviewFacts) { o.withdraw = v }
}

// NewReviewFacts builds a ReviewFacts request with explicit options.
func NewReviewFacts(opts ...func(*ReviewFacts)) ReviewFacts {
	var v ReviewFacts
	for _, opt := range opts {
		opt(&v)
	}
	return v
}
