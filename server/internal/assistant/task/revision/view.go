package revision

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// Settle is how long a change of the runs, or a difference a list read found, waits for the rest before the views it
// touches are worked out or the apps told: the lists of several computers, and the card that comes with a run's
// question, land within it, and one push goes out.
const Settle = time.Second

// The clock's check of the views never runs more often than WakeEvery, nor sleeps longer than WakeCap: a far
// next_change_at (a Someday a year ahead) or a computer that slept never leaves it behind.
const (
	WakeEvery = time.Minute
	WakeCap   = time.Hour
)

// Host is the narrow root-side orchestration the view book needs while its locks are not held. The assistant Service
// implements it; the package never imports the root package.
type Host interface {
	// ViewActive reports whether Run's context has not ended.
	ViewActive() bool
	// ViewRunning reports whether Run has stored its context.
	ViewRunning() bool
	// ViewLoaded reports whether the to-do book has finished its first load.
	ViewLoaded() bool
	// ViewSettle is the timer callback after Settle: push a read-found difference and recheck the changed machines.
	ViewSettle()
	// ViewWake is the clock's check for one waiting sequence.
	ViewWake(seq uint64)
	// ViewRecheckBatch works the views out for the to-dos on the changed machines and tells the apps of a change.
	ViewRecheckBatch(machines map[string]bool, gen, writes uint64)
}

// ListedClass is the stable class a list read worked out for one to-do and the Core-list fingerprint it carries.
type ListedClass struct {
	view             projection.Class
	task             [32]byte // zero when the row has no Core list fingerprint
	taskNextChangeAt time.Time
}

// NewListedClass builds the value the classifier returns for one row.
func NewListedClass(view projection.Class, task [32]byte, nextChangeAt time.Time) ListedClass {
	return ListedClass{view: view, task: task, taskNextChangeAt: nextChangeAt}
}

// View is what the apps were told of the views and when the views are looked at next. Its zero value is ready.
type View struct {
	mu     sync.Mutex
	gen    uint64                      // the {"type":"todos"} gone out so far
	told   map[string]projection.Class // by to-do id, since the last of them
	listed map[string]ListedClass      // the latest stable views, kept across pushes for revision reads
	next   map[string]time.Time        // each to-do's next_change_at, as last worked out
	// listedMoves records the moves count observed before the latest whole-list commit so a fresh full-list
	// read during Settle can serve early 304s until another run change advances moves.
	// listedWrites records book.writes at the latest whole-list commit so a partial commit after a DB write
	// knows v.listed predates writes (allowing newly created / reopened active rows into v.told and v.next
	// while keeping v.listed intact for stale detection until the next whole-list read).
	listedMoves    uint64
	listedHasMoves bool
	listedWrites   uint64
	// seeded tracks IDs whose v.told entry came from resident-only SeedStartupViews so that a subsequent
	// whole-list read (which includes cold-evicted children in Class.Steps) promotes the entry without
	// triggering a spurious Differ push.
	seeded                   map[string]bool
	sortedTaskFPs            [][32]byte // pre-sorted immutable task fingerprints from listed
	earliestTaskNextChangeAt time.Time  // earliest non-zero taskNextChangeAt across listed Core rows

	machines   map[string]bool // the computers whose runs changed, waiting for Settle
	differs    bool            // a list read found a row that reads differently, waiting for Settle
	armed      bool            // settleLocked waits for either
	settle     *time.Timer     // its real-clock timer
	rechecking bool            // a recheck runs: one at a time
	again      bool            // Settle passed while it ran: it checks the machines once more
	moves      atomic.Uint64   // the changes of the runs so far: a task list built since the last one shows them all

	wakeAt  time.Time   // when the clock's check is due; zero: none waits
	wakeSeq uint64      // the waiting check's: one replaced does nothing
	wake    *time.Timer // its real-clock timer
	woke    time.Time   // when the clock's check last worked the views out

	runs  sync.WaitGroup                  // real-clock callbacks scheduled or running: fixtures wait before closing
	now   func() time.Time                // tests: a fake clock
	after func(d time.Duration, f func()) // tests: a fake clock's timers
}

// Now is the views' time: list reads and the checks below work them out at it.
func (v *View) Now() time.Time { return v.clock() }

// Gen is the number of {"type":"todos"} gone out so far: taken before the to-dos are read, it says whether views
// worked out from them are still held against what the apps were told.
func (v *View) Gen() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.gen
}

// Moves is the number of run changes so far.
func (v *View) Moves() uint64 { return v.moves.Load() }

// Views returns the stable classes kept across pushes and whether a full list has been seen (a non-nil map).
func (v *View) Views() (projection.RevisionViews, bool) {
	return v.ViewsCtx(context.Background())
}

// ViewsCtx is Views with lock-wait tracing on ctx.
func (v *View) ViewsCtx(ctx context.Context) (projection.RevisionViews, bool) {
	endLock := telemetry.ListLock(ctx, "", "view_book")
	v.mu.Lock()
	endLock()
	defer v.mu.Unlock()
	views := make(projection.RevisionViews, 0, len(v.listed))
	for id, class := range v.listed {
		views.Add(id, class.view)
	}
	return views, v.listed != nil
}

// TaskFingerprints is the Core task-list fingerprints cached for the listed rows, plus whether the cache is stale for
// a list built after moves (a run change is waiting or a cached deadline has passed). It reads the write number under
// the same view lock, as the revision hash did.
func (v *View) TaskFingerprints(book *Book, moves uint64) (fingerprints [][32]byte, writes uint64, stale bool) {
	return v.TaskFingerprintsCtx(context.Background(), book, moves)
}

// TaskFingerprintsCtx is TaskFingerprints with lock-wait tracing on ctx.
func (v *View) TaskFingerprintsCtx(ctx context.Context, book *Book, moves uint64) (fingerprints [][32]byte, writes uint64, stale bool) {
	endLock := telemetry.ListLock(ctx, "", "view_book")
	v.mu.Lock()
	endLock()
	defer v.mu.Unlock()
	return v.taskFingerprintsLocked(book, moves)
}

// BoardRevisionViews snapshots both the stable views and Core task-list fingerprints under a single
// view-book lock acquisition with lock-wait tracing on ctx.
func (v *View) BoardRevisionViews(ctx context.Context, book *Book) (views projection.RevisionViews, known bool, fingerprints [][32]byte, stale bool) {
	endLock := telemetry.ListLock(ctx, telemetry.ListBoard, "view_book")
	v.mu.Lock()
	endLock()
	defer v.mu.Unlock()
	views = make(projection.RevisionViews, 0, len(v.listed))
	for id, class := range v.listed {
		views.Add(id, class.view)
	}
	fingerprints, _, stale = v.taskFingerprintsLocked(book, 0)
	return views, v.listed != nil, fingerprints, stale
}

func (v *View) taskFingerprintsLocked(book *Book, moves uint64) (fingerprints [][32]byte, writes uint64, stale bool) {
	writes = book.writes.Load()
	currentMoves := v.moves.Load()
	freshForMoves := v.listedHasMoves && v.listedMoves == currentMoves
	stale = v.listed == nil || v.listedWrites != writes || (len(v.machines) != 0 || v.rechecking) && moves != currentMoves && !freshForMoves
	if !stale && !v.earliestTaskNextChangeAt.IsZero() && !v.clock().Before(v.earliestTaskNextChangeAt) {
		stale = true
	}
	return v.sortedTaskFPs, writes, stale
}

func (v *View) rebuildTaskFingerprintCacheLocked() {
	if len(v.listed) == 0 {
		v.sortedTaskFPs = nil
		v.earliestTaskNextChangeAt = time.Time{}
		return
	}
	fps := make([][32]byte, 0, len(v.listed))
	var earliest time.Time
	for _, row := range v.listed {
		if row.task == ([32]byte{}) {
			continue
		}
		fps = append(fps, row.task)
		if !row.taskNextChangeAt.IsZero() && (earliest.IsZero() || row.taskNextChangeAt.Before(earliest)) {
			earliest = row.taskNextChangeAt
		}
	}
	slices.SortFunc(fps, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	v.sortedTaskFPs = fps
	v.earliestTaskNextChangeAt = earliest
}

// Stop drops the view timers once Run's context ended (and in the tests' drain); a callback already running finishes,
// and one that fires later finds the context ended.
func (v *View) Stop() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.stopLocked()
}

// Pushed records that a {"type":"todos"} went out: every app reads the list again, and what each row is filed under is
// told again by the first views worked out from here. A difference a list read found is told by this push.
func (v *View) Pushed(h Host) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.gen++
	v.told, v.seeded, v.differs = nil, nil, false
	v.armWakeLocked(h)
}

// CommitSeen holds the views worked out from to-dos read while gen pushes had gone out against what the apps were
// told, and says whether one reads differently: the caller tells them again. listed and next are the classifier's
// fresh maps; ids are the to-dos the projection was worked out for (nil means every to-do and replaces them all).
// windowEnabled is the to-do window's cold-list gate, and failed/taskFailed mark a projection error that must refuse
// the commit. The view lock is taken first and then the write publication lock, the fixed order.
func (v *View) CommitSeen(h Host, book *Book, gen, writes uint64, listed map[string]ListedClass, next map[string]time.Time,
	ids map[string]bool, failed, taskFailed, windowEnabled bool) bool {
	return v.commitSeen(h, book, gen, writes, 0, false, listed, next, ids, nil, failed, taskFailed, windowEnabled)
}

// CommitPartial is CommitSeen for a partial subset check (ids != nil) that also names any IDs
// skipped by the classifier as immutable historical rows so an active-to-cold eviction between
// whole-list reads never deletes the row from v.listed while still clearing any stale clock in v.next.
func (v *View) CommitPartial(h Host, book *Book, gen, writes uint64, listed map[string]ListedClass, next map[string]time.Time,
	ids, skippedHistorical map[string]bool, failed, taskFailed, windowEnabled bool) bool {
	return v.commitSeen(h, book, gen, writes, 0, false, listed, next, ids, skippedHistorical, failed, taskFailed, windowEnabled)
}

// CommitSeenAt is CommitSeen for a whole-list read that captured moves before reading live runs,
// letting subsequent validator checks recognize that v.listed already reflects run changes up to moves.
func (v *View) CommitSeenAt(h Host, book *Book, gen, writes, moves uint64, listed map[string]ListedClass, next map[string]time.Time,
	ids map[string]bool, failed, taskFailed, windowEnabled bool) bool {
	return v.commitSeen(h, book, gen, writes, moves, ids == nil, listed, next, ids, nil, failed, taskFailed, windowEnabled)
}

// SeedStartupViews records v.next wake deadlines from a background lightweight count when no whole-list
// snapshot exists for writes yet (cold restart or after a write with zero connected clients), fenced on
// (gen, writes) under v.mu + book.publish. After a push it also records v.told classes; before the first
// read at gen 0 it leaves them unset so the first full read still gives the startup notification. It never
// populates v.listed (leaving TaskFingerprints stale until a whole-list read runs) and never triggers Differ.
// Once a whole-list snapshot exists at the current writes, SeedStartupViews is a zero-allocation no-op.
//
// Because countTodosLight only reads resident rows (missing cold-evicted historical children whose
// Step counts are included by whole-list reads), entries seeded here are tracked in v.seeded so
// the next whole-list commit promotes them cleanly without triggering a spurious Differ push.
func (v *View) SeedStartupViews(h Host, book *Book, gen, writes uint64, n int, at func(i int) (id string, summary assistantwire.TodoSummary, dlUntil time.Time, taskSummary *assistantwire.TaskSummary, includeTask bool, taskNext time.Time)) {
	if n == 0 || at == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	book.publish.Lock()
	defer book.publish.Unlock()
	if gen != v.gen || writes != book.writes.Load() {
		return
	}
	if v.listed != nil && v.listedWrites == writes {
		return
	}
	for i := range n {
		id, viewSum, dlUntil, taskSum, includeTask, tAt := at(i)
		if id == "" {
			continue
		}
		if gen != 0 || v.told != nil {
			if v.told == nil {
				v.told = make(map[string]projection.Class, n)
			}
			if _, exists := v.told[id]; !exists {
				v.told[id] = projection.ClassOf(viewSum).ForPush(dlUntil, taskSum)
				if v.seeded == nil {
					v.seeded = make(map[string]bool, n)
				}
				v.seeded[id] = true
			}
		}
		delete(v.next, id)
		earliest := viewSum.NextChangeAt
		if includeTask && !tAt.IsZero() && (earliest.IsZero() || tAt.Before(earliest)) {
			earliest = tAt
		}
		if !earliest.IsZero() {
			if v.next == nil {
				v.next = make(map[string]time.Time)
			}
			v.next[id] = earliest
		}
	}
	v.armWakeLocked(h)
}

func (v *View) commitSeen(h Host, book *Book, gen, writes, moves uint64, hasMoves bool, listed map[string]ListedClass, next map[string]time.Time,
	ids, skippedHistorical map[string]bool, failed, taskFailed, windowEnabled bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	defer v.armWakeLocked(h)
	book.publish.Lock()
	defer book.publish.Unlock()
	if gen != v.gen || writes != book.writes.Load() || failed || taskFailed {
		return false
	}
	// Never let a slower full-list build from an older moves snapshot overwrite a newer full-list commit
	// at the same write generation.
	if ids == nil && hasMoves && v.listed != nil && v.listedWrites == writes && v.listedHasMoves && moves < v.listedMoves {
		return false
	}

	// Only treat v.listed as the current whole-list snapshot if it was built at the current writes.
	// If a DB write occurred since the last whole-list read (v.listedWrites != writes), newly created
	// or reopened active rows are absent from v.listed — partial commits must still record their
	// v.told and v.next clocks (just like v.listed == nil) without mutating stale v.listed.
	wholeCurrent := v.listed != nil && v.listedWrites == writes
	// When the current whole-list snapshot has a folded cold history digest (listed[""]),
	// partial commits (ids != nil) must ignore any ID absent from v.listed—because no DB write
	// occurred since the whole-list read, such an ID can only be an immutable historical row already
	// folded into v.listed[""] (never duplicated alongside listed[""] in v.sortedTaskFPs).
	_, hasColdDigest := v.listed[""]
	changed := gen == 0 && v.told == nil && h.ViewRunning()
	if v.told == nil {
		v.told = make(map[string]projection.Class, len(listed))
	}
	for id, row := range listed {
		if ids != nil && id == "" {
			continue
		}
		if ids != nil && wholeCurrent && hasColdDigest {
			if _, activeInWhole := v.listed[id]; !activeInWhole {
				continue
			}
		}
		if was, ok := v.told[id]; ok && was != row.view {
			if !(ids == nil && v.seeded[id]) {
				changed = true
			}
		}
		delete(v.seeded, id)
		v.told[id] = row.view
	}
	// A partial commit before any whole-list snapshot at the current writes cannot populate or mutate
	// v.listed as a full snapshot (its missing rows and cold history would make currentTaskRevision
	// return an incomplete hash). Still record v.told and v.next clocks for push detection and wakes.
	if ids != nil && !wholeCurrent {
		for id := range ids {
			if id == "" {
				continue
			}
			delete(v.next, id)
			if at, ok := next[id]; ok && !at.IsZero() {
				if v.next == nil {
					v.next = make(map[string]time.Time, len(next))
				}
				v.next[id] = at
			}
		}
		return changed
	}

	listedDirty := false
	if ids == nil {
		if windowEnabled {
			maps.DeleteFunc(v.told, func(id string, _ projection.Class) bool { _, ok := listed[id]; return !ok })
		}
		v.listed, v.next, v.listedWrites = listed, next, writes
		if hasMoves {
			v.listedMoves, v.listedHasMoves = moves, true
		} else {
			v.listedMoves, v.listedHasMoves = 0, false
		}
		listedDirty = true
	} else {
		for id := range ids {
			if id == "" {
				continue
			}
			delete(v.next, id)
			if skippedHistorical[id] {
				continue
			}
			if hasColdDigest {
				if _, activeInWhole := v.listed[id]; !activeInWhole {
					continue
				}
			}
			oldRow, hadOld := v.listed[id]
			if row, ok := listed[id]; ok {
				if !hadOld || oldRow != row {
					v.listed[id] = row
					if !hadOld || oldRow.task != row.task || !oldRow.taskNextChangeAt.Equal(row.taskNextChangeAt) {
						listedDirty = true
					}
				}
			} else if hadOld {
				delete(v.listed, id)
				if oldRow.task != ([32]byte{}) {
					listedDirty = true
				}
			}
			if at, ok := next[id]; ok && !at.IsZero() {
				if v.next == nil {
					v.next = make(map[string]time.Time, len(next))
				}
				v.next[id] = at
			}
		}
	}
	if listedDirty {
		v.rebuildTaskFingerprintCacheLocked()
	}
	return changed
}

// Differ records that a list read found a row reading differently. The apps are told once Settle passed, with whatever
// else changed by then; a push before that tells them, and this one is dropped.
func (v *View) Differ(h Host) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.differs = true
	v.armSettleLocked(h)
}

// MarkMachine records that the runs on machine changed and arms the settle check, unless one already waits or the
// service stopped. The root checks that an open to-do has a run on the machine before calling.
func (v *View) MarkMachine(h Host, machine string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.machines == nil {
		v.machines = map[string]bool{}
	}
	v.machines[machine] = true
	v.moves.Add(1)
	v.armSettleLocked(h)
}

// SettleFired takes the settle callback's locked section: it clears the armed state and returns whether a list-read
// difference was waiting.
func (v *View) SettleFired() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	differs := v.differs
	v.armed, v.settle, v.differs = false, nil, false
	return differs
}

// RunRecheck works out again the views of the to-dos with a run on the computers that changed, one pass at a time: a
// settle that passes meanwhile marks again, so the check runs the changed machines once more when done and an older
// check never lands after a newer one. The root performs the to-do reads and projection outside the view lock.
func (v *View) RunRecheck(h Host, book *Book) {
	v.mu.Lock()
	if v.rechecking {
		v.again = true
		v.mu.Unlock()
		return
	}
	v.rechecking = true
	for {
		machines, gen, writes := v.machines, v.gen, book.writes.Load()
		v.machines, v.again = nil, false
		v.mu.Unlock()

		if len(machines) > 0 && h.ViewActive() && h.ViewLoaded() {
			h.ViewRecheckBatch(machines, gen, writes)
		}

		v.mu.Lock()
		if !v.again {
			break
		}
	}
	v.rechecking = false
	v.mu.Unlock()
}

// WakeDue validates the clock check's sequence, clears its waiting timer and returns the to-dos due at now with the
// generation and write number to read them at. With nothing due or the to-dos not loaded it re-arms and returns ok
// false. The returned due map is a detached snapshot the root reads without the view lock.
func (v *View) WakeDue(h Host, book *Book, seq uint64, loaded bool) (due map[string]bool, gen, writes uint64, now time.Time, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if seq != v.wakeSeq {
		return nil, 0, 0, time.Time{}, false
	}
	v.wake, v.wakeAt = nil, time.Time{}
	now = v.clock()
	due = v.dueLocked(now)
	if len(due) == 0 || !loaded {
		if len(due) > 0 {
			v.woke = now
		}
		v.armWakeLocked(h)
		return nil, 0, 0, now, false
	}
	v.woke = now
	gen, writes = v.gen, book.writes.Load()
	return due, gen, writes, now, true
}

// Arm schedules the clock check again after a check failed to read the to-dos.
func (v *View) Arm(h Host) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.armWakeLocked(h)
}

// clock is the views' now.
func (v *View) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

// scheduleLocked runs f after d: on the tests' clock, else on a real timer, which it answers (v.mu held).
func (v *View) scheduleLocked(d time.Duration, f func()) *time.Timer {
	if v.after != nil {
		v.after(d, f)
		return nil
	}
	v.runs.Add(1)
	return time.AfterFunc(d, func() {
		defer v.runs.Done()
		f()
	})
}

// stopLocked stops both real-clock timers; a callback already running finishes (v.mu held).
func (v *View) stopLocked() {
	if v.settle != nil && v.settle.Stop() {
		v.runs.Done()
		v.armed = false
	}
	v.settle = nil
	v.stopWakeLocked()
}

// stopWakeLocked drops the clock's waiting check (v.mu held).
func (v *View) stopWakeLocked() {
	if v.wake != nil && v.wake.Stop() {
		v.runs.Done()
	}
	v.wake, v.wakeAt = nil, time.Time{}
	v.wakeSeq++
}

// armSettleLocked has the settle callback run once Settle passed, unless it waits already or the service stopped
// (v.mu held).
func (v *View) armSettleLocked(h Host) {
	if v.armed || !h.ViewActive() {
		return
	}
	v.armed = true
	v.settle = v.scheduleLocked(Settle, h.ViewSettle)
}

// armWakeLocked sets the clock check at the earliest next_change_at kept, no sooner than WakeEvery after it last
// worked the views out and no later than WakeCap from now; a check already due sooner stays (it finds nothing due and
// sets the next). Called after every push, list read and check (v.mu held). Like Run's loops it runs only while the
// service does: before Run (a test that never starts it, on the real clock) nothing would stop the checks, each
// setting the next.
func (v *View) armWakeLocked(h Host) {
	due := v.earliestLocked()
	if due.IsZero() || !h.ViewActive() || (!h.ViewRunning() && v.after == nil) {
		v.stopWakeLocked()
		return
	}
	now := v.clock()
	at := due
	if !v.woke.IsZero() && at.Before(v.woke.Add(WakeEvery)) {
		at = v.woke.Add(WakeEvery)
	}
	if limit := now.Add(WakeCap); at.After(limit) {
		at = limit
	}
	if !v.wakeAt.IsZero() && !at.Before(v.wakeAt) {
		return
	}
	v.stopWakeLocked()
	seq := v.wakeSeq
	v.wakeAt = at
	v.wake = v.scheduleLocked(max(at.Sub(now), 0), func() { h.ViewWake(seq) })
}

// earliestLocked is the earliest next_change_at kept; zero when none is (v.mu held).
func (v *View) earliestLocked() time.Time {
	var due time.Time
	for _, at := range v.next {
		if due.IsZero() || at.Before(due) {
			due = at
		}
	}
	return due
}

// dueLocked are the to-dos whose next_change_at kept is not after now (v.mu held).
func (v *View) dueLocked(now time.Time) map[string]bool {
	var due map[string]bool
	for id, at := range v.next {
		if !now.Before(at) {
			if due == nil {
				due = map[string]bool{}
			}
			due[id] = true
		}
	}
	return due
}
