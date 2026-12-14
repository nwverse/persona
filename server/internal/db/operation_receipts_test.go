package db

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOperationReceiptIsolationAndRollback(t *testing.T) {
	ctx, store := t.Context(), open(t)
	makeOp := func(scope string) *Operation {
		op, err := NewOperation(scope, "todo", "same-key", "", nil, "Review")
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	write := func(scope string) error {
		op := makeOp(scope)
		return store.Transaction(ctx, func(tx pgx.Tx) error {
			return op.CreateTodo(ctx, tx, func() (string, error) {
				_, err := tx.Exec(ctx, `INSERT INTO todos(id,title) VALUES ($1,'Review')`, scope)
				return scope, err
			})
		})
	}
	if err := write("first"); err != nil {
		t.Fatal(err)
	}
	other := makeOp("second")
	if err := store.ReadOperation(ctx, other); err != nil || other.Receipt() != nil {
		t.Fatalf("cross-scope read: %s %v", other.Receipt(), err)
	}
	if err := write("second"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"first", "second"} {
		op := makeOp(scope)
		if err := store.ReadOperation(ctx, op); err != nil || !bytes.Contains(op.Receipt(), []byte(`"`+scope+`"`)) {
			t.Fatalf("scope %s: %s %v", scope, op.Receipt(), err)
		}
	}
	abort := errors.New("abort after insert")
	op := makeOp("rollback")
	err := store.Transaction(ctx, func(tx pgx.Tx) error {
		if err := op.CreateTodo(ctx, tx, func() (string, error) {
			_, err := tx.Exec(ctx, `INSERT INTO todos(id,title) VALUES ('rollback','Review')`)
			return "rollback", err
		}); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if err := write("rollback"); err != nil {
		t.Fatalf("rollback left a receipt or to-do: %v", err)
	}
}

func TestOperationReceiptTapWindowAndConcurrency(t *testing.T) {
	store, ctx := pagesDB(t)
	page := mustKeep(t, store, mustCreate(t, store, draft(1, "c1", "Running", pagesBase)), pagesBase)
	var made atomic.Int32
	var group sync.WaitGroup
	results := make(chan string, 9)
	tap := func(at time.Time) {
		op, err := NewOperation("owner", "page_action", "tap", "", &page.Version, page.ID)
		if err != nil {
			t.Error(err)
			return
		}
		row := pageTap(page, page.Version, "done", nil, at)
		row.Operation = op
		_, created, err := store.BeginAssistantPageAction(ctx, row)
		if err != nil && !errors.Is(err, ErrOperationReplay) {
			t.Error(err)
			return
		}
		if created {
			made.Add(1)
		}
		results <- string(op.Receipt())
	}
	for range 8 {
		group.Go(func() { tap(pagesBase) })
	}
	group.Wait()
	tap(pagesBase.Add(AssistantPageTapDedupe + time.Minute))
	close(results)
	rows, err := store.AssistantPageActions(ctx, page.ID, 10)
	if err != nil || made.Load() != 1 || len(rows) != 1 || len(results) != 9 {
		t.Fatalf("created %d, rows %d, results %d: %v", made.Load(), len(rows), len(results), err)
	}
	lookup, err := NewOperation("owner", "", "tap", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReadOperation(ctx, lookup); err != nil || !bytes.Contains(lookup.Receipt(), []byte(rows[0].ID)) ||
		!bytes.Contains(lookup.Receipt(), []byte(`"pending"`)) {
		t.Fatalf("queued action: %s %v", lookup.Receipt(), err)
	}
	for result := range results {
		if result != string(lookup.Receipt()) {
			t.Fatalf("replayed %s, lookup %s", result, lookup.Receipt())
		}
	}
}

func TestOperationReceiptOnlyLinkedWriteSettlesTap(t *testing.T) {
	store, ctx := pagesDB(t)
	page := mustKeep(t, store, mustCreate(t, store, draft(1, "c1", "Running", pagesBase)), pagesBase)
	op, err := NewOperation(assistantwire.AssistantID, "page_action", "tap-outcome", "", nil, page.ID)
	if err != nil {
		t.Fatal(err)
	}
	tap := pageTap(page, page.Version, "done", nil, pagesBase)
	tap.Operation = op
	if _, created, err := store.BeginAssistantPageAction(ctx, tap); err != nil || !created {
		t.Fatalf("tap: %v %v", created, err)
	}
	lease := time.Now().Add(time.Minute)
	if leased, err := store.ClaimAssistantPageDelivery(ctx, tap.ID, lease); err != nil || leased == nil {
		t.Fatalf("lease: %v %v", leased, err)
	}
	if _, err := store.SettleAssistantPageDelivery(ctx, AssistantPageDelivery{ID: tap.ID, Lease: lease,
		Status: AssistantPageTapSent, At: time.Now(), TargetMachine: "m1", TargetConversation: "c1"}); err != nil {
		t.Fatal(err)
	}
	update := AssistantPageUpdate{ID: page.ID, ReplyToAction: tap.ID, Expected: page.Version, View: pageView("Finished"),
		By: AssistantPageWriter{Kind: AssistantPageByAgent, Machine: "m1", Session: "other"}, At: time.Now()}
	if _, err := store.UpdateAssistantPage(ctx, update); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("another conversation settled the tap: %v", err)
	}
	if err := store.ReadOperation(ctx, op); err != nil || !bytes.Contains(op.Receipt(), []byte(`"pending"`)) {
		t.Fatalf("delivery: %s %v", op.Receipt(), err)
	}
	update.By.Session = "c1"
	updated, err := store.UpdateAssistantPage(ctx, update)
	if err != nil || updated.Version != page.Version+1 {
		t.Fatalf("page update: %+v %v", updated, err)
	}
	update.Expected = updated.Version
	if _, err := store.UpdateAssistantPage(ctx, update); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("settled twice: %v", err)
	}
	if err := store.ReadOperation(ctx, op); err != nil || !bytes.Contains(op.Receipt(), []byte(`"committed"`)) {
		t.Fatalf("committed: %s %v", op.Receipt(), err)
	}
}
