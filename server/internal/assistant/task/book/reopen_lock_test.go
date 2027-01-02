package book

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/db"
)

// reopenReviewHost supplies only the two host calls a memory-only review close reaches. The embedded interface
// satisfies the remaining ReviewHost methods; reaching one of them panics instead of silently using a fake.
type reopenReviewHost struct{ ReviewHost }

func (reopenReviewHost) PrepareReviewNotice(ReviewClose, time.Time, bool, bool) (*db.FeedRow, error) {
	return nil, nil
}

func (reopenReviewHost) ValidateReviewClose(context.Context, Todo, ReviewClose) error { return nil }

type reopenReviewPublisher struct{}

func (reopenReviewPublisher) PublishReviewEffects(context.Context, ReviewEffects) {}

// reopenTodoRow is the book-local form of the root's todoRowOf for the memory edit used by the reopen probe.
func reopenTodoRow(t Todo) db.TodoRow {
	row := db.TodoRow{
		ID: t.ID, Title: t.Title, Notes: t.Notes, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Origin: t.Origin, PlanID: t.PlanID, StartError: t.StartError, DoneBy: t.DoneBy, DoneReason: t.DoneReason,
		ReopenedAt: t.ReopenedAt, ExternalRun: cloneExternalRun(t.ExternalRun),
	}
	t.KeepPlan(&row)
	return row
}

// reopenEditMemory applies an edit to the resident row as the root's memory store does.
func reopenEditMemory(b *Book) func(context.Context, string, db.TodoEdit, []string, time.Time) (*db.TodoRow, error) {
	return func(_ context.Context, id string, edit db.TodoEdit, _ []string, at time.Time) (*db.TodoRow, error) {
		cur, ok := b.Now(id)
		if !ok {
			return nil, db.ErrTodoNotFound
		}
		row := reopenTodoRow(cur)
		edit.Apply(&row, at)
		row.StateRevision++
		return &row, nil
	}
}

func waitBookFor(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(min(time.Since(start)+time.Millisecond, 10*time.Millisecond)) { // sleep-ok: poll interval of a deadline loop, doubling from 1 ms to 10 ms: most conditions hold within a few ms (#26136)
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func bookGoroutineStacks() []string {
	buf := make([]byte, 1<<16)
	for {
		if n := runtime.Stack(buf, true); n < len(buf) {
			return strings.Split(string(buf[:n]), "\n\n")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// commitGuardedReviewLocked is the book form of updateSupervisionGuardedLockedAt: the caller holds b.writing, so the
// ledger transaction takes only reviewWriting. closing selects the accepted terminal close instead of a plain ledger
// publish and reports whether the row was closed.
func commitGuardedReviewLocked(b *Book, ctx context.Context, id string, state string, closing bool) (ledger Supervision, changed, closed bool, effects *reviewEffects, err error) {
	tx, err := b.beginLedger(ctx, id, time.Now(), db.TodoSupervisionGuard{}, nil, false, false)
	if err != nil {
		return Supervision{}, false, false, nil, err
	}
	if tx.t.DoneAt != nil {
		tx.abort()
		return *tx.v, false, false, nil, nil
	}
	tx.v.State = state
	if !closing {
		published, err := tx.commitChanged()
		if err != nil {
			return Supervision{}, false, false, nil, err
		}
		return published.ledger, true, false, nil, nil
	}

	tx.finalize()
	closeReq := ReviewClose{reason: "accepted", accepted: true}
	row, closeEffects, err := b.commitReviewClose(ctx, tx, closeReq, ReviewInput{
		id: id, at: time.Now(), close: &closeReq, host: reopenReviewHost{},
	})
	if err != nil {
		tx.abort()
		return Supervision{}, false, false, nil, err
	}
	published, err := tx.publish()
	if err != nil {
		return Supervision{}, false, false, nil, err
	}
	return published.ledger, true, row != nil, closeEffects, nil
}

func TestTodoReopenWaitsBehindTerminalReviewAndPark(t *testing.T) {
	for _, state := range []string{ReviewAccepted, ReviewParked} {
		t.Run(state, func(t *testing.T) {
			now := time.Now()
			b := New(Config{})
			// Use a different to-do so the order is tested across the global writers.
			b.rows = map[string]*Todo{
				"reopened": {
					ID: "reopened", Origin: "c", DoneAt: &now, UpdatedAt: now,
					Supervision: &Supervision{Supervisor: "lead", State: ReviewAccepted},
				},
				"reviewed": {
					ID: "reviewed", Origin: "c",
					Supervision: &Supervision{Supervisor: "lead"},
				},
			}
			b.activeBySession = map[[2]string]string{}

			// Stop the terminal review or guarded park just after it takes the to-do writer.
			// A reopen must queue here without taking the ledger writer that this path needs next.
			b.writing.Lock()
			done := false
			reopenDone := make(chan error, 1)
			go func() {
				_, err := b.Edit(t.Context(), EditRequest{
					id: "reopened", edit: db.TodoEdit{Done: &done}, memory: true,
					current: b.Now, editMemory: reopenEditMemory(b),
				})
				reopenDone <- err
			}()
			holdingTodo := true
			defer func() {
				if holdingTodo {
					b.writing.Unlock()
				}
				select {
				case err := <-reopenDone:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(5 * time.Second):
					t.Error("reopen did not finish after the to-do writer was released")
				}
			}()
			waitBookFor(t, "reopen at the write lock", func() bool {
				for _, stack := range bookGoroutineStacks() {
					if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, "(*Book).Edit") {
						return true
					}
				}
				return false
			})
			if !b.reviewWriting.TryLock() {
				t.Fatal("reopen holds the ledger writer while waiting for the to-do writer")
			}
			b.reviewWriting.Unlock()
			closing := state == ReviewAccepted
			ledger, changed, wasClosed, effects, err := commitGuardedReviewLocked(b, t.Context(), "reviewed", state, closing)
			b.writing.Unlock()
			holdingTodo = false
			if err != nil || !changed || ledger.State != state {
				t.Fatalf("review/park did not commit while reopen was queued: state=%s changed=%t err=%v", ledger.State, changed, err)
			}
			if closing {
				if !wasClosed {
					t.Fatal("terminal review left the to-do open")
				}
				b.PublishReview(t.Context(), ReviewOutcome{effects: effects}, reopenReviewPublisher{})
			}
		})
	}
}

// Every write below moves one session from a to-do to another and closes the first. A read that takes the bindings and
// the rows, or the rows twice, in two lock sections sees half of it.
func TestMergedTodoReadsSeeOneState(t *testing.T) {
	now, ref := time.Now(), [2]string{"box", "s1"}
	b := New(Config{})
	b.rows = map[string]*Todo{"p1": {ID: "p1", Origin: "c"}, "p2": {ID: "p2", Origin: "c"}}
	b.activeBySession = map[[2]string]string{}
	assign := func(open, done string) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.rows["t"+open] = &Todo{ID: "t" + open, Title: "open", Origin: "c", PartOf: "p" + open, Supervision: &Supervision{Supervisor: "lead" + open}}
		b.rows["t"+done] = &Todo{ID: "t" + done, Title: "done", Origin: "c", PartOf: "p" + done, DoneAt: &now, Supervision: &Supervision{State: ReviewAccepted}}
		b.activeBySession[ref] = "t" + open
	}
	assign("1", "2")
	same := func(a, b string) bool { return a == b }
	whileWriting(3000, func(int) {
		assign("2", "1")
		assign("1", "2")
	}, func(int) {
		if id, parent, bound := b.SessionWork(ref[0], ref[1]); !bound || parent != "lead"+id[1:] {
			t.Fatalf("session work: %s reports to %q", id, parent)
		}
		if !b.SessionProtection(ref[0], []string{ref[1]}, "", same).HasActiveOrUnknownTask() {
			t.Fatal("session protection: a working session counts as free to close")
		}
		if _, _, _, openAgents, _ := b.PlanParentCandidates("", "c", false, now); !openAgents[ref] {
			t.Fatal("plan parents: a working session is offered as finished")
		}
		accepted, open := b.OrphanInputs()
		for _, row := range open {
			if row.PartOf != "" && len(accepted[row.PartOf]) != 0 {
				t.Fatalf("orphan inputs: %s is both open and accepted", row.ID)
			}
		}
	})
}

// Resolving a machine's alias can read the store, so no query may do it while it holds the to-dos' lock.
func TestTodoQueriesResolveAliasesOutsideTheLock(t *testing.T) {
	now, asked := time.Now(), 0
	b := New(Config{})
	b.activeBySession = map[[2]string]string{{"alias", "s1"}: "work"}
	b.rows = map[string]*Todo{
		"lead": {ID: "lead", Origin: "c", DoneAt: &now, Agents: []TodoAgent{{MachineID: "box", SessionID: "lead-1", Source: sourceLeader}}},
		"work": {ID: "work", Origin: "c", Supervision: &Supervision{Supervisor: "alias/lead-1"}, Agents: []TodoAgent{{MachineID: "alias", SessionID: "s1"}}},
	}
	b.gen.Store(1)
	canonical := func(machine string) string {
		asked++
		if !b.mu.TryLock() {
			t.Fatalf("resolved %q under the to-dos' lock", machine)
		}
		b.mu.Unlock()
		return strings.Replace(machine, "alias", "box", 1)
	}
	open, _, _ := b.CardCancellation("box", "s1", "", canonical)
	if !open || b.SessionTodoID("box", "s1", canonical) != "work" || !b.TaskFollowers(canonical)[[2]string{"box", "s1"}] {
		t.Fatal("an agent linked under an alias was missed")
	}
	closed := b.ClosedDirectionRows(TodoIndexSnapshot(b.rows), map[string]bool{"work": true}, canonical)
	if tree := b.DirectionTreeRows(canonical); len(tree) != 2 || len(closed) != 2 || asked != 6 {
		t.Fatalf("leader named by an alias: tree %d rows, closed %d rows, %d lookups", len(tree), len(closed), asked)
	}
}

// whileWriting runs write over and over beside n calls of read.
func whileWriting(n int, write, read func(i int)) {
	var stop atomic.Bool
	var writer sync.WaitGroup
	writer.Go(func() {
		for i := 0; !stop.Load(); i++ {
			write(i)
		}
	})
	defer func() { stop.Store(true); writer.Wait() }()
	for i := range n {
		read(i)
	}
}

// A to-do is bound to its session until the write that closes it. A reader that looked at the binding and at the closed
// to-dos in two turns of the lock could find it in neither.
func TestTurnSupervisedSeesATaskOpenOrClosed(t *testing.T) {
	key, now := [2]string{"box", "s1"}, time.Now()
	task := &Todo{ID: "t", Supervision: &Supervision{Supervisor: "lead"}, Agents: []TodoAgent{{MachineID: key[0], SessionID: key[1]}}}
	b := New(Config{})
	b.rows = map[string]*Todo{"t": task}
	b.activeBySession = map[[2]string]string{key: "t"}
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if i%2 == 0 {
			task.DoneAt = &now
			delete(b.activeBySession, key)
		} else {
			task.DoneAt = nil
			b.activeBySession[key] = "t"
		}
	}, func(int) {
		if !b.TurnSupervised(key, now.Add(-time.Hour)) {
			t.Fatal("the task was neither open nor closed since the turn started")
		}
	})
}

// A line is written for one report. A writer that checked the report in one turn of the lock and wrote in the next could
// put it on the report that came between.
func TestProgressLineStaysWithItsReport(t *testing.T) {
	b := New(Config{})
	b.rows = map[string]*Todo{"t": {ID: "t", Supervision: &Supervision{Progress: &TaskProgress{}}}}
	report := func() TaskProgress {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return *b.rows["t"].Supervision.Progress
	}
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.rows["t"].Supervision = &Supervision{Progress: &TaskProgress{At: time.Unix(int64(i), 0)}}
	}, func(int) {
		at := report().At
		b.SetProgressLine("t", at, at.String())
		if p := report(); p.Line != "" && p.Line != p.At.String() {
			t.Fatalf("the report of %v carries the line of %s", p.At, p.Line)
		}
	})
	wrote := b.SetProgressLine("gone", time.Time{}, "x")
	if gen := b.gen.Load(); gen != 0 || wrote {
		t.Fatalf("a line moved the generation to %d, or was written on a to-do that is gone", gen)
	}
}

// A leader pass skips a book still at the generation of its last clean pass, never one with a review half put in.
func TestLeaderTasksSkipOnlyAnUnchangedBook(t *testing.T) {
	b := New(Config{})
	b.rows = map[string]*Todo{"t": {ID: "t", PRs: []string{"pr"}, Supervision: &Supervision{Supervisor: "lead"}}}
	lead := []string{"lead"}
	var put atomic.Uint64
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.rows["t"].Supervision = &Supervision{Supervisor: "lead", Round: i}
		put.Add(1)
		runtime.Gosched()
		b.gen.Add(1)
	}, func(int) {
		clean, reviews := b.gen.Load(), put.Load()
		if _, _, skipped := b.LeaderTasks(lead, true, time.Time{}, true, clean); skipped && reviews > clean {
			t.Fatalf("skipped at generation %d with review %d put in", clean, reviews)
		}
	})
	gen := b.gen.Load()
	if tasks, _, skipped := b.LeaderTasks(lead, true, time.Time{}, true, gen); !skipped || tasks != nil {
		t.Fatal("an unchanged book was read again")
	}
	tasks, got, skipped := b.LeaderTasks(lead, true, time.Time{}, false, gen)
	if skipped || got != gen || len(tasks) != 1 {
		t.Fatalf("a pass that may not skip: %v, %d of %d, %d tasks", skipped, got, gen, len(tasks))
	}
	tasks[0].PRs[0], tasks[0].Supervision.Supervisor = "edited", "edited"
	if again, _, _ := b.LeaderTasks(lead, true, time.Time{}, false, 0); len(again) != 1 || again[0].PRs[0] != "pr" || again[0].Supervision.Supervisor != "lead" {
		t.Fatal("editing a task that was read changed the book")
	}
}

func TestBookWritesOfAMissingRow(t *testing.T) {
	b := New(Config{})
	b.rows = map[string]*Todo{}
	b.SetOrigin("gone", "conv2")
	b.SetStage("gone", stages.TodoStage{Stage: "review"})
	if b.gen.Load() != 2 || len(b.rows) != 0 {
		t.Fatalf("generation %d, rows %v", b.gen.Load(), b.rows)
	}
	b.SetFollowedPRs("gone", stages.TodoStage{})
	if b.gen.Load() != 2 {
		t.Fatal("followed PRs moved the generation")
	}
}
