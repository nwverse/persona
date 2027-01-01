package book

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/tokens"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ---- history sweep and promotion ----

// HistoryBriefs is the synchronous batch collaborator for history promotion and sweep pruning.
type HistoryBriefs interface {
	InstallHistory(rows []briefs.ColdPromotion, publisher briefs.HistoryPublisher) bool
	PruneHistory(ids []string) (*briefs.HistoryPrune, bool)
}

// HistoryStages is the reports/stages batch collaborator for the sweep.
type HistoryStages interface {
	RetireCurrent(ids []string) (*stages.HistoryRetire, bool)
}

// HistorySweepDeps wires the side books one history batch needs.
type HistorySweepDeps struct {
	briefs HistoryBriefs
	stages HistoryStages
}

// historyPromoteDeps wires the stage return and brief installation for one promotion batch.
type historyPromoteDeps struct {
	ReturnStages func(map[string]stages.TodoStage, func() bool) bool
	Briefs       HistoryBriefs
}

// SweepHistory owns one cold-history batch. Every lock is a TryLock in the fixed order and a busy lock leaves the
// batch untouched; locks are released in reverse acquisition order.
func (b *Book) SweepHistory(ctx context.Context, now time.Time, deps HistorySweepDeps) (int, error) {
	if !b.window.Enabled() {
		return 0, nil
	}
	archived := 0
	sweepErr := b.window.VisitColdBatch(ctx, now, func(t *Todo) *time.Time { return t.DoneAt }, func(batch records.ColdBatch) {
		if !b.writing.TryLock() {
			return
		}
		defer b.writing.Unlock()
		if !b.reviewWriting.TryLock() {
			return
		}
		defer b.reviewWriting.Unlock()
		ids := batch.IDs()
		prune, ok := deps.briefs.PruneHistory(ids)
		if !ok {
			return
		}
		defer prune.Unlock()
		retire, ok := deps.stages.RetireCurrent(ids)
		if !ok {
			return
		}
		defer retire.Unlock()
		if !b.mu.TryLock() {
			return
		}
		defer b.mu.Unlock()
		if ctx.Err() != nil || batch.Generation() != b.gen.Load() { // any write since the scan, now that none can follow
			return
		}
		for _, c := range batch.Candidates() {
			t := b.rows[c.ID()]
			if t == nil || !historyCandidateMatches(t, c) {
				return
			}
		}
		for _, c := range batch.Candidates() {
			t := b.rows[c.ID()]
			b.indexTodoLocked(t, false)
			b.history.Promote(c.ID())
			delete(b.rows, c.ID())
			if c.Leader() {
				archived++
			}
		}
		retire.Forget()
		prune.ForgetRetired()
		batch.Dropped()
	})
	if archived > 0 && b.cfg.logf != nil {
		b.cfg.logf("task history: archived %d leader tasks", archived)
	}
	return archived, sweepErr
}

func historyCandidateMatches(t *Todo, c records.ColdCandidate) bool {
	revision, updated, supervised := c.Version()
	if !t.ClosedForGood() || t.StateRevision != revision || !records.SameStoredTime(t.UpdatedAt, updated) {
		return false
	}
	if t.Supervision == nil {
		return supervised.IsZero()
	}
	return records.SameStoredTime(t.Supervision.UpdatedAt, supervised)
}

// promoteHistory filters the cold rows, returns their stages under the reports lock and installs the brief batch
// under the briefs lock, then publishes each promoted row in row order.
func (b *Book) promoteHistory(rows map[string]*Todo, deps historyPromoteDeps) bool {
	promotions, returned := make([]briefs.ColdPromotion, 0, len(rows)), map[string]stages.TodoStage{}
	for id, t := range rows {
		if b.rows[id] != nil {
			continue
		}
		h := t.Historical
		var entry *briefs.Entry
		var link briefs.TaskBriefLink
		if h != nil && h.Brief != nil {
			entry, link = h.Brief, briefs.LinkFromRow(h.Link)
		}
		if h != nil && h.Stage != nil {
			returned[id] = *h.Stage
		}
		promotions = append(promotions, briefs.NewColdPromotion(id, entry, link))
	}
	publisher := promotedRows{book: b, rows: rows}
	return deps.ReturnStages(returned, func() bool {
		return deps.Briefs.InstallHistory(promotions, publisher)
	})
}

// promotedRows is the batch-bound named publisher for InstallHistory.
type promotedRows struct {
	book *Book
	rows map[string]*Todo
}

func (p promotedRows) PublishPromoted(id string) {
	t := p.rows[id]
	if t == nil {
		return
	}
	t.Historical = nil
	p.book.rows[id] = t
	p.book.history.Promote(id)
	p.book.indexTodoLocked(t, true)
}

// ---- stopped-agent release ----

// ReleaseStopped persists the stopped links through the store while the write sequence is held, mirrors them in the
// row and returns the links the store actually released. still, when given, is the caller's decision asked again under
// that lock. Links the row no longer has are left to the store.
func (b *Book) ReleaseStopped(ctx context.Context, todoID string, stopped taskapp.AgentLinks, at time.Time, still func() bool) (taskapp.AgentLinks, error) {
	if len(stopped) == 0 {
		return nil, nil
	}
	b.writing.Lock()
	defer b.writing.Unlock()
	if still != nil && !still() {
		return nil, ErrLinksChanged
	}
	released, storeErr := stopped.Release(ctx, b.storeAny(), todoID, at)
	b.mu.Lock()
	if t := b.rows[todoID]; t != nil && len(released) > 0 {
		b.releaseAgentsLocked(t, released, at)
		t.UpdatedAt = at
	}
	b.unlockMutated(todoID)
	return released, storeErr
}

// ---- inbox task creation ----

// CreateInboxTask rechecks the part-of link inside the write sequence, runs the caller's single-use store
// transaction and publishes the new row under the row lock. The commit closure is the existing store transaction and
// must not be retained or called again.
func (b *Book) CreateInboxTask(ctx context.Context, row db.TodoRow, commit func(context.Context, *db.TodoRow) error) (Todo, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if row.PartOf != "" {
		if err := b.EnsureLinks(ctx, "", &row.PartOf, nil); err != nil {
			return Todo{}, errors.Join(taskapp.ErrInvalidPlacement, err)
		}
		if _, err := b.CheckPiecesNow("", pieceEdit{PartOf: &row.PartOf}, nil); err != nil {
			return Todo{}, errors.Join(taskapp.ErrInvalidPlacement, err)
		}
	}
	if err := commit(ctx, &row); err != nil {
		return Todo{}, err
	}
	b.mu.Lock()
	out := b.addRowLocked(ctx, row)
	b.mu.Unlock()
	return out, nil
}

// ---- personal delegation ----

// PersonalDelegateDeps are the root-owned projection, row preparation and personal store for one delegation.
type PersonalDelegateDeps struct {
	store      db.PersonalTodoStore
	project    func(context.Context, Todo) (modapi.PersonalTodo, error)
	newTaskRow func(context.Context, modapi.PersonalTodo) db.TodoRow
}

// personalDelegateCommitError marks a failure of the delegation transaction so the root keeps its error mapping.
type personalDelegateCommitError struct{ err error }

func (e *personalDelegateCommitError) Error() string { return e.err.Error() }
func (e *personalDelegateCommitError) Unwrap() error { return e.err }

// IsPersonalDelegateCommit reports whether err failed the delegation transaction commit.
func IsPersonalDelegateCommit(err error) bool {
	var target *personalDelegateCommitError
	return errors.As(err, &target)
}

// DelegatePersonal runs the personal-to-task delegation inside the write sequence: it re-reads the row, projects
// the personal item, builds the task row, commits the delegation transaction and publishes the task row.
func (b *Book) DelegatePersonal(ctx context.Context, id modapi.PersonalTodoID, deps PersonalDelegateDeps) (modapi.PersonalTodoDelegation, bool, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	current, ok := b.Now(string(id))
	if !ok {
		return modapi.PersonalTodoDelegation{}, false, modapi.ErrPersonalTodoNotFound
	}
	item, err := deps.project(ctx, current)
	if err != nil {
		return modapi.PersonalTodoDelegation{}, false, err
	}
	var task db.TodoRow
	if !item.ScheduleOnly {
		task = deps.newTaskRow(ctx, item)
	}
	scope := todohandoff.NewDelegationScope(db.PersonalTodoLinkKind, item.ID, "")
	var result modapi.PersonalTodoDelegation
	created := false
	txErr := deps.store.Transaction(ctx, func(tx pgx.Tx) error {
		var callErr error
		result, created, callErr = taskapp.DelegatePersonalTodo(ctx, taskapp.StoreOf(item, deps.store), tx, id, scope, &task)
		return callErr
	})
	if txErr != nil {
		return modapi.PersonalTodoDelegation{}, false, &personalDelegateCommitError{err: txErr}
	}
	if created {
		b.AddRow(ctx, task)
	}
	return result, created, nil
}

// ---- marker, token and wake wrappers ----

func (b *Book) CoveredRecorded(ctx context.Context, key string) (bool, error) {
	return b.markers.CoveredRecorded(ctx, key)
}

func (b *Book) RememberCovered(ctx context.Context, marker db.CoveredByWakeMarker) error {
	return b.markers.RememberCovered(ctx, marker)
}

func (b *Book) RememberParents(ctx context.Context, wakes []wakemarks.Delivered) {
	b.markers.RememberParents(ctx, wakes)
}

func (b *Book) ResetParents(ctx context.Context, todoID string, ids []string) {
	b.markers.ResetParents(ctx, todoID, ids)
}

func (b *Book) ParentRecorded(ctx context.Context, id, key string) (bool, error) {
	return b.markers.ParentRecorded(ctx, id, key)
}

func (b *Book) WireTokens(sync *tokens.Sync) { b.tokens = sync }

func (b *Book) ReconcileTokens(machineID string, at time.Time, rows []tokens.Row) {
	b.tokens.Reconcile(machineID, at, rows)
}

func (b *Book) BumpGen() { b.bumpGen() }

// ---- project-scoped integration to-dos ----

// ProjectFacts are the root-owned visibility and completion-policy facts the project routes keep as arbitration.
type ProjectFacts interface {
	Shown(ctx context.Context, ids []string) (shown map[string]bool, untold bool, err error)
	CompletionBlocked(ctx context.Context, id string) error
}

// WindowEvidence returns full rows for the ids, loading cold history details once outside the row lock. A row whose
// details cannot be read is absent; callers fail closed.
func (b *Book) WindowEvidence(ctx context.Context, ids []string) (map[string]db.TodoRow, error) {
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	rows, err := b.ReadSelected(ctx, selected, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string]db.TodoRow, len(rows))
	for _, t := range rows {
		out[t.ID] = RowFromTodo(t)
	}
	return out, nil
}

// ProjectHeader returns the live in-memory row header; a cold or absent row is not filled in.
func (b *Book) ProjectHeader(id string) (db.TodoRow, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.rows[id]
	if t == nil {
		return db.TodoRow{}, false
	}
	return RowFromTodo(*t), true
}

func (b *Book) projectSnaps(ctx context.Context, facts ProjectFacts, ids []string) (map[string]db.ProjectTodoSnap, bool, error) {
	shown, untold, err := facts.Shown(ctx, ids)
	if err != nil || untold {
		return nil, true, err
	}
	rows, err := b.WindowEvidence(ctx, ids)
	if err != nil {
		return nil, true, err
	}
	out := make(map[string]db.ProjectTodoSnap, len(ids))
	for _, id := range ids {
		if r, ok := rows[id]; ok {
			out[id] = db.ProjectTodoSnap{Present: true, Shown: shown[id],
				Fields: db.SnapFieldsDigest(r.Title, r.Notes, r.DoneAt, r.StartError, r.Project, r.UpdatedAt)}
		}
	}
	return out, false, nil
}

func (b *Book) projectSnap(ctx context.Context, facts ProjectFacts, id string) db.ProjectTodoSnap {
	snaps, untold, err := b.projectSnaps(ctx, facts, []string{id})
	if err != nil || untold {
		return db.ProjectTodoSnap{Present: true} // fails closed: not shown, bound to no row
	}
	return snaps[id]
}

// CreateProject runs the create/adopt critical section: writer lock, mapped-target snapshot, the store transaction and
// memory projection. HTTP arbitration and replies stay in the projecttodo layer.
func (b *Book) CreateProject(ctx context.Context, d *db.DB, in db.ProjectTodoCreate, facts ProjectFacts) (db.ProjectTodoCreateResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if in.Row.ID == "" {
		now := time.Now().UTC()
		in.Row.ID = "todo_" + newProjectHex(8)
		in.Row.CreatedAt, in.Row.UpdatedAt = now, now
	}
	var res db.ProjectTodoCreateResult
	var err error
	for try := 0; ; try++ {
		snapID, merr := d.MappedTodoID(ctx, in.Principal.CredentialID, in.SourceKey)
		if merr != nil {
			err = merr
			break
		}
		var snap db.ProjectTodoSnap
		if snapID != "" {
			snap = b.projectSnap(ctx, facts, snapID)
		}
		now := time.Now().UTC()
		in.SnapTodoID, in.Snap = snapID, snap
		in.Row.UpdatedAt = now
		res, err = d.CreateProjectTodo(ctx, in)
		if err != nil || !res.Moved || try == 1 {
			break
		}
	}
	if err == nil && res.Created != nil {
		b.AddRow(ctx, *res.Created)
	}
	return res, err
}

// projectGuardBlocked is the mainline completion policy refusal decided before the update transaction.
type projectGuardBlocked struct{ err error }

func (e *projectGuardBlocked) Error() string { return e.err.Error() }
func (e *projectGuardBlocked) Unwrap() error { return e.err }

// IsProjectGuardBlocked reports whether err is the mainline completion policy refusal.
func IsProjectGuardBlocked(err error) bool {
	var target *projectGuardBlocked
	return errors.As(err, &target)
}

// projectUpdateOutcome carries the published row facts the root effects need after the write boundary releases.
type projectUpdateOutcome struct {
	Result  db.ProjectTodoUpdateResult
	Effects RowEffects
	Applied bool
}

// UpdateProject runs the guarded update critical section and publishes the committed row.
func (b *Book) UpdateProject(ctx context.Context, d *db.DB, in db.ProjectTodoUpdate, edit db.TodoEdit,
	facts ProjectFacts) (projectUpdateOutcome, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	id := in.TodoID
	_ = b.Ensure(ctx, id) // an archived one is read again; unreadable, it is taken as not there
	cur, present := b.ProjectHeader(id)
	done := edit.Done != nil && *edit.Done
	var guard error
	if present && done && cur.DoneAt == nil {
		guard = facts.CompletionBlocked(ctx, id)
	}
	if guard != nil {
		return projectUpdateOutcome{}, &projectGuardBlocked{err: guard}
	}
	if done {
		guardErr := guard
		edit.CloseGuard = func() error { return guardErr } // decided before the transaction, never from live memory in it
	}
	in.Snap = b.projectSnap(ctx, facts, id)
	var res db.ProjectTodoUpdateResult
	var err error
	for try := 0; ; try++ {
		res, err = d.UpdateProjectTodo(ctx, in, edit, time.Now().UTC())
		if err != nil || !res.Moved || try == 1 {
			break
		}
		in.Snap = b.projectSnap(ctx, facts, id)
	}
	out := projectUpdateOutcome{Result: res}
	if err == nil && res.Row != nil {
		effects, applied := b.PublishRow(RowUpdateRequest{
			id: id, row: *res.Row,
		})
		out.Effects, out.Applied = effects, applied
	}
	return out, err
}

// ReadProject runs one return verification with the snapshot retry while holding the write sequence.
func (b *Book) ReadProject(ctx context.Context, d *db.DB, in db.RVInput, facts ProjectFacts) (db.RVResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	for try := 0; ; try++ {
		in.Snap = b.projectSnap(ctx, facts, in.TodoID)
		res, err := d.ReturnVerify(ctx, in)
		if err != nil || !res.Moved || try == 1 {
			return res, err
		}
	}
}

// ProjectMembers runs the scope member read with the snapshot retry while holding the write sequence.
func (b *Book) ProjectMembers(ctx context.Context, d *db.DB, p db.ProjectTodoPrincipal, binding, manager, route string,
	facts ProjectFacts) (db.MembersResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	var res db.MembersResult
	var err error
	for try := 0; ; try++ {
		ids, ierr := d.ScopeTodoIDs(ctx, p.CredentialID)
		if ierr != nil {
			return db.MembersResult{}, ierr
		}
		snaps, untold, serr := b.projectSnaps(ctx, facts, ids)
		if serr != nil || untold {
			return db.MembersResult{}, ErrProjectVisibilityUnknown
		}
		res, err = d.ScopeMembers(ctx, p, binding, manager, route, snaps)
		if err != nil || !res.Moved || try == 1 {
			return res, err
		}
	}
}

// ProjectRecoverOutcome describes one projection recovery after the row memory step.
type ProjectRecoverOutcome struct {
	opKey   string
	next    string
	row     *db.TodoRow
	effects *RowEffects
}

// RecoverProject reads one projection, adopts its row in memory and registers what it came to, all under the write lock.
func (b *Book) RecoverProject(ctx context.Context, d *db.DB, opKey string, register func(next string)) (ProjectRecoverOutcome, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	row, reg, err := d.ReadProjection(ctx, opKey)
	if err != nil {
		return ProjectRecoverOutcome{opKey: opKey}, err
	}
	if reg.State != "pending" && reg.State != "projected" {
		return ProjectRecoverOutcome{opKey: opKey}, nil
	}
	out := ProjectRecoverOutcome{opKey: opKey, next: "projected"}
	switch {
	case reg.State == "projected":
	case row == nil:
		out.next = "retired_before_publish"
	default:
		if _, present := b.ProjectHeader(row.ID); present {
			effects, applied := b.PublishRow(RowUpdateRequest{id: row.ID, row: *row})
			out.row = row
			if applied {
				out.effects = &effects
			}
		} else {
			b.AddRow(context.WithoutCancel(ctx), *row)
			out.row = row
		}
	}
	if reg.State == "pending" {
		register(out.next)
	}
	return out, nil
}

// AdoptProject runs the admin adopt transaction and memory projection.
func (b *Book) AdoptProject(ctx context.Context, d *db.DB, in db.ProjectTodoCreate) (db.ProjectTodoCreateResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if in.Row.ID == "" {
		now := time.Now().UTC()
		in.Row.ID = "todo_" + newProjectHex(8)
		in.Row.CreatedAt, in.Row.UpdatedAt = now, now
	}
	res, err := d.CreateProjectTodo(ctx, in)
	if err == nil && res.Created != nil {
		b.AddRow(ctx, *res.Created)
	}
	return res, err
}

// VerifyProjectScope binds the scope ledger to memory snapshots in one retrying critical section.
func (b *Book) VerifyProjectScope(ctx context.Context, d *db.DB, scopeID string,
	ledger map[string]db.LedgerEntryFacts, seal db.SealRecord, actor string, facts ProjectFacts) (db.VerifyResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	for try := 0; ; try++ {
		ids, err := d.ProjectTodoIDsOfScope(ctx, scopeID)
		if err != nil {
			return db.VerifyResult{}, err
		}
		vis, untold, err := b.projectSnaps(ctx, facts, ids)
		if err != nil {
			return db.VerifyResult{}, err
		}
		if untold {
			return db.VerifyResult{}, ErrProjectVisibilityUnknown
		}
		out, err := d.VerifyProjectTodoScope(ctx, scopeID, ledger, seal, vis, actor)
		if pe, ok := db.AsProjectTodoError(err); !ok || pe.Code != "snapshot_moved" || try == 1 {
			return out, err
		}
	}
}

// EnableProjectScope is the enabling counterpart of VerifyProjectScope.
func (b *Book) EnableProjectScope(ctx context.Context, d *db.DB, scopeID string,
	ledger map[string]db.LedgerEntryFacts, fSha string, seal db.SealRecord, actor string, facts ProjectFacts) error {
	b.writing.Lock()
	defer b.writing.Unlock()
	for try := 0; ; try++ {
		ids, err := d.ProjectTodoIDsOfScope(ctx, scopeID)
		if err != nil {
			return err
		}
		vis, untold, err := b.projectSnaps(ctx, facts, ids)
		if err != nil {
			return err
		}
		if untold {
			return ErrProjectVisibilityUnknown
		}
		err = d.EnableProjectTodoScope(ctx, scopeID, ledger, fSha, seal, vis, actor)
		if pe, ok := db.AsProjectTodoError(err); !ok || pe.Code != "snapshot_moved" || try == 1 {
			return err
		}
	}
}

// ExportHandover binds the handover export to memory snapshots in one retrying critical section.
func (b *Book) ExportHandover(ctx context.Context, d *db.DB, scopeID, kind string, actor string,
	facts ProjectFacts) (*db.HandoverExport, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	for try := 0; ; try++ {
		ids, err := d.ProjectTodoIDsOfScope(ctx, scopeID)
		if err != nil {
			return nil, err
		}
		vis, untold, err := b.projectSnaps(ctx, facts, ids)
		if err != nil {
			return nil, err
		}
		if untold {
			return nil, ErrProjectVisibilityUnknown
		}
		out, err := d.ExportHandover(ctx, scopeID, kind, vis, actor)
		if pe, ok := db.AsProjectTodoError(err); !ok || pe.Code != "snapshot_moved" || try == 1 {
			return out, err
		}
	}
}

// ErrProjectVisibilityUnknown is returned when a permission verdict cannot be told during a project critical section.
var ErrProjectVisibilityUnknown = &db.ProjectTodoError{Status: 503, Code: "visibility_unknown", Layer: "admin", Retryable: true}

func newProjectHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// WithBriefs sets Briefs on a new HistorySweepDeps.
func WithHistorySweepDepsBriefs(v HistoryBriefs) func(*HistorySweepDeps) {
	return func(o *HistorySweepDeps) { o.briefs = v }
}

// WithStages sets Stages on a new HistorySweepDeps.
func WithHistorySweepDepsStages(v HistoryStages) func(*HistorySweepDeps) {
	return func(o *HistorySweepDeps) { o.stages = v }
}

// NewHistorySweepDeps builds a HistorySweepDeps request with explicit options.
func NewHistorySweepDeps(opts ...func(*HistorySweepDeps)) HistorySweepDeps {
	var v HistorySweepDeps
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithNewTaskRow sets NewTaskRow on a new PersonalDelegateDeps.
func WithPersonalDelegateDepsNewTaskRow(v func(context.Context, modapi.PersonalTodo) db.TodoRow) func(*PersonalDelegateDeps) {
	return func(o *PersonalDelegateDeps) { o.newTaskRow = v }
}

// WithProject sets Project on a new PersonalDelegateDeps.
func WithPersonalDelegateDepsProject(v func(context.Context, Todo) (modapi.PersonalTodo, error)) func(*PersonalDelegateDeps) {
	return func(o *PersonalDelegateDeps) { o.project = v }
}

// WithStore sets Store on a new PersonalDelegateDeps.
func WithPersonalDelegateDepsStore(v db.PersonalTodoStore) func(*PersonalDelegateDeps) {
	return func(o *PersonalDelegateDeps) { o.store = v }
}

// NewPersonalDelegateDeps builds a PersonalDelegateDeps request with explicit options.
func NewPersonalDelegateDeps(opts ...func(*PersonalDelegateDeps)) PersonalDelegateDeps {
	var v PersonalDelegateDeps
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// Effects are what publishing the recovered row changed; nil when nothing was published.
func (v ProjectRecoverOutcome) Effects() *RowEffects { return v.effects }

// Next returns Next without exposing request storage.
func (v ProjectRecoverOutcome) Next() string { return v.next }
