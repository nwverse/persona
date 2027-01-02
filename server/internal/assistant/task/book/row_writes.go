package book

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// EnsureLinks warms the graph links for one row before a write or read check.
func (b *Book) EnsureLinks(ctx context.Context, id string, parent *string, after *[]string) error {
	return b.window.EnsureLinks(ctx, id, parent, after)
}

// PinView holds the read-window span for an edit's pre-read and write sequence.
func (b *Book) PinView() func() {
	return b.window.Pin()
}

// InventoryDeps supplies the root-owned projections and collaborators used while publishing a fresh inventory. The
// book keeps LoadOnce, the lock, indexes and history publication; the root supplies the store-shaped inventory reader
// and the stages, observation and brief books.
type InventoryDeps struct {
	inventory          func(context.Context, any) (map[string]*Todo, map[[2]string]string, map[string]string, error)
	attachObservations func(context.Context, map[string]*Todo) error
	stages             func(context.Context) map[string]stages.TodoStage
	loadBriefs         func(context.Context) error
	marksBaseline      func(map[string]TodoMark)
	returnStages       func(map[string]stages.TodoStage, func() bool) bool
	briefs             HistoryBriefs
}

// LoadInventory runs the shared once-only inventory load and publishes its result under the book lock.
func (b *Book) LoadInventory(ctx context.Context, deps InventoryDeps) (bool, error) {
	return records.LoadOnce(ctx, &b.loading, b.Loaded, func(ctx context.Context) error {
		return b.loadInventoryLocked(ctx, deps)
	})
}

func (b *Book) loadInventoryLocked(ctx context.Context, deps InventoryDeps) error {
	b.mu.Lock()
	if b.snapshotSyncing == nil {
		b.snapshotSyncing = make(map[[2]string]bool)
	}
	st := b.storeAny()
	if st == nil {
		defer b.mu.Unlock()
		if b.rows == nil {
			b.rows = make(map[string]*Todo)
			b.activeBySession = make(map[[2]string]string)
			b.spacesByKey = make(map[string]string)
		}
		b.loaded = true
		b.touched()
		if deps.marksBaseline != nil {
			deps.marksBaseline(todoMarks(b.rows))
		}
		return nil
	}

	b.mu.Unlock()
	var err error
	if ctx, _, err = records.SelectInventory(ctx, st); err != nil {
		return err
	}
	if err := b.deleted.Load(ctx, st); err != nil {
		return err
	}

	tmap, active, spaces, err := deps.inventory(ctx, st)
	if err != nil {
		return err
	}

	history := records.NewTodoHistory(st, DecodeSupervision)

	kept := deps.stages(ctx)
	if kept == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errInventoryUnavailable
	}

	for id, stage := range kept {
		if t := tmap[id]; t != nil {
			restoreStage(stage, t)
		}
	}

	if err := deps.attachObservations(ctx, tmap); err != nil {
		return err
	}
	for _, t := range tmap {
		if !t.FollowUpStartFailed() {
			continue
		}
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" {
				active[[2]string{a.MachineID, a.SessionID}] = t.ID
			}
		}
	}

	if err := deps.loadBriefs(ctx); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	b.history = history
	b.rows = tmap
	b.window.Bind(st, &b.mu, &b.gen, tmap,
		func(ctx context.Context, ids []string, transient bool) (map[string]*Todo, error) {
			return b.HistoryRows(ctx, ids, transient, deps)
		},
		func(rows map[string]*Todo) bool {
			return b.promoteHistory(rows, historyPromoteDeps{ReturnStages: deps.returnStages, Briefs: deps.briefs})
		})
	b.childrenByTodo, b.closedByRelation, b.byWorkIdentity = nil, nil, nil

	keepFollowUps := map[string]bool{}
	for _, todo := range tmap {
		if !todo.ClosedForGood() && todo.Supervision != nil && todo.Supervision.Investigation != nil {
			for _, f := range todo.Supervision.Investigation.Items {
				for _, id := range f.Disposition.FollowUpIDs() {
					keepFollowUps[id] = true
				}
			}
		}
	}

	for _, todo := range tmap {
		if !keepFollowUps[todo.ID] && todo.ClosedForGood() && b.history.Index(todo.ID, *todo.DoneAt) {
			b.history.SetHandoff(todo.ID, todo.Supervision.HandoffOnly())
			todo.Notes, todo.Supervision = "", todo.Supervision.Header()
		}
		b.indexTodoLocked(todo, true)
	}

	b.activeBySession = active
	b.spacesByKey = spaces
	b.loaded = true
	b.touched()
	if deps.marksBaseline != nil {
		deps.marksBaseline(todoMarks(b.rows))
	}
	return nil
}

// HistoryRows reads one cold-history page and attaches the root-owned observations and brief/stage projections.
func (b *Book) HistoryRows(ctx context.Context, ids []string, transient bool, deps InventoryDeps) (map[string]*Todo, error) {
	st := b.storeAny()
	store, ok := st.(records.WindowStore)
	if !ok {
		return nil, errInventoryUnavailable
	}
	ctx = db.WithTodoSelection(ctx, ids, transient)
	rows, _, _, err := deps.inventory(ctx, st)
	if err != nil {
		return nil, err
	}
	if transient {
		err = b.history.ReadPage(ctx, records.SelectedIDs(rows), func(id, notes string, v *Supervision) {
			rows[id].Notes, rows[id].Supervision = notes, v
		})
		if err != nil {
			return nil, err
		}
	}
	if err = deps.attachObservations(ctx, rows); err != nil {
		return nil, err
	}
	err = records.HistoryRows(ctx, store, transient, ids, rows, briefs.DecodeRow,
		func(t *Todo, entry *briefs.Entry, head db.TaskBriefHeader, link db.TaskBriefTodoRow, stage *stages.TodoStage) {
			t.Historical = &HistoricalTodo{
				Agents: slices.Clone(t.Agents), Brief: entry, Head: head, Link: link, Stage: stage,
			}
			if stage != nil {
				restoreStage(*stage, t)
			}
		})
	return rows, err
}

func restoreStage(stage stages.TodoStage, t *Todo) {
	t.Stage, t.PRURL, t.PRs, t.StageKind, t.Delivery, t.StageVerified, t.Check =
		stage.Stage, stage.PR, stage.PRs, stage.Kind, stage.Delivery, stage.Verified, stage.Check
	t.PRStatus, t.OtherPRs = stage.PRStatus, stage.OtherPRFacts()
	applyRuntime(stage, t)
}

// Loaded reports whether the first inventory publication has completed.
func (b *Book) Loaded() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.loaded
}

// OpenProjects returns the project slugs of unfinished live rows.
func (b *Book) OpenProjects() []string {
	var filed []string
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.rows {
		if t.DoneAt == nil && t.Project != "" {
			filed = append(filed, t.Project)
		}
	}
	return filed
}

// LoadedTaskOf returns the open originating task currently bound to a machine/session.
func (b *Book) LoadedTaskOf(machineID, sessionID string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	id, ok := b.activeBySession[[2]string{machineID, sessionID}]
	if !ok {
		return Todo{}, false
	}
	t := b.rows[id]
	if t == nil || t.Origin == "" || t.DoneAt != nil && !t.FollowUpStartFailed() {
		return Todo{}, false
	}
	return CopyTodo(t), true
}

// CompletedSession reports the timeout/closing owner state or a completed row still carrying the session.
func (b *Book) CompletedSession(machineID, sessionID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if id, open := b.activeBySession[[2]string{machineID, sessionID}]; open {
		t := b.rows[id]
		if t == nil || t.Supervision == nil {
			return false
		}
		state := t.Supervision.StateOf(*t)
		return state == "timed_out" || state == "timeout_closing"
	}
	for _, t := range b.rows {
		if t.DoneAt == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machineID && a.SessionID == sessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
				return true
			}
		}
	}
	return false
}

// ClosedSessionTask returns the latest hub-closed task the session is still linked to and no open row owns.
func (b *Book) ClosedSessionTask(machineID, sessionID string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if _, open := b.activeBySession[[2]string{machineID, sessionID}]; open {
		return Todo{}, false
	}
	var found *Todo
	for _, t := range b.rows {
		if !HubClosedTask(t) || found != nil && !t.DoneAt.After(*found.DoneAt) {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == machineID && a.SessionID == sessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
				found = t
				break
			}
		}
	}
	if found == nil {
		return Todo{}, false
	}
	return CopyTodo(found), true
}

func HubClosedTask(t *Todo) bool {
	return t.Origin != "" && t.DoneAt != nil && t.StartError == "" &&
		(t.DoneBy == db.DoneByAuto || t.DoneBy == db.DoneByReview) &&
		t.Supervision.StateOf(*t) != ReviewCancelled
}

// ReadSelected returns detached selected rows.
func (b *Book) ReadSelected(ctx context.Context, ids map[string]bool, keep func(Todo) bool, tx ...records.TodoReader) ([]Todo, error) {
	return b.read(ctx, ids, func(t *Todo) bool {
		return keep == nil || keep(CopyTodo(t))
	}, tx...)
}

var errInventoryUnavailable = errors.New("todos service unavailable")

func (b *Book) storeAny() any {
	if b.cfg.store == nil {
		return nil
	}
	return b.cfg.store()
}

// RowCondition is a comparison against a detached row. It never receives the live pointer.
type RowCondition func(Todo) bool

// RowUpdateRequest is one committed row applied to the book.
type RowUpdateRequest struct {
	id    string
	row   db.TodoRow
	guard RowCondition
	// setOrigin moves the live row to row.Origin, for an edit that names one. Every other write leaves the origin alone.
	setOrigin bool
	// ledger is the review that closes the row, published in the same step; the live progress stays.
	ledger *Supervision
}

// RowEffects contains only facts the root needs after the row lock is released.
type RowEffects struct {
	out            Todo
	before         Todo
	doneKeys       [][2]string
	changed        bool
	becameDone     bool
	cancelled      bool
	becameTerminal bool
	wasFailed      bool
	reopened       bool
	reopenedEvent  map[string]any
}

// PublishRow applies a committed row under the row lock and releases it before returning. Root effects run afterwards.
func (b *Book) PublishRow(req RowUpdateRequest) (RowEffects, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.applyRowLocked(req)
}

func (b *Book) applyRowLocked(req RowUpdateRequest) (RowEffects, bool) {
	id, row, guard := req.id, req.row, req.guard
	t, ok := b.rows[id]
	if !ok || guard != nil && !guard(CopyTodo(t)) ||
		t.Kind == db.KindConcern && t.DoneAt == nil && row.DoneAt != nil && row.DoneBy != db.DoneByReported {
		return RowEffects{}, false
	}
	b.indexTodoLocked(t, false)
	b.history.RowWritten(id, t.Supervision != nil)
	if row.DoneAt != nil {
		b.cancelRework(id)
	}
	before := CopyTodo(t)
	if req.ledger != nil {
		next := req.ledger.Clone()
		if t.Supervision != nil {
			next.Progress = OwnCopy(t.Supervision.Progress)
		}
		t.Supervision = next
	}
	t.Title, t.Notes = row.Title, row.Notes
	becameDone := t.DoneAt == nil && row.DoneAt != nil
	cancelled := row.DoneBy == db.DoneByCancelled && t.DoneBy != db.DoneByCancelled
	wasFailed := t.FailedStart()
	becameTerminal := becameDone || (wasFailed && row.DoneAt != nil && (row.StartError == "" || row.DoneBy == db.DoneByCancelled))
	if becameDone {
		now := time.Now()
		for i := range t.Agents {
			if t.Agents[i].Active() {
				t.Agents[i].ResumeInvalidatedAt = now
			}
		}
		b.pruneResumeChecksLocked(now)
	}
	reopened := t.DoneAt != nil && row.DoneAt == nil
	var reopenedEvent map[string]any
	if reopened {
		reopenedEvent = reopenedDetailLocked(t, row)
	}
	if req.setOrigin {
		t.Origin = row.Origin
	}
	t.ApplyCompletion(row.DoneAt, row.DoneBy, row.DoneReason, row.StartError)
	t.ReopenedAt, t.ExternalRun = row.ReopenedAt, cloneExternalRun(row.ExternalRun)
	t.ResetReopenedUserCheck(row.UpdatedAt)
	if reopened {
		t.Check = nil
	}
	t.SetPlan(row)
	b.indexTodoLocked(t, true)
	t.UpdatedAt = row.UpdatedAt
	var doneKeys [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			key := [2]string{a.MachineID, a.SessionID}
			if owner := b.activeBySession[key]; owner != "" && owner != t.ID {
				continue
			}
			if t.DoneAt != nil {
				if becameDone && b.activeBySession[key] == t.ID {
					doneKeys = append(doneKeys, key)
				}
				delete(b.activeBySession, key)
			} else {
				b.activeBySession[key] = t.ID
			}
		}
	}
	out := CopyTodo(t)
	return RowEffects{
		out: out, before: before, doneKeys: doneKeys, changed: true,
		becameDone: becameDone, cancelled: cancelled, becameTerminal: becameTerminal, wasFailed: wasFailed,
		reopened: reopened, reopenedEvent: reopenedEvent,
	}, true
}

// AddRow inserts a committed row and indexes it. The caller owns the write boundary and store transaction.
func (b *Book) AddRow(ctx context.Context, row db.TodoRow) Todo {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.addRowLocked(ctx, row)
}

func (b *Book) addRowLocked(ctx context.Context, row db.TodoRow) Todo {
	id := row.ID
	taskview.Judge(ctx, id, true)
	t := todoFromRow(row)
	if previous := b.rows[id]; previous != nil {
		b.indexTodoLocked(previous, false)
	}
	b.history.Promote(id)
	b.rows[id] = t
	b.indexTodoLocked(t, true)
	return CopyTodo(t)
}

// todoFromRow is the book-owned row conversion. Root retains its identical JSON-facing helper for reads it owns.
func todoFromRow(row db.TodoRow) *Todo {
	images, imageData := todoImageMetadata(row.ID, row.Images)
	t := &Todo{
		Terminal: row.Terminal, ID: row.ID, Title: row.Title, Notes: row.Notes,
		DoneAt: row.DoneAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		Origin: row.Origin, PlanID: row.PlanID, StartError: row.StartError,
		DoneBy: row.DoneBy, DoneReason: row.DoneReason, ReopenedAt: row.ReopenedAt,
		Spaces: make([]TodoSpace, 0), Agents: make([]TodoAgent, 0),
		Images: images, ImageData: imageData, ExternalRun: cloneExternalRun(row.ExternalRun),
	}
	t.SetPlan(row)
	return t
}

func todoImageMetadata(todoID string, rows []db.TodoImage) ([]TodoImage, map[string][]byte) {
	return taskapp.TodoImageMetadata(todoID, rows, func(id, mime string, width, height int, url, name string, size int) TodoImage {
		return TodoImage{ID: id, Mime: mime, Width: width, Height: height, URL: url, Name: name, Size: size}
	})
}

func cloneExternalRun(run *assistantwire.TodoExternalRun) *assistantwire.TodoExternalRun {
	return freshness.CloneExternalRun(run)
}

func reopenedDetailLocked(t *Todo, row db.TodoRow) map[string]any {
	at := row.UpdatedAt
	if row.ReopenedAt != nil {
		at = *row.ReopenedAt
	}
	return map[string]any{
		"todo": t.ID, "done_by": t.DoneBy, "judge": closedByJudgeLocked(t),
		"after": at.Sub(*t.DoneAt).Seconds(), "was_finished": t.StartError == "" && !t.Cancelled(),
	}
}

func closedByJudgeLocked(t *Todo) bool {
	switch {
	case t.DoneBy == db.DoneByAuto:
		return true
	case t.DoneBy == db.DoneByReview && t.Supervision != nil:
		reviews := t.Supervision.Reviews
		for i := len(reviews) - 1; i >= 0; i-- {
			if reviews[i].Verdict == ReviewAccepted {
				return reviews[i].By == "judge"
			}
		}
	}
	return false
}

// FenceReader reports the idle-close fence for the sessions in one write attempt.
type FenceReader func([][2]string) chan struct{}

// CreateRequest is one row creation through the write boundary.
type CreateRequest struct {
	row          db.TodoRow
	bindings     []*repository.CreateBindings
	fence        FenceReader
	prepareRow   func(context.Context, *db.TodoRow)
	recheckLinks func(context.Context, string, db.TodoEdit) (db.TodoEdit, error)
}

type todoCreateStore interface {
	CreateTodo(context.Context, db.TodoRow) error
}

type todoRepositoryStore interface {
	CreateTodoWithRepositories(context.Context, db.TodoRow, repository.CreateBindings) error
}

// Create stores and publishes a new row. The write lock and idle-fence wait/recheck stay inside this operation.
func (b *Book) Create(ctx context.Context, req CreateRequest) (Todo, error) {
	row := req.row
	sessions := responsibleSessions(row.Responsible)
	if err := b.lockWriting(ctx, sessions, req.fence); err != nil {
		return Todo{}, err
	}
	defer b.writing.Unlock()

	var binding *repository.CreateBindings
	if len(req.bindings) > 0 {
		binding = req.bindings[0]
	}
	links := row.PartOf != "" || len(row.After) > 0
	if links {
		if req.recheckLinks != nil {
			edited, err := req.recheckLinks(ctx, "", db.TodoEdit{PartOf: &row.PartOf, After: &row.After})
			if err != nil {
				return Todo{}, err
			}
			row.PartOf, row.After = *edited.PartOf, *edited.After
		}
		if req.prepareRow != nil {
			req.prepareRow(ctx, &row)
		}
		st := b.storeParts()
		if txStore, ok := st.(topology.Store); ok {
			err := topology.TransactGraph(ctx, txStore, time.Now().UTC(), func(w topology.Write) error {
				if _, err := w.Lock(ctx, append([]string{row.PartOf}, row.After...)); err != nil {
					return err
				}
				if err := w.Create(ctx, row, binding); err != nil {
					return err
				}
				return BindLegacyAfter(ctx, w, row.ID, row.After)
			})
			if err != nil {
				return Todo{}, err
			}
			return b.AddRow(ctx, row), nil
		}
		if edges, ok := st.(topology.Edges); ok {
			if err := BindLegacyAfter(ctx, edges, row.ID, row.After); err != nil {
				return Todo{}, err
			}
		}
	}

	if err := db.ValidateTodoAudience(row.Audience); err != nil {
		return Todo{}, err
	}
	if err := db.ValidateTodoItemType(row.ItemType); err != nil {
		return Todo{}, err
	}
	st := b.storeAny()
	row = lifecycle.CreationDefaults(ctx, settingsReader(b.storeParts()), row, row.LifecycleProtected)
	if req.prepareRow != nil {
		req.prepareRow(ctx, &row)
	}
	if binding != nil {
		repoStore, ok := b.storeParts().(todoRepositoryStore)
		if !ok {
			return Todo{}, repository.Problem("store_unavailable")
		}
		if err := repoStore.CreateTodoWithRepositories(ctx, row, *binding); err != nil {
			return Todo{}, err
		}
	} else if store, ok := st.(todoCreateStore); ok {
		if err := store.CreateTodo(ctx, row); err != nil {
			return Todo{}, err
		}
	}
	return b.AddRow(ctx, row), nil
}

func responsibleSessions(r *db.TodoResponsible) [][2]string {
	if r != nil && r.Kind == db.ResponsibleSession && r.SessionID != "" {
		return [][2]string{{r.MachineID, r.SessionID}}
	}
	return nil
}

func (b *Book) lockWriting(ctx context.Context, sessions [][2]string, fence FenceReader) error {
	for {
		b.writing.Lock()
		if fence == nil || len(sessions) == 0 {
			return nil
		}
		ch := fence(sessions)
		if ch == nil {
			return nil
		}
		b.writing.Unlock()
		select {
		case <-ch:
			continue
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func settingsReader(st any) lifecycle.SettingsReader {
	if r, ok := st.(lifecycle.SettingsReader); ok {
		return r
	}
	return nil
}

func BindLegacyAfter(ctx context.Context, st topology.Edges, id string, after []string) error {
	if st == nil {
		return nil
	}
	return topology.SetAfter(ctx, st, id, after, newTodoBlockerID)
}

func newTodoBlockerID() string { return "blk_" + newProjectHex(16) }

type todoDeleteStore interface {
	DeleteTodo(context.Context, string) error
}

// RemoveRequest is the delete boundary and its root-owned validation/archive collaborators.
type RemoveRequest struct {
	id             string
	personal       db.PersonalTodoStore
	check          func(Todo) error
	current        func(string) (Todo, bool)
	hasFindings    func(Todo) bool
	canRemove      func(context.Context, Todo) error
	abandonments   DeletedAbandonmentHost
	ledgerStore    roundbind.SupervisionStore
	persisted      bool
	deletePipeline func(context.Context, string) error
}

// Remove validates, deletes the stored row, evicts the memory row and releases the write boundary. It returns the
// deleted row and the parent ledgers it wrote, also with an error, for root effects after all book locks are released.
func (b *Book) Remove(ctx context.Context, req RemoveRequest) (*Todo, []ParentLedger, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	gone, parents, err := b.removeWriting(ctx, req)
	if err == nil && req.deletePipeline != nil {
		if err = req.deletePipeline(ctx, req.id); err != nil {
			gone = nil
		}
	}
	return gone, parents, err
}

// removeWriting is Remove under the to-do writer. It holds the ledger writer as well while parent ledgers change.
func (b *Book) removeWriting(ctx context.Context, req RemoveRequest) (*Todo, []ParentLedger, error) {
	var parents []ParentLedger
	undo := func() {}
	if current, ok := req.current(req.id); ok {
		if req.check != nil {
			if err := req.check(current); err != nil {
				return nil, nil, err
			}
		}
		archives := current.Cancelled() && req.hasFindings != nil && req.hasFindings(current)
		if archives {
			b.reviewWriting.Lock()
			defer b.reviewWriting.Unlock()
		}
		if req.canRemove != nil {
			if err := req.canRemove(ctx, current); err != nil {
				return nil, nil, err
			}
		}
		if archives && req.abandonments != nil {
			undo = func() {
				ids := make([]string, 0, len(parents))
				for _, p := range parents {
					ids = append(ids, p.id)
				}
				cleared, _ := b.archiveAbandonmentsLocked(context.WithoutCancel(ctx), req, current, false, ids)
				parents = append(parents, cleared...)
			}
			var err error
			if parents, err = b.archiveAbandonmentsLocked(ctx, req, current, true, req.abandonments.DeletedAbandonmentParents(current.ID)); err != nil {
				undo()
				return nil, parents, err
			}
		}
	}

	if req.personal != nil {
		if err := req.personal.DeletePersonalTodo(ctx, req.id); err != nil {
			undo()
			return nil, parents, err
		}
	} else if store, ok := b.storeAny().(todoDeleteStore); ok {
		if err := store.DeleteTodo(ctx, req.id); err != nil {
			undo()
			return nil, parents, err
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.evictDeletedLocked(req.id), parents, nil
}

func (b *Book) evictDeletedLocked(id string) *Todo {
	cur, ok := b.rows[id]
	if !ok {
		return nil
	}
	b.deleted.Deleted(id, cur.RequireAcceptedAfter)
	for _, a := range cur.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			delete(b.activeBySession, [2]string{a.MachineID, a.SessionID})
		}
	}
	for _, sp := range cur.Spaces {
		delete(b.spacesByKey, db.TodoSpaceKey(sp.MachineID, sp.Space))
	}
	snap := CopyTodo(cur)
	if b.cfg.deleted != nil {
		b.cfg.deleted(snap)
	}
	b.indexTodoLocked(cur, false)
	b.history.Promote(id)
	delete(b.rows, id)
	return &snap
}

type todoSpaceStore interface {
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
}

// spaceAttachment is the target identity and linked-at time root needs for the post-lock session fan-out.
type spaceAttachment struct {
	Key      string
	LinkedAt time.Time
}

// AttachSpace links a space and keeps the store/memory boundary in the book.
func (b *Book) AttachSpace(ctx context.Context, todoID, mid, space string) (spaceAttachment, error) {
	b.writing.Lock()
	now := time.Now().UTC()
	key := db.TodoSpaceKey(mid, space)

	b.mu.RLock()
	holder := b.spacesByKey[key]
	b.mu.RUnlock()
	var keep db.KeptLinks
	if holder != "" && holder != todoID {
		keep = b.keptLinks(holder, mid, key, now)
	}

	oldTodoID := ""
	if st, ok := b.storeAny().(todoSpaceStore); ok {
		var err error
		oldTodoID, err = st.LinkTodoSpace(ctx, todoID, mid, space, now, keep)
		if err != nil {
			b.writing.Unlock()
			return spaceAttachment{}, err
		}
	} else {
		b.mu.RLock()
		t, ok := b.rows[todoID]
		if ok {
			if oldID, has := b.spacesByKey[key]; has && oldID != todoID {
				oldTodoID = oldID
			}
		}
		done := ok && t.DoneAt != nil
		b.mu.RUnlock()
		if !ok {
			b.writing.Unlock()
			return spaceAttachment{}, db.ErrTodoNotFound
		}
		if done {
			b.writing.Unlock()
			return spaceAttachment{}, db.ErrTodoCompleted
		}
	}

	b.mu.Lock()
	if oldTodoID != "" && oldTodoID != todoID {
		if oldTodoID == holder {
			b.keepLinksLocked(oldTodoID, mid, key, keep)
		}
		if oldT := b.rows[oldTodoID]; oldT != nil {
			b.dropSpaceLocked(oldT, mid, space, now)
		}
	}
	if target := b.rows[todoID]; target != nil {
		found := false
		for i := range target.Spaces {
			if target.Spaces[i].MachineID == mid && target.Spaces[i].Space == space {
				target.Spaces[i].LinkedAt = now
				found = true
				break
			}
		}
		if !found {
			target.Spaces = append(target.Spaces, TodoSpace{MachineID: mid, Space: space, LinkedAt: now})
		}
		b.spacesByKey[key] = todoID
		target.UpdatedAt = now
	}
	b.unlockMutated(todoID)
	b.writing.Unlock()
	return spaceAttachment{Key: key, LinkedAt: now}, nil
}

// DetachSpace removes a space and its derived agents while keeping the durable link record.
func (b *Book) DetachSpace(ctx context.Context, todoID, mid, space string) error {
	b.writing.Lock()
	key := db.TodoSpaceKey(mid, space)

	b.mu.RLock()
	t, ok := b.rows[todoID]
	found := false
	if ok {
		for _, sp := range t.Spaces {
			if sp.MachineID == mid && sp.Space == space {
				found = true
				break
			}
		}
	}
	b.mu.RUnlock()
	if !found {
		b.writing.Unlock()
		return db.ErrTodoNotFound
	}
	now := time.Now().UTC()
	keep := b.keptLinks(todoID, mid, key, now)
	if st, ok := b.storeAny().(todoSpaceStore); ok {
		if err := st.UnlinkTodoSpace(ctx, todoID, mid, space, keep); err != nil {
			b.writing.Unlock()
			return err
		}
	}
	b.mu.Lock()
	b.keepLinksLocked(todoID, mid, key, keep)
	if cur := b.rows[todoID]; cur != nil {
		b.dropSpaceLocked(cur, mid, space, now)
		delete(b.spacesByKey, key)
	}
	b.unlockMutated(todoID)
	b.writing.Unlock()
	return nil
}

// RenameSpace migrates a space key and either reuses or voids the previous link. It returns whether the old link was voided.
func (b *Book) RenameSpace(ctx context.Context, mid, oldSpace, newSpace string) (voided bool, ok bool) {
	b.writing.Lock()
	now := time.Now().UTC()
	oldKey := db.TodoSpaceKey(mid, oldSpace)
	newKey := db.TodoSpaceKey(mid, newSpace)

	b.mu.RLock()
	_, voided = b.spacesByKey[newKey]
	holder := b.spacesByKey[oldKey]
	b.mu.RUnlock()
	if holder == "" {
		b.writing.Unlock()
		return false, false
	}
	keep := b.keptLinks(holder, mid, oldKey, now)
	if st, ok := b.storeAny().(todoSpaceStore); ok {
		var err error
		voided, err = st.RenameTodoSpace(ctx, mid, oldSpace, newSpace, keep)
		if err != nil {
			if b.cfg.logf != nil {
				b.cfg.logf("rename space: migrate todo spaces in db from %s/%s to %s failed: %v", mid, oldSpace, newSpace, err)
			}
			b.writing.Unlock()
			return false, false
		}
	}
	if voided {
		b.mu.Lock()
		b.keepLinksLocked(holder, mid, oldKey, keep)
		b.unlockMutated(holder)
		b.voidSpaceLocked(mid, oldSpace, now)
	} else {
		b.renameSpaceLocked(mid, oldSpace, newSpace, now)
	}
	b.writing.Unlock()
	return voided, true
}

func (b *Book) keptLinks(id, mid, key string, at time.Time) db.KeptLinks {
	return db.KeptLinks{At: at, Sessions: b.SpaceLinks(id, mid, key)}
}

func (b *Book) keepLinksLocked(id, mid, key string, keep db.KeptLinks) {
	t := b.rows[id]
	if t == nil || len(keep.Sessions) == 0 {
		return
	}
	at := keep.At
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.Source != "space" || a.Via != key || a.MachineID != mid || !slices.Contains(keep.Sessions, a.SessionID) {
			continue
		}
		a.Source, a.Via = "manual", ""
		if a.ReleasedAt == nil {
			a.ReleasedAt = &at
		}
		if a.DismissedAt == nil {
			a.DismissedAt = &at
		}
		if run := [2]string{mid, a.SessionID}; b.activeBySession[run] == id {
			delete(b.activeBySession, run)
		}
	}
}

func (b *Book) renameSpaceLocked(mid, oldSpace, newSpace string, now time.Time) {
	oldKey := db.TodoSpaceKey(mid, oldSpace)
	newKey := db.TodoSpaceKey(mid, newSpace)
	b.mu.Lock()
	defer b.mu.Unlock()
	tid, exists := b.spacesByKey[oldKey]
	if !exists {
		return
	}
	delete(b.spacesByKey, oldKey)
	b.spacesByKey[newKey] = tid
	if t := b.rows[tid]; t != nil {
		for i := range t.Spaces {
			if t.Spaces[i].MachineID == mid && t.Spaces[i].Space == oldSpace {
				t.Spaces[i].Space = newSpace
				break
			}
		}
		for i := range t.Agents {
			if t.Agents[i].Source == "space" && t.Agents[i].Via == oldKey {
				t.Agents[i].Via = newKey
			}
		}
		t.UpdatedAt = now
	}
}

func (b *Book) voidSpaceLocked(mid, oldSpace string, now time.Time) {
	oldKey := db.TodoSpaceKey(mid, oldSpace)
	b.mu.Lock()
	defer b.mu.Unlock()
	tid, exists := b.spacesByKey[oldKey]
	if !exists {
		return
	}
	delete(b.spacesByKey, oldKey)
	if t := b.rows[tid]; t != nil {
		b.dropSpaceLocked(t, mid, oldSpace, now)
	}
}

// AgentLink is the detached request for one membership write.
type AgentLinkRequest struct {
	todoID, machineID, sessionID, title, cwd, agent, startError, source, via string
	allowDone, recoverStartFailed, started                                   bool
	recovered                                                                *proto.Session
	replacement                                                              *taskapp.Replacement
	planID                                                                   string
	beforeWrite                                                              func() error
	still                                                                    func() bool
	storeLink                                                                func(time.Time) ([]string, error)
	handedOver                                                               func(Todo) bool
	fixedLinkedAt                                                            time.Time
	linkedAt                                                                 *time.Time
	fence                                                                    FenceReader
	rounds                                                                   RoundRecorder
	introduced                                                               func(string, string)
	conversation                                                             func(context.Context, string, string) (Todo, bool, error)
	knownSessions                                                            func(context.Context, string) (map[string]bool, bool)
	planSettle                                                               func(string, func() error) error
	linkRevisions                                                            func(context.Context, []string) map[string]int64
}

// RoundRecorder is the task-round index update made while the row lock is held.
type RoundRecorder interface {
	Linked(string, proto.Session, time.Time, time.Time, bool)
}

// agentLinkResult carries facts root uses after the write lock is released.
type agentLinkResult struct {
	LinkedAt        time.Time
	RecoveredFailed bool
}

type agentLinkStore interface {
	LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
}

// LinkAgent performs the membership store write and row update in the write boundary.
func (b *Book) LinkAgent(ctx context.Context, req AgentLinkRequest, runs ...*db.TodoRun) (agentLinkResult, error) {
	sessions := [][2]string{{req.machineID, req.sessionID}}
	fence := req.fence
	if req.allowDone {
		fence = nil
	}
	if err := b.lockWriting(ctx, sessions, fence); err != nil {
		return agentLinkResult{}, err
	}
	defer b.writing.Unlock()

	var result agentLinkResult
	apply := func() error {
		if req.still != nil && !req.still() {
			return ErrLinksChanged
		}
		if req.beforeWrite != nil {
			if err := req.beforeWrite(); err != nil {
				return err
			}
		}
		return b.linkAgentLocked(ctx, req, runs, &result)
	}
	if req.planSettle != nil {
		if err := req.planSettle(req.planID, apply); err != nil {
			return result, err
		}
	} else if err := apply(); err != nil {
		return result, err
	}
	return result, nil
}

func (b *Book) linkAgentLocked(ctx context.Context, req AgentLinkRequest, runs []*db.TodoRun, result *agentLinkResult) error {
	if req.conversation != nil {
		bound, isolated, err := req.conversation(ctx, req.machineID, req.sessionID)
		if err != nil {
			return err
		}
		if isolated && bound.ID != req.todoID {
			return i18n.Err("assistant-task_conversation.different_binding")
		}
		if isolated && bound.ID == taskapp.ConversationID(proto.Session{MachineID: req.machineID, SessionID: req.sessionID}) {
			req.via = taskapp.ConversationVia
		}
	}

	now := time.Now().UTC()
	linkedAt := req.fixedLinkedAt
	if linkedAt.IsZero() {
		linkedAt = managerhost.EffectiveLinkTime(ctx, now)
	}
	result.LinkedAt = linkedAt
	before, _ := b.Now(req.todoID)
	leavesSomeday := req.handedOver != nil && before.SomedayUntil != nil && req.handedOver(before)
	if req.recovered != nil && req.knownSessions != nil {
		linked, ok := req.knownSessions(ctx, req.machineID)
		if !ok || startfailure.SessionBelongsToOtherTodo(*req.recovered, req.todoID, linked) {
			return i18n.Err("assistant-tasks.start_outcome_unknown")
		}
	}
	if req.cwd != "" && !identity.InSpace(req.cwd) {
		b.mu.RLock()
		if t := b.rows[req.todoID]; t != nil {
			for _, a := range t.Agents {
				if a.MachineID == req.machineID && a.SessionID == req.sessionID && identity.InSpace(a.Cwd) {
					req.cwd = a.Cwd
				}
			}
		}
		b.mu.RUnlock()
	}

	st := b.storeAny()
	storeUsed := req.storeLink != nil || st != nil
	var releasedIDs []string
	var err error
	if req.storeLink != nil {
		releasedIDs, err = req.storeLink(linkedAt)
		if err != nil {
			return err
		}
	} else if store, ok := st.(agentLinkStore); ok {
		if req.recovered != nil {
			var run *db.TodoRun
			if len(runs) > 0 {
				run = runs[0]
			}
			inserted, released, err := store.AutoLinkUnlinkedTodoAgent(ctx, req.todoID, req.machineID, req.sessionID, req.title, req.cwd, req.agent, req.startError, req.source, req.via, linkedAt, run)
			if err != nil {
				return err
			}
			if !inserted {
				return i18n.Err("assistant-tasks.start_outcome_unknown")
			}
			releasedIDs = released
		} else {
			link := store.LinkTodoAgentWithSource
			if req.allowDone {
				link = store.LinkTodoAgentOfDoneTask
			} else if leavesSomeday {
				link = taskapp.HandedOverLink(store)
			}
			released, err := link(ctx, req.todoID, req.machineID, req.sessionID, req.title, req.cwd, req.agent, req.startError, req.source, req.via, linkedAt, runs...)
			if err != nil {
				return err
			}
			releasedIDs = released
		}
	} else {
		t, ok := b.Now(req.todoID)
		if !ok {
			return db.ErrTodoNotFound
		}
		if t.DoneAt != nil && !req.allowDone && !(req.recoverStartFailed && req.startError == "" && t.FailedStart()) {
			return db.ErrTodoCompleted
		}
		if req.recovered != nil {
			for _, a := range t.Agents {
				if a.MachineID == req.machineID && proto.SessionNamesID(*req.recovered, a.SessionID) {
					return i18n.Err("assistant-tasks.start_outcome_unknown")
				}
			}
		}
	}

	if req.replacement != nil {
		req.replacement.Release(ctx, st, req.todoID, ActiveAgentLinks(before.Agents), req.machineID, req.sessionID, linkedAt)
	}

	syncIDs := append(slices.Clone(releasedIDs), req.todoID)
	var revisions map[string]int64
	if storeUsed && req.linkRevisions != nil {
		revisions = req.linkRevisions(ctx, syncIDs)
	}

	b.mu.Lock()
	for oid, other := range b.rows {
		if oid == req.todoID {
			continue
		}
		if other.ReleaseSession(req.machineID, req.sessionID, linkedAt, now, !storeUsed) {
			b.cutoffs.Touch(oid)
		}
	}

	if target, ok := b.rows[req.todoID]; ok {
		hadActiveAgentBefore := target.HasRunningAgent()
		if req.recoverStartFailed && req.startError == "" && target.FailedStart() {
			result.RecoveredFailed = true
			b.applyStartFailureLocked(target, nil, "", now, target.StateRevision+1)
		}
		if req.replacement != nil {
			b.releaseAgentsLocked(target, req.replacement.Released(), linkedAt)
		}
		was := target.RecordAgentLink(TodoAgent{
			MachineID: req.machineID, SessionID: req.sessionID, LinkedAt: linkedAt,
			Title: req.title, Cwd: req.cwd, Agent: req.agent, StartError: req.startError,
			Source: req.source, Via: req.via,
		})
		if req.rounds != nil {
			req.rounds.Linked(req.todoID, proto.Session{MachineID: req.machineID, SessionID: req.sessionID}, linkedAt, was, len(runs) > 0 || req.started)
		}
		if req.source == "assistant_start" || req.source == sourceSpawned || req.source == SourceReview || req.source == "dispatched" {
			if req.introduced != nil {
				req.introduced(req.machineID, req.sessionID)
			}
		}
		target.UpdatedAt = now
		if leavesSomeday {
			target.SomedayUntil = nil
		}
		if !storeUsed && !result.RecoveredFailed && target.DoneAt == nil && req.startError == "" && (leavesSomeday || !hadActiveAgentBefore) {
			target.StateRevision++
		}
		if target.Supervision != nil && target.Supervision.Progress != nil && target.Supervision.Progress.Kind == "done" &&
			(target.Supervision.Progress.Machine != req.machineID || target.Supervision.Progress.Session != req.sessionID) {
			v := target.Supervision.Clone()
			v.Progress = nil
			target.Supervision = v
		}
		if target.DoneAt == nil {
			b.activeBySession[[2]string{req.machineID, req.sessionID}] = req.todoID
		}
		if req.linkedAt != nil {
			*req.linkedAt = linkedAt
		}
	}
	ApplyLinkRevisions(b.rows, revisions)
	b.unlockMutated(syncIDs...)
	return nil
}

// AttachSpaceAgent checks the space ownership under W and then performs the membership write in the same boundary.
func (b *Book) AttachSpaceAgent(ctx context.Context, todoID, mid, key string, linkedAt time.Time, session proto.Session, req AgentLinkRequest) (bool, error) {
	req.machineID, req.sessionID = mid, session.SessionID
	req.title, req.cwd, req.agent, req.startError = session.Title, session.Cwd, session.Agent, session.StartError
	req.source, req.via = "space", key
	req.allowDone = false
	if err := b.lockWriting(ctx, [][2]string{{mid, session.SessionID}}, req.fence); err != nil {
		return false, err
	}
	defer b.writing.Unlock()

	b.mu.RLock()
	current := false
	if target := b.rows[todoID]; target != nil && b.spacesByKey[key] == todoID {
		for _, sp := range target.Spaces {
			if db.TodoSpaceKey(sp.MachineID, sp.Space) == key && sp.LinkedAt.Equal(linkedAt) {
				current = true
				break
			}
		}
	}
	alreadyLinked := b.activeBySession[[2]string{mid, session.SessionID}] == todoID
	b.mu.RUnlock()
	if !current || alreadyLinked {
		return false, nil
	}
	var result agentLinkResult
	if err := b.linkAgentLocked(ctx, req, nil, &result); err != nil {
		return false, err
	}
	return true, nil
}

// ErrLinksChanged means a link decision was stale by the time the write boundary was held.
var ErrLinksChanged = errors.New("the to-do's Agents changed since this was decided")

// ErrGuardRefused is a conditional row check that declined the write without a store error.
var ErrGuardRefused = errors.New("row guard refused")

func ActiveAgentLinks(agents []TodoAgent) taskapp.AgentLinks {
	var links taskapp.AgentLinks
	for _, a := range agents {
		if a.Active() {
			links = append(links, taskapp.NewAgentLink(a.MachineID, a.SessionID, a.LinkedAt, a.Cwd))
		}
	}
	return links
}

// FailAttemptRequest is one launch-failure write. The store failure is prepared by the root but invoked inside the
// book's write boundary at the original point.
type FailAttemptRequest struct {
	id, reason  string
	planID      string
	noRound     bool
	keep        func(Todo) bool
	current     func(string) (Todo, bool)
	storeFail   func(time.Time) (*db.TodoRow, error)
	unlinkAgent func(context.Context, string, string, string) error
	planSettle  func(string, func() error) error
}

// failAttemptResult is the detached row and invalidation facts for post-lock effects.
type failAttemptResult struct {
	Applied      bool
	Before       Todo
	After        Todo
	FailKeys     [][2]string
	BecameFailed bool
	PriorRound   bool
	WasOpen      bool
}

// FailAttempt records a launch failure in the plan/write boundary.
func (b *Book) FailAttempt(ctx context.Context, req FailAttemptRequest) (failAttemptResult, error) {
	var result failAttemptResult
	apply := func() error {
		if t, ok := req.current(req.id); ok && t.IsConcern() {
			return nil
		}
		if req.keep != nil {
			if t, ok := req.current(req.id); !ok || !req.keep(t) {
				return nil
			}
		}
		now := time.Now().UTC()
		if req.noRound && req.unlinkAgent != nil {
			if cur, ok := req.current(req.id); ok && !cur.ClosedForGood() {
				for _, a := range cur.Agents {
					if a.ReleasedAt != nil && a.DismissedAt != nil {
						continue
					}
					if err := req.unlinkAgent(ctx, req.id, a.MachineID, a.SessionID); err != nil {
						return err
					}
				}
			}
		}

		var row db.TodoRow
		if req.storeFail != nil {
			saved, err := req.storeFail(now)
			if err != nil {
				return err
			}
			row = *saved
		} else if cur, ok := req.current(req.id); ok && cur.ClosedForGood() {
			return db.ErrTodoCompleted
		} else {
			row = RowFromTodo(cur)
			row.ProjectStartFailure(req.reason, now)
		}

		b.mu.Lock()
		defer b.mu.Unlock()
		t := b.rows[req.id]
		if t == nil {
			return db.ErrTodoNotFound
		}
		result.Before = CopyTodo(t)
		if req.noRound {
			rel := row.UpdatedAt
			for i := range t.Agents {
				a := &t.Agents[i]
				if a.ReleasedAt == nil || a.DismissedAt == nil {
					if a.ReleasedAt == nil {
						a.ReleasedAt = &rel
					}
					if a.DismissedAt == nil {
						a.DismissedAt = &rel
					}
					if a.StartError == "" {
						a.StartError = row.StartError
					}
				}
			}
		}
		result.PriorRound = t.HasPriorAgentRound()
		result.WasOpen = t.DoneAt == nil
		result.BecameFailed = t.DoneAt == nil && row.StartError != "" && !result.PriorRound
		b.applyStartFailureLocked(t, row.DoneAt, row.StartError, row.UpdatedAt, row.StateRevision)
		result.After = CopyTodo(t)
		for _, a := range t.Agents {
			if result.PriorRound && a.StartError == "" {
				continue
			}
			key := [2]string{a.MachineID, a.SessionID}
			if b.activeBySession[key] == req.id {
				result.FailKeys = append(result.FailKeys, key)
				delete(b.activeBySession, key)
			}
		}
		result.Applied = true
		return nil
	}

	b.writing.Lock()
	defer b.writing.Unlock()
	if req.planSettle != nil {
		if err := req.planSettle(req.planID, apply); err != nil {
			return result, err
		}
	} else if err := apply(); err != nil {
		return result, err
	}
	return result, nil
}

func RowFromTodo(t Todo) db.TodoRow {
	row := db.TodoRow{
		ID: t.ID, Title: t.Title, Notes: t.Notes, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt,
		UpdatedAt: t.UpdatedAt, Origin: t.Origin, PlanID: t.PlanID, StartError: t.StartError,
		DoneBy: t.DoneBy, DoneReason: t.DoneReason, ReopenedAt: t.ReopenedAt,
		ExternalRun: cloneExternalRun(t.ExternalRun),
	}
	t.KeepPlan(&row)
	return row
}

// AutoDoneRequest is the automatic completion boundary.
type AutoDoneRequest struct {
	id, reason      string
	work            time.Time
	runs            []*db.TodoRun
	current         func(string) (Todo, bool)
	refreshLogical  func()
	closeCheck      func(context.Context, Todo) error
	closeGuard      func() error
	memoryGuard     func(Todo, db.TodoRow) error
	protectionGuard db.TodoProtectionGuard
}

// autoDoneResult reports the applied row and any memory-mode guard error.
type autoDoneResult struct {
	Applied    bool
	Effects    RowEffects
	GuardError error
}

// AutoDone performs the conditional store completion and applies the committed row in one write boundary.
func (b *Book) AutoDone(ctx context.Context, req AutoDoneRequest) (autoDoneResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if req.refreshLogical != nil {
		req.refreshLogical()
	}
	if t, ok := req.current(req.id); ok && t.DoneAt == nil && req.closeCheck != nil {
		if err := req.closeCheck(ctx, t); err != nil {
			return autoDoneResult{}, err
		}
	}
	if req.closeGuard != nil {
		if err := req.closeGuard(); err != nil {
			return autoDoneResult{}, err
		}
	}
	if req.protectionGuard != nil {
		if err := req.protectionGuard(ctx, nil, db.TodoRow{ID: req.id}); err != nil {
			return autoDoneResult{}, err
		}
	}
	now := time.Now().UTC()
	var row db.TodoRow
	st := b.storeAny()
	if store, ok := st.(db.TodoAutoDoneStore); ok {
		saved, applied, err := db.AutoDoneTodoWithProtection(ctx, store, req.id, req.reason, now, req.work, req.closeGuard, req.protectionGuard, req.runs...)
		if errors.Is(err, db.ErrTodoNotFound) {
			return autoDoneResult{}, nil
		}
		if err != nil || !applied {
			return autoDoneResult{}, err
		}
		row = *saved
	} else {
		t, ok := req.current(req.id)
		if !ok {
			return autoDoneResult{}, nil
		}
		row = db.TodoRow{
			ID: t.ID, Title: t.Title, Notes: t.Notes, CreatedAt: t.CreatedAt, Origin: t.Origin,
			PlanID: t.PlanID, ReopenedAt: t.ReopenedAt,
			DoneAt: &now, DoneBy: db.DoneByAuto, DoneReason: req.reason, UpdatedAt: now,
		}
		t.KeepPlan(&row)
		row.StateRevision++
	}

	result := autoDoneResult{}
	b.mu.Lock()
	effects, ok := b.applyRowLocked(RowUpdateRequest{
		id: req.id, row: row,
		guard: func(t Todo) bool {
			if st == nil && req.memoryGuard != nil {
				if err := req.memoryGuard(t, row); err != nil {
					if errors.Is(err, ErrGuardRefused) {
						return false
					}
					result.GuardError = err
					return false
				}
			}
			result.Effects.before = t
			return true
		},
	})
	b.mu.Unlock()
	if !ok {
		return result, nil
	}
	result.Applied = true
	result.Effects = effects
	return result, nil
}

// RetryFailureRequest reopens a failed start through the idle fence and store retry.
type RetryFailureRequest struct {
	id        string
	failureAt []time.Time
	fence     FenceReader
	current   func(string) (Todo, bool)
}

// RetryFailure stores the retry and applies the row in the same write boundary.
func (b *Book) RetryFailure(ctx context.Context, req RetryFailureRequest) (RowEffects, *db.TodoRun, bool, error) {
	cur, ok := req.current(req.id)
	if !ok {
		return RowEffects{}, nil, false, db.ErrTodoNotFound
	}
	sessions := TodoProtectedSessions(cur, nil)
	if err := b.lockWriting(ctx, sessions, req.fence); err != nil {
		return RowEffects{}, nil, false, err
	}
	defer b.writing.Unlock()

	now := time.Now().UTC()
	row := db.TodoRow{ID: cur.ID, Title: cur.Title, Notes: cur.Notes, CreatedAt: cur.CreatedAt, UpdatedAt: now,
		Origin: cur.Origin, PlanID: cur.PlanID, ReopenedAt: &now}
	cur.KeepPlan(&row)
	row.SomedayUntil = nil
	row.EndExternalWait()
	row.SeenAt, row.AutoSeenUndone = nil, false

	var run *db.TodoRun
	var saved *db.TodoRow
	st := b.storeAny()
	if store, ok := st.(interface {
		RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	}); ok {
		var err error
		saved, run, err = store.RetryTodo(ctx, req.id, now, req.failureAt...)
		if err != nil {
			return RowEffects{}, nil, false, err
		}
	} else if mem, _ := req.current(req.id); len(req.failureAt) == 0 || mem.DoneAt != nil && mem.DoneAt.Equal(req.failureAt[0]) {
		row.StateRevision = mem.StateRevision + 1
		saved = &row
	}
	if saved == nil {
		return RowEffects{}, nil, false, nil
	}
	b.mu.Lock()
	effects, _ := b.applyRowLocked(RowUpdateRequest{id: req.id, row: *saved})
	b.mu.Unlock()
	return effects, run, true, nil
}

func TodoProtectedSessions(t Todo, nextResp *db.TodoResponsible) [][2]string {
	var out [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && a.SessionID != "" {
			out = append(out, [2]string{a.MachineID, a.SessionID})
		}
	}
	if t.Responsible != nil && t.Responsible.Kind == db.ResponsibleSession && t.Responsible.SessionID != "" {
		out = append(out, [2]string{t.Responsible.MachineID, t.Responsible.SessionID})
	}
	if nextResp != nil && nextResp.Kind == db.ResponsibleSession && nextResp.SessionID != "" {
		out = append(out, [2]string{nextResp.MachineID, nextResp.SessionID})
	}
	return out
}

type agentUnlinkStore interface {
	UnlinkTodoAgent(context.Context, string, string, string) error
}

// detachedAgent is the memory facts needed after an agent unlink write boundary.
type detachedAgent struct {
	SessionCwd string
	At         time.Time
}

// UnlinkAgent soft-unlinks an agent and removes the active-session index entry.
func (b *Book) UnlinkAgent(ctx context.Context, todoID, machineID, sessionID string, retire ...func(at time.Time)) (detachedAgent, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	if st, ok := b.storeAny().(agentUnlinkStore); ok {
		if err := st.UnlinkTodoAgent(ctx, todoID, machineID, sessionID); err != nil {
			return detachedAgent{}, err
		}
	}
	now := time.Now().UTC()
	key := [2]string{machineID, sessionID}
	detached := false
	cwd := ""
	b.mu.Lock()
	if target, ok := b.rows[todoID]; ok {
		for i := range target.Agents {
			if target.Agents[i].MachineID == machineID && target.Agents[i].SessionID == sessionID {
				detached = target.Agents[i].DismissedAt == nil
				cwd = target.Agents[i].Cwd
				target.Agents[i].ReleasedAt = &now
				target.Agents[i].DismissedAt = &now
				break
			}
		}
		target.UpdatedAt = now
	}
	if b.activeBySession[key] == todoID {
		delete(b.activeBySession, key)
	}
	_, stillAttached := b.activeBySession[key]
	b.unlockMutated(todoID)
	if detached && !stillAttached {
		for _, f := range retire {
			f(now) // still the writer: no new link of this session can come before its old work is retired
		}
	}
	return detachedAgent{SessionCwd: cwd, At: now}, nil
}

// EditRequest carries the root-owned permission, close and storage steps for one edit. The book owns the write/review
// locks, graph publication, failure rollback of the in-memory row and invalidation.
type EditRequest struct {
	id         string
	edit       db.TodoEdit
	blockers   []string
	sessions   [][2]string
	fence      FenceReader
	memory     bool
	current    func(string) (Todo, bool)
	personal   func(Todo) (db.PersonalTodoStore, error)
	closeCheck func(context.Context, Todo) error
	recheck    func(context.Context, string, db.TodoEdit) (db.TodoEdit, error)
	// prepareStore settles the edit that is written: a forced close adds its reason and the guard the store runs.
	prepareStore func(context.Context, db.TodoEdit) (context.Context, db.TodoEdit, error)
	memoryGuard  func(Todo) error
	editStore    func(context.Context, db.PersonalTodoStore, string, db.TodoEdit, []string, time.Time) (*db.TodoRow, error)
	editMemory   func(context.Context, string, db.TodoEdit, []string, time.Time) (*db.TodoRow, error)
	undo         func()
}

// editResult is the applied row and its invalidation keys.
type editResult struct {
	Effects RowEffects
	Row     db.TodoRow
	At      time.Time
	Applied bool
}

// Edit runs the complete locked edit sequence.
func (b *Book) Edit(ctx context.Context, req EditRequest) (editResult, error) {
	reopening := req.edit.Done != nil && !*req.edit.Done
	if err := b.lockWriting(ctx, req.sessions, req.fence); err != nil {
		return editResult{}, err
	}
	defer b.writing.Unlock()
	if reopening {
		b.reviewWriting.Lock()
		defer b.reviewWriting.Unlock()
	}

	var personal db.PersonalTodoStore
	if req.personal != nil {
		current, ok := req.current(req.id)
		if !ok {
			return editResult{}, db.ErrTodoNotFound
		}
		var err error
		personal, err = req.personal(current)
		if err != nil {
			return editResult{}, err
		}
	}
	if req.edit.Done != nil && *req.edit.Done {
		if current, ok := req.current(req.id); ok && !current.ClosedForGood() && req.closeCheck != nil {
			if err := req.closeCheck(ctx, current); err != nil {
				return editResult{}, err
			}
		}
	}
	if req.edit.PartOf != nil || req.edit.After != nil || req.edit.RequireAcceptedAfter != nil {
		if req.recheck != nil {
			checked, err := req.recheck(ctx, req.id, req.edit)
			if err != nil {
				return editResult{}, err
			}
			req.edit.PartOf, req.edit.After = checked.PartOf, checked.After
		}
	}
	if req.prepareStore != nil {
		var err error
		if ctx, req.edit, err = req.prepareStore(ctx, req.edit); err != nil {
			return editResult{}, err
		}
	}

	now := time.Now().UTC()
	resultAt := now
	var row *db.TodoRow
	var err error
	if req.editStore != nil && !req.memory {
		row, err = req.editStore(ctx, personal, req.id, req.edit, req.blockers, now)
	} else if req.editMemory != nil {
		row, err = req.editMemory(ctx, req.id, req.edit, req.blockers, now)
	}
	if err != nil {
		if req.undo != nil {
			req.undo()
		}
		return editResult{}, err
	}

	var hold error
	b.mu.Lock()
	effects, applied := b.applyRowLocked(RowUpdateRequest{
		id: req.id, row: *row, setOrigin: req.edit.Origin != nil,
		guard: func(t Todo) bool {
			if req.memory && req.memoryGuard != nil {
				if err := req.memoryGuard(t); err != nil {
					if errors.Is(err, ErrGuardRefused) {
						return false
					}
					hold = err
					return false
				}
			}
			return true
		},
	})
	b.mu.Unlock()
	if hold != nil {
		if req.undo != nil {
			req.undo()
		}
		return editResult{}, hold
	}
	if !applied {
		return editResult{Row: *row}, nil
	}
	return editResult{Effects: effects, Row: *row, At: resultAt, Applied: true}, nil
}

// TopologyEditedRow is an edited graph row and its replacement supervision ledger.
type TopologyEditedRow struct {
	row    db.TodoRow
	ledger *Supervision
}

// TopologyBatch is the root-owned graph command accumulated inside one transaction.
type TopologyBatch interface {
	ApplyTopology(ctx context.Context, at time.Time, tx *topology.Write) error
	CreatedRows() []db.TodoRow
	EditedRows() []TopologyEditedRow
}

// topologyResult contains rows and effects for publication after all write locks are released.
type topologyResult struct {
	Updated     []Todo
	CategoryIDs []string
	RetiredKeys [][2]string
	Effects     []RowEffects
}

// Reorganize keeps graph validation, transaction and multi-row publication in one W/review/M sequence.
func (b *Book) Reorganize(ctx context.Context, ids []string, prepare func() error, batch TopologyBatch, persisted bool) (topologyResult, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.reviewWriting.Lock()
	defer b.reviewWriting.Unlock()
	if !b.Loaded() {
		return topologyResult{}, errInventoryUnavailable
	}
	if err := b.window.EnsureLinks(ctx, "", nil, &ids); err != nil {
		return topologyResult{}, err
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return topologyResult{}, err
		}
	}
	at := time.Now().UTC()
	st := b.storeAny()
	if persisted {
		store, ok := st.(topology.Store)
		if !ok {
			return topologyResult{}, errors.New("to-do store does not support topology transactions")
		}
		err := topology.TransactGraph(ctx, store, at, func(tx topology.Write) error {
			return batch.ApplyTopology(ctx, at, &tx)
		})
		if err != nil {
			return topologyResult{}, err
		}
	} else if err := batch.ApplyTopology(ctx, at, nil); err != nil {
		return topologyResult{}, err
	}

	result := topologyResult{}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, row := range batch.CreatedRows() {
		result.Updated = append(result.Updated, b.addRowLocked(ctx, row))
		result.CategoryIDs = append(result.CategoryIDs, row.ID)
	}
	for _, edited := range batch.EditedRows() {
		row := edited.row
		current := b.rows[row.ID]
		categoryChanged := current != nil && (current.Title != row.Title || current.Project != row.Project)
		if ledger := edited.ledger; ledger != nil && current != nil && current.Supervision != nil {
			ledger.Progress = current.Supervision.Progress
			current.Supervision = ledger
		}
		effects, ok := b.applyRowLocked(RowUpdateRequest{id: row.ID, row: row})
		if ok {
			result.Updated = append(result.Updated, effects.out)
			result.RetiredKeys = append(result.RetiredKeys, effects.doneKeys...)
			if categoryChanged {
				result.CategoryIDs = append(result.CategoryIDs, row.ID)
			}
			if effects.reopened || effects.cancelled || effects.becameTerminal {
				result.Effects = append(result.Effects, effects)
			}
		}
	}
	return result, nil
}

// LockTopologyTodos reads expected rows through the transaction reader before advisory row locks.
func (b *Book) LockTopologyTodos(ctx context.Context, ids []string, tx records.TodoReader) ([]Todo, error) {
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	return b.read(ctx, selected, nil, tx)
}

// CloseRelationSource records a merged-source closure in the transaction or memory-only graph.
func (b *Book) CloseRelationSource(ctx context.Context, source, target string, tx *topology.Write) (db.TodoRow, error) {
	if tx != nil {
		closed, err := tx.CloseMerged(ctx, source, target)
		if err != nil {
			return db.TodoRow{}, err
		}
		return *closed, nil
	}
	current, _ := b.Resident(source)
	row := RowFromTodo(current)
	row.ProjectMerged(target, time.Now().UTC())
	return row, nil
}

// ProjectRelationAfter rebuilds the after-edge row from the transaction or memory graph.
func (b *Book) ProjectRelationAfter(ctx context.Context, id string, tx *topology.Write, created []db.TodoRow) (db.TodoRow, error) {
	var row db.TodoRow
	if tx != nil {
		saved, err := tx.ProjectAfter(ctx, id)
		if err != nil {
			return db.TodoRow{}, err
		}
		row = *saved
	} else {
		current, _ := b.Resident(id)
		row = RowFromTodo(current)
		for _, pending := range created {
			if pending.ID == id {
				row = pending
				break
			}
		}
		edges, _ := b.storeParts().(topology.Edges)
		blockers, err := edges.Blockers(ctx, id)
		if err != nil {
			return db.TodoRow{}, err
		}
		var after []string
		for _, edge := range blockers {
			if edge.LegacyAfter && edge.State != db.TodoBlockerStateCancelled {
				after = append(after, edge.TargetRef)
			}
		}
		row.After = after
	}
	return row, nil
}

// RecordSourceCheck holds the write boundary while the ask source-check record is persisted. The recorder receives the
// detached row state observed under the same boundary.
func (b *Book) RecordSourceCheck(ctx context.Context, id string, record func(Todo, bool) (string, error)) (string, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	current, ok := b.Now(id)
	return record(current, ok)
}

// CancelDeps supplies the direct-cancel preparation, CAS and decision guards owned by the root workflow.
type CancelDeps struct {
	prepare       func() (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error)
	readBase      func() (Todo, int64, bool, bool, bool, bool)
	checkReceived func(Todo) error
	readRow       func(Todo) (db.TodoRow, bool, bool)
	guard         func(Todo) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error
	finish        func(Todo, db.TodoRow, time.Time, RowEffects, bool, bool) Todo
}

// Cancel runs the direct-cancel store transaction while the book owns W and publishes the row.
func (b *Book) Cancel(ctx context.Context, id, reason string, expectedVersion *int64, deps CancelDeps) (Todo, error) {
	return lifecycleapi.RunDirectCancel(ctx, b.storeParts(), id, reason, expectedVersion,
		deps.prepare,
		func() func() {
			b.writing.Lock()
			return b.writing.Unlock
		},
		deps.readBase, deps.checkReceived, deps.readRow, deps.guard,
		func(cur Todo, row *db.TodoRow, now time.Time, release func()) Todo {
			effects, applied := b.PublishRow(RowUpdateRequest{id: id, row: *row})
			wasOpen := applied && effects.before.DoneAt == nil
			release()
			if deps.finish != nil {
				return deps.finish(cur, *row, now, effects, applied, wasOpen)
			}
			return effects.out
		},
	)
}

// BecameDone returns BecameDone without exposing request storage.
func (v RowEffects) BecameDone() bool { return v.becameDone }

// BecameTerminal returns BecameTerminal without exposing request storage.
func (v RowEffects) BecameTerminal() bool { return v.becameTerminal }

// Before returns Before without exposing request storage.
func (v RowEffects) Before() Todo { return v.before }

// Cancelled returns Cancelled without exposing request storage.
func (v RowEffects) Cancelled() bool { return v.cancelled }

// Changed returns Changed without exposing request storage.
func (v RowEffects) Changed() bool { return v.changed }

// DoneKeys returns DoneKeys without exposing request storage.
func (v RowEffects) DoneKeys() [][2]string { return v.doneKeys }

// Out returns Out without exposing request storage.
func (v RowEffects) Out() Todo { return v.out }

// Reopened returns Reopened without exposing request storage.
func (v RowEffects) Reopened() bool { return v.reopened }

// ReopenedEvent returns ReopenedEvent without exposing request storage.
func (v RowEffects) ReopenedEvent() map[string]any { return v.reopenedEvent }

// WasFailed returns WasFailed without exposing request storage.
func (v RowEffects) WasFailed() bool { return v.wasFailed }

// SetOut updates Out on this request.
func (v *RowEffects) SetOut(x Todo) { v.out = x }

// WithLedger sets Ledger on a new TopologyEditedRow.
func WithTopologyEditedRowLedger(v *Supervision) func(*TopologyEditedRow) {
	return func(o *TopologyEditedRow) { o.ledger = v }
}

// WithRow sets Row on a new TopologyEditedRow.
func WithTopologyEditedRowRow(v db.TodoRow) func(*TopologyEditedRow) {
	return func(o *TopologyEditedRow) { o.row = v }
}

// NewTopologyEditedRow builds a TopologyEditedRow request with explicit options.
func NewTopologyEditedRow(opts ...func(*TopologyEditedRow)) TopologyEditedRow {
	var v TopologyEditedRow
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithAgent sets Agent on a new AgentLinkRequest.
func WithAgentLinkRequestAgent(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.agent = v }
}

// WithAllowDone sets AllowDone on a new AgentLinkRequest.
func WithAgentLinkRequestAllowDone(v bool) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.allowDone = v }
}

// WithBeforeWrite sets BeforeWrite on a new AgentLinkRequest.
func WithAgentLinkRequestBeforeWrite(v func() error) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.beforeWrite = v }
}

// WithConversation sets Conversation on a new AgentLinkRequest.
func WithAgentLinkRequestConversation(v func(context.Context, string, string) (Todo, bool, error)) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.conversation = v }
}

// WithCwd sets Cwd on a new AgentLinkRequest.
func WithAgentLinkRequestCwd(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.cwd = v }
}

// WithFence sets Fence on a new AgentLinkRequest.
func WithAgentLinkRequestFence(v FenceReader) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.fence = v }
}

// WithFixedLinkedAt sets FixedLinkedAt on a new AgentLinkRequest.
func WithAgentLinkRequestFixedLinkedAt(v time.Time) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.fixedLinkedAt = v }
}

// WithHandedOver sets HandedOver on a new AgentLinkRequest.
func WithAgentLinkRequestHandedOver(v func(Todo) bool) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.handedOver = v }
}

// WithIntroduced sets Introduced on a new AgentLinkRequest.
func WithAgentLinkRequestIntroduced(v func(string, string)) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.introduced = v }
}

// WithKnownSessions sets KnownSessions on a new AgentLinkRequest.
func WithAgentLinkRequestKnownSessions(v func(context.Context, string) (map[string]bool, bool)) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.knownSessions = v }
}

// WithLinkRevisions sets LinkRevisions on a new AgentLinkRequest.
func WithAgentLinkRequestLinkRevisions(v func(context.Context, []string) map[string]int64) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.linkRevisions = v }
}

// WithLinkedAt sets LinkedAt on a new AgentLinkRequest.
func WithAgentLinkRequestLinkedAt(v *time.Time) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.linkedAt = v }
}

// WithMachineID sets MachineID on a new AgentLinkRequest.
func WithAgentLinkRequestMachineID(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.machineID = v }
}

// WithPlanID sets PlanID on a new AgentLinkRequest.
func WithAgentLinkRequestPlanID(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.planID = v }
}

// WithPlanSettle sets PlanSettle on a new AgentLinkRequest.
func WithAgentLinkRequestPlanSettle(v func(string, func() error) error) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.planSettle = v }
}

// WithRecoverStartFailed sets RecoverStartFailed on a new AgentLinkRequest.
func WithAgentLinkRequestRecoverStartFailed(v bool) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.recoverStartFailed = v }
}

// WithRecovered sets Recovered on a new AgentLinkRequest.
func WithAgentLinkRequestRecovered(v *proto.Session) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.recovered = v }
}

// WithReplacement sets Replacement on a new AgentLinkRequest.
func WithAgentLinkRequestReplacement(v *taskapp.Replacement) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.replacement = v }
}

// WithRounds sets Rounds on a new AgentLinkRequest.
func WithAgentLinkRequestRounds(v RoundRecorder) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.rounds = v }
}

// WithSessionID sets SessionID on a new AgentLinkRequest.
func WithAgentLinkRequestSessionID(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.sessionID = v }
}

// WithSource sets Source on a new AgentLinkRequest.
func WithAgentLinkRequestSource(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.source = v }
}

// WithStartError sets StartError on a new AgentLinkRequest.
func WithAgentLinkRequestStartError(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.startError = v }
}

// WithStarted sets Started on a new AgentLinkRequest.
func WithAgentLinkRequestStarted(v bool) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.started = v }
}

// WithStill sets Still on a new AgentLinkRequest.
func WithAgentLinkRequestStill(v func() bool) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.still = v }
}

// WithStoreLink sets StoreLink on a new AgentLinkRequest.
func WithAgentLinkRequestStoreLink(v func(time.Time) ([]string, error)) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.storeLink = v }
}

// WithTitle sets Title on a new AgentLinkRequest.
func WithAgentLinkRequestTitle(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.title = v }
}

// WithTodoID sets TodoID on a new AgentLinkRequest.
func WithAgentLinkRequestTodoID(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.todoID = v }
}

// WithVia sets Via on a new AgentLinkRequest.
func WithAgentLinkRequestVia(v string) func(*AgentLinkRequest) {
	return func(o *AgentLinkRequest) { o.via = v }
}

// NewAgentLinkRequest builds a AgentLinkRequest request with explicit options.
func NewAgentLinkRequest(opts ...func(*AgentLinkRequest)) AgentLinkRequest {
	var v AgentLinkRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithCloseCheck sets CloseCheck on a new AutoDoneRequest.
func WithAutoDoneRequestCloseCheck(v func(context.Context, Todo) error) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.closeCheck = v }
}

// WithCloseGuard sets CloseGuard on a new AutoDoneRequest.
func WithAutoDoneRequestCloseGuard(v func() error) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.closeGuard = v }
}

// WithCurrent sets Current on a new AutoDoneRequest.
func WithAutoDoneRequestCurrent(v func(string) (Todo, bool)) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.current = v }
}

// WithID sets ID on a new AutoDoneRequest.
func WithAutoDoneRequestID(v string) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.id = v }
}

// WithMemoryGuard sets MemoryGuard on a new AutoDoneRequest.
func WithAutoDoneRequestMemoryGuard(v func(Todo, db.TodoRow) error) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.memoryGuard = v }
}

// WithProtectionGuard sets ProtectionGuard on a new AutoDoneRequest.
func WithAutoDoneRequestProtectionGuard(v db.TodoProtectionGuard) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.protectionGuard = v }
}

// WithReason sets Reason on a new AutoDoneRequest.
func WithAutoDoneRequestReason(v string) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.reason = v }
}

// WithRefreshLogical sets RefreshLogical on a new AutoDoneRequest.
func WithAutoDoneRequestRefreshLogical(v func()) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.refreshLogical = v }
}

// WithRuns sets Runs on a new AutoDoneRequest.
func WithAutoDoneRequestRuns(v []*db.TodoRun) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.runs = v }
}

// WithWork sets Work on a new AutoDoneRequest.
func WithAutoDoneRequestWork(v time.Time) func(*AutoDoneRequest) {
	return func(o *AutoDoneRequest) { o.work = v }
}

// NewAutoDoneRequest builds a AutoDoneRequest request with explicit options.
func NewAutoDoneRequest(opts ...func(*AutoDoneRequest)) AutoDoneRequest {
	var v AutoDoneRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithBlockers sets Blockers on a new EditRequest.
func WithEditRequestBlockers(v []string) func(*EditRequest) {
	return func(o *EditRequest) { o.blockers = v }
}

// WithCloseCheck sets CloseCheck on a new EditRequest.
func WithEditRequestCloseCheck(v func(context.Context, Todo) error) func(*EditRequest) {
	return func(o *EditRequest) { o.closeCheck = v }
}

// WithCurrent sets Current on a new EditRequest.
func WithEditRequestCurrent(v func(string) (Todo, bool)) func(*EditRequest) {
	return func(o *EditRequest) { o.current = v }
}

// WithEdit sets Edit on a new EditRequest.
func WithEditRequestEdit(v db.TodoEdit) func(*EditRequest) {
	return func(o *EditRequest) { o.edit = v }
}

// WithEditMemory sets EditMemory on a new EditRequest.
func WithEditRequestEditMemory(v func(context.Context, string, db.TodoEdit, []string, time.Time) (*db.TodoRow, error)) func(*EditRequest) {
	return func(o *EditRequest) { o.editMemory = v }
}

// WithEditStore sets EditStore on a new EditRequest.
func WithEditRequestEditStore(v func(context.Context, db.PersonalTodoStore, string, db.TodoEdit, []string, time.Time) (*db.TodoRow, error)) func(*EditRequest) {
	return func(o *EditRequest) { o.editStore = v }
}

// WithFence sets Fence on a new EditRequest.
func WithEditRequestFence(v FenceReader) func(*EditRequest) {
	return func(o *EditRequest) { o.fence = v }
}

// WithID sets ID on a new EditRequest.
func WithEditRequestID(v string) func(*EditRequest) {
	return func(o *EditRequest) { o.id = v }
}

// WithMemory sets Memory on a new EditRequest.
func WithEditRequestMemory(v bool) func(*EditRequest) {
	return func(o *EditRequest) { o.memory = v }
}

// WithMemoryGuard sets MemoryGuard on a new EditRequest.
func WithEditRequestMemoryGuard(v func(Todo) error) func(*EditRequest) {
	return func(o *EditRequest) { o.memoryGuard = v }
}

// WithPersonal sets Personal on a new EditRequest.
func WithEditRequestPersonal(v func(Todo) (db.PersonalTodoStore, error)) func(*EditRequest) {
	return func(o *EditRequest) { o.personal = v }
}

// WithPrepareStore sets PrepareStore on a new EditRequest.
func WithEditRequestPrepareStore(v func(context.Context, db.TodoEdit) (context.Context, db.TodoEdit, error)) func(*EditRequest) {
	return func(o *EditRequest) { o.prepareStore = v }
}

// WithRecheck sets Recheck on a new EditRequest.
func WithEditRequestRecheck(v func(context.Context, string, db.TodoEdit) (db.TodoEdit, error)) func(*EditRequest) {
	return func(o *EditRequest) { o.recheck = v }
}

// WithSessions sets Sessions on a new EditRequest.
func WithEditRequestSessions(v [][2]string) func(*EditRequest) {
	return func(o *EditRequest) { o.sessions = v }
}

// WithUndo sets Undo on a new EditRequest.
func WithEditRequestUndo(v func()) func(*EditRequest) {
	return func(o *EditRequest) { o.undo = v }
}

// NewEditRequest builds a EditRequest request with explicit options.
func NewEditRequest(opts ...func(*EditRequest)) EditRequest {
	var v EditRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithCurrent sets Current on a new FailAttemptRequest.
func WithFailAttemptRequestCurrent(v func(string) (Todo, bool)) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.current = v }
}

// WithID sets ID on a new FailAttemptRequest.
func WithFailAttemptRequestID(v string) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.id = v }
}

// WithKeep sets Keep on a new FailAttemptRequest.
func WithFailAttemptRequestKeep(v func(Todo) bool) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.keep = v }
}

// WithNoRound sets NoRound on a new FailAttemptRequest.
func WithFailAttemptRequestNoRound(v bool) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.noRound = v }
}

// WithPlanID sets PlanID on a new FailAttemptRequest.
func WithFailAttemptRequestPlanID(v string) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.planID = v }
}

// WithPlanSettle sets PlanSettle on a new FailAttemptRequest.
func WithFailAttemptRequestPlanSettle(v func(string, func() error) error) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.planSettle = v }
}

// WithReason sets Reason on a new FailAttemptRequest.
func WithFailAttemptRequestReason(v string) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.reason = v }
}

// WithStoreFail sets StoreFail on a new FailAttemptRequest.
func WithFailAttemptRequestStoreFail(v func(time.Time) (*db.TodoRow, error)) func(*FailAttemptRequest) {
	return func(o *FailAttemptRequest) { o.storeFail = v }
}

// NewFailAttemptRequest builds a FailAttemptRequest request with explicit options.
func NewFailAttemptRequest(opts ...func(*FailAttemptRequest)) FailAttemptRequest {
	var v FailAttemptRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// SetUnlinkAgent updates UnlinkAgent on this request.
func (v *FailAttemptRequest) SetUnlinkAgent(x func(context.Context, string, string, string) error) {
	v.unlinkAgent = x
}

// WithCurrent sets Current on a new RetryFailureRequest.
func WithRetryFailureRequestCurrent(v func(string) (Todo, bool)) func(*RetryFailureRequest) {
	return func(o *RetryFailureRequest) { o.current = v }
}

// WithFailureAt sets FailureAt on a new RetryFailureRequest.
func WithRetryFailureRequestFailureAt(v []time.Time) func(*RetryFailureRequest) {
	return func(o *RetryFailureRequest) { o.failureAt = v }
}

// WithFence sets Fence on a new RetryFailureRequest.
func WithRetryFailureRequestFence(v FenceReader) func(*RetryFailureRequest) {
	return func(o *RetryFailureRequest) { o.fence = v }
}

// WithID sets ID on a new RetryFailureRequest.
func WithRetryFailureRequestID(v string) func(*RetryFailureRequest) {
	return func(o *RetryFailureRequest) { o.id = v }
}

// NewRetryFailureRequest builds a RetryFailureRequest request with explicit options.
func NewRetryFailureRequest(opts ...func(*RetryFailureRequest)) RetryFailureRequest {
	var v RetryFailureRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithAttachObservations sets AttachObservations on a new InventoryDeps.
func WithInventoryDepsAttachObservations(v func(context.Context, map[string]*Todo) error) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.attachObservations = v }
}

// WithInventory sets Inventory on a new InventoryDeps.
func WithInventoryDepsInventory(v func(context.Context, any) (map[string]*Todo, map[[2]string]string, map[string]string, error)) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.inventory = v }
}

// WithLoadBriefs sets LoadBriefs on a new InventoryDeps.
func WithInventoryDepsLoadBriefs(v func(context.Context) error) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.loadBriefs = v }
}

// WithInventoryDepsBriefs sets the brief book cold rows are promoted into on a new InventoryDeps.
func WithInventoryDepsBriefs(v HistoryBriefs) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.briefs = v }
}

// WithMarksBaseline sets MarksBaseline on a new InventoryDeps.
func WithInventoryDepsMarksBaseline(v func(map[string]TodoMark)) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.marksBaseline = v }
}

// WithReturnStages sets ReturnStages on a new InventoryDeps.
func WithInventoryDepsReturnStages(v func(map[string]stages.TodoStage, func() bool) bool) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.returnStages = v }
}

// WithStages sets Stages on a new InventoryDeps.
func WithInventoryDepsStages(v func(context.Context) map[string]stages.TodoStage) func(*InventoryDeps) {
	return func(o *InventoryDeps) { o.stages = v }
}

// NewInventoryDeps builds a InventoryDeps request with explicit options.
func NewInventoryDeps(opts ...func(*InventoryDeps)) InventoryDeps {
	var v InventoryDeps
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithGuard sets Guard on a new RowUpdateRequest.
func WithRowUpdateRequestGuard(v RowCondition) func(*RowUpdateRequest) {
	return func(o *RowUpdateRequest) { o.guard = v }
}

// WithID sets ID on a new RowUpdateRequest.
func WithRowUpdateRequestID(v string) func(*RowUpdateRequest) {
	return func(o *RowUpdateRequest) { o.id = v }
}

// WithRow sets Row on a new RowUpdateRequest.
func WithRowUpdateRequestRow(v db.TodoRow) func(*RowUpdateRequest) {
	return func(o *RowUpdateRequest) { o.row = v }
}

// NewRowUpdateRequest builds a RowUpdateRequest request with explicit options.
func NewRowUpdateRequest(opts ...func(*RowUpdateRequest)) RowUpdateRequest {
	var v RowUpdateRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithCheckReceived sets CheckReceived on a new CancelDeps.
func WithCancelDepsCheckReceived(v func(Todo) error) func(*CancelDeps) {
	return func(o *CancelDeps) { o.checkReceived = v }
}

// WithFinish sets Finish on a new CancelDeps.
func WithCancelDepsFinish(v func(Todo, db.TodoRow, time.Time, RowEffects, bool, bool) Todo) func(*CancelDeps) {
	return func(o *CancelDeps) { o.finish = v }
}

// WithGuard sets Guard on a new CancelDeps.
func WithCancelDepsGuard(v func(Todo) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error) func(*CancelDeps) {
	return func(o *CancelDeps) { o.guard = v }
}

// WithPrepare sets Prepare on a new CancelDeps.
func WithCancelDepsPrepare(v func() (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error)) func(*CancelDeps) {
	return func(o *CancelDeps) { o.prepare = v }
}

// WithReadBase sets ReadBase on a new CancelDeps.
func WithCancelDepsReadBase(v func() (Todo, int64, bool, bool, bool, bool)) func(*CancelDeps) {
	return func(o *CancelDeps) { o.readBase = v }
}

// WithReadRow sets ReadRow on a new CancelDeps.
func WithCancelDepsReadRow(v func(Todo) (db.TodoRow, bool, bool)) func(*CancelDeps) {
	return func(o *CancelDeps) { o.readRow = v }
}

// NewCancelDeps builds a CancelDeps request with explicit options.
func NewCancelDeps(opts ...func(*CancelDeps)) CancelDeps {
	var v CancelDeps
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithRemoveRequestAbandonments sets what the removal of a cancelled follow-up needs to archive it in its parents' ledgers.
func WithRemoveRequestAbandonments(host DeletedAbandonmentHost, store roundbind.SupervisionStore, persisted bool) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.abandonments, o.ledgerStore, o.persisted = host, store, persisted }
}

// WithCanRemove sets CanRemove on a new RemoveRequest.
func WithRemoveRequestCanRemove(v func(context.Context, Todo) error) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.canRemove = v }
}

// WithCheck sets Check on a new RemoveRequest.
func WithRemoveRequestCheck(v func(Todo) error) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.check = v }
}

// WithCurrent sets Current on a new RemoveRequest.
func WithRemoveRequestCurrent(v func(string) (Todo, bool)) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.current = v }
}

// WithDeletePipeline sets DeletePipeline on a new RemoveRequest.
func WithRemoveRequestDeletePipeline(v func(context.Context, string) error) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.deletePipeline = v }
}

// WithHasFindings sets HasFindings on a new RemoveRequest.
func WithRemoveRequestHasFindings(v func(Todo) bool) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.hasFindings = v }
}

// WithID sets ID on a new RemoveRequest.
func WithRemoveRequestID(v string) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.id = v }
}

// WithPersonal sets Personal on a new RemoveRequest.
func WithRemoveRequestPersonal(v db.PersonalTodoStore) func(*RemoveRequest) {
	return func(o *RemoveRequest) { o.personal = v }
}

// WithRowUpdateRequestLedger publishes the review that closes the row in the same step. The live progress stays.
func WithRowUpdateRequestLedger(v *Supervision) func(*RowUpdateRequest) {
	return func(o *RowUpdateRequest) { o.ledger = v }
}

// NewRemoveRequest builds a RemoveRequest request with explicit options.
func NewRemoveRequest(opts ...func(*RemoveRequest)) RemoveRequest {
	var v RemoveRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}

// WithBindings sets Bindings on a new CreateRequest.
func WithCreateRequestBindings(v []*repository.CreateBindings) func(*CreateRequest) {
	return func(o *CreateRequest) { o.bindings = v }
}

// WithFence sets Fence on a new CreateRequest.
func WithCreateRequestFence(v FenceReader) func(*CreateRequest) {
	return func(o *CreateRequest) { o.fence = v }
}

// WithPrepareRow sets PrepareRow on a new CreateRequest.
func WithCreateRequestPrepareRow(v func(context.Context, *db.TodoRow)) func(*CreateRequest) {
	return func(o *CreateRequest) { o.prepareRow = v }
}

// WithRecheckLinks sets RecheckLinks on a new CreateRequest.
func WithCreateRequestRecheckLinks(v func(context.Context, string, db.TodoEdit) (db.TodoEdit, error)) func(*CreateRequest) {
	return func(o *CreateRequest) { o.recheckLinks = v }
}

// WithRow sets Row on a new CreateRequest.
func WithCreateRequestRow(v db.TodoRow) func(*CreateRequest) {
	return func(o *CreateRequest) { o.row = v }
}

// NewCreateRequest builds a CreateRequest request with explicit options.
func NewCreateRequest(opts ...func(*CreateRequest)) CreateRequest {
	var v CreateRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}
