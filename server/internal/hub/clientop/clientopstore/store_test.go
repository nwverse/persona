package clientopstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openClientOps(t *testing.T, opts ...db.OpenOption) (*Store, *db.DB, db.SQLHandle) {
	t.Helper()
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), rawURL, db.HubSet, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	exec := db.NewExecutor(d)
	clear := func() {
		if _, err := exec.Exec(context.Background(), `TRUNCATE client_ops, sent_messages, session_start_echoes`); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	return NewFromDB(d), d, exec
}

type clientOpStoreProvider struct{ s *Store }

func (p clientOpStoreProvider) ClientOpStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type nestedEmbeddedDBWrapper struct {
	*embeddedDBWrapper
}

type cyclicEmbeddedWrapper struct {
	*cyclicEmbeddedWrapper
}

type customClientOpReader struct {
	called bool
}

func (c *customClientOpReader) ClientOp(context.Context, string) (*ClientOp, error) {
	c.called = true
	return &ClientOp{ID: "custom-1", Kind: "message", State: "done"}, nil
}

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	var nilStore *Store
	if got := StoreOf(nilStore); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	var nilDB *db.DB
	if got := StoreOf(nilDB); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	var nilHandle *db.SQLHandle
	if got := StoreOf(nilHandle); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf((*embeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&nestedEmbeddedDBWrapper{nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{}}); got != nil {
		t.Fatalf("StoreOf(nested nil *db.DB) = %v, want nil", got)
	}
	cyc := &cyclicEmbeddedWrapper{}
	cyc.cyclicEmbeddedWrapper = cyc
	if got := StoreOf(cyc); got != nil {
		t.Fatalf("StoreOf(cyclic) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := s.ClientOpStoreHandle(); got != s {
		t.Fatalf("ClientOpStoreHandle() = %p, want %p", got, s)
	}
	if got := StoreOf(clientOpStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(&embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}}); got == nil {
		t.Fatal("StoreOf(nested embedded *db.DB) = nil, want non-nil adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}
}

func TestResolve(t *testing.T) {
	type reader interface {
		ClientOp(context.Context, string) (*ClientOp, error)
	}
	if _, ok := Resolve[reader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*customClientOpReader)(nil)); ok {
		t.Fatal("Resolve((*customClientOpReader)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*embeddedDBWrapper)(nil)); ok {
		t.Fatal("Resolve((*embeddedDBWrapper)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader](&embeddedDBWrapper{}); ok {
		t.Fatal("Resolve(&embeddedDBWrapper{DB: nil}) succeeded, want false")
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	// Custom fake is returned directly without wrapping.
	custom := &customClientOpReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if row, err := gotCustom.ClientOp(context.Background(), "custom-1"); err != nil || !custom.called || row == nil || row.ID != "custom-1" {
		t.Fatalf("custom reader = (%+v, %v, called=%v)", row, err, custom.called)
	}

	// Provider returns its underlying *Store.
	s := NewFromDB(&db.DB{})
	gotProv, ok := Resolve[reader](clientOpStoreProvider{s: s})
	if !ok || gotProv != s {
		t.Fatalf("Resolve(provider) = (%v, %v), want (%p, true)", gotProv, ok, s)
	}

	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.ClientOp(context.Background(), "op-1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB err = %v, want db.ErrNilExecutor", err)
	}

	// Embedded *db.DB wrapper (direct pointer, value, and nested) adapts through StoreOf.
	for name, raw := range map[string]any{
		"ptr":    &embeddedDBWrapper{DB: &db.DB{}},
		"value":  embeddedDBWrapper{DB: &db.DB{}},
		"nested": &nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}},
	} {
		gotWrapped, ok := Resolve[reader](raw)
		if !ok || gotWrapped == nil {
			t.Fatalf("Resolve(%s) = (%v, %v), want adapted *Store", name, gotWrapped, ok)
		}
		if _, err := gotWrapped.ClientOp(context.Background(), "op-1"); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("adapted %s err = %v, want db.ErrNilExecutor", name, err)
		}
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	var nilHandle *db.SQLHandle

	cases := []struct {
		name  string
		store *Store
	}{
		{"nil store", nil},
		{"zero store", &Store{}},
		{"nil executor", New(nil)},
		{"typed-nil SQLHandle", New(nilHandle)},
		{"zero SQLHandle", New(db.SQLHandle{})},
		{"nil db", NewFromDB(nil)},
		{"detached db", NewFromDB(&db.DB{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.store
			op := ClientOp{ID: "00000000-0000-4000-8000-000000000001", Kind: "message", Target: json.RawMessage(`{}`), Digest: "d"}
			if _, _, err := s.BeginClientOp(ctx, op); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("BeginClientOp err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := s.ClaimOrphanClientOp(ctx, op.ID, now, 15*time.Second); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ClaimOrphanClientOp err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ClientOp(ctx, op.ID); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ClientOp err = %v, want ErrNilExecutor", err)
			}
			if err := s.FinishClientOp(ctx, op.ID, "done", json.RawMessage(`{}`)); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("FinishClientOp err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.FinishClientOpFenced(ctx, op.ID, "done", json.RawMessage(`{}`), now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("FinishClientOpFenced err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.FinishClientOpFenced(ctx, op.ID, "done", json.RawMessage(`{}`), time.Time{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("FinishClientOpFenced(zero fence) err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ConvergeClientOpFenced(ctx, op.ID, "unknown", json.RawMessage(`{}`), "pending", now, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ConvergeClientOpFenced err = %v, want ErrNilExecutor", err)
			}
			if err := s.ForgetClientOp(ctx, op.ID); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ForgetClientOp err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ForgetClientOpFenced(ctx, op.ID, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ForgetClientOpFenced err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ForgetClientOpFenced(ctx, op.ID, time.Time{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ForgetClientOpFenced(zero fence) err = %v, want ErrNilExecutor", err)
			}
			if err := s.RecoverClientOps(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RecoverClientOps err = %v, want ErrNilExecutor", err)
			}
			if err := s.CleanupClientOps(ctx, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("CleanupClientOps err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.SettleClientOps(ctx, []string{"todo_answer"}, "assistant", "ref", "done"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SettleClientOps err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ReopenClientOp(ctx, op.ID, "failed"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReopenClientOp err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := s.ReopenClientOpFenced(ctx, op.ID, "failed"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReopenClientOpFenced err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ReclaimClientOp(ctx, op.ID); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReclaimClientOp err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestClientOps(t *testing.T) {
	s, _, exec := openClientOps(t)
	ctx := context.Background()
	op := ClientOp{ID: "00000000-0000-4000-8000-000000000001", DeviceID: "device", Kind: "message",
		Target: json.RawMessage(`{"path":"/api/v1/sessions/m/s/messages"}`), Digest: "digest"}
	var wg sync.WaitGroup
	claims := make(chan bool, 8)
	for i := 0; i < cap(claims); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stored, claimed, err := s.BeginClientOp(ctx, op)
			if err != nil || stored == nil || stored.State != "pending" || stored.Digest != op.Digest {
				t.Errorf("claim = %+v, %v", stored, err)
			}
			claims <- claimed
		}()
	}
	wg.Wait()
	close(claims)
	count := 0
	for claimed := range claims {
		if claimed {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("executors = %d", count)
	}
	result := json.RawMessage(`{"status":201,"body":"eyAib2siOiB0cnVlIH0K"}`)
	if err := s.FinishClientOp(ctx, op.ID, "done", result); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishClientOp(ctx, op.ID, "unknown", nil); err != nil {
		t.Fatal(err)
	}
	op.Digest = "changed"
	stored, claimed, err := s.BeginClientOp(ctx, op)
	if err != nil || claimed || stored.State != "done" || stored.Digest != "digest" {
		t.Fatalf("existing = %+v, claimed = %v, err = %v", stored, claimed, err)
	}
	var saved struct {
		Status int
		Body   []byte
	}
	if err := json.Unmarshal(stored.Result, &saved); err != nil || saved.Status != 201 || string(saved.Body) != "{ \"ok\": true }\n" {
		t.Fatalf("saved result = %s, %v", stored.Result, err)
	}
	op.ID = "00000000-0000-4000-8000-000000000002"
	if _, _, err := s.BeginClientOp(ctx, op); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverClientOps(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := s.ClientOp(ctx, op.ID); err != nil || stored.State != "unknown" {
		t.Fatalf("recovered = %+v, %v", stored, err)
	}
	if _, err := exec.Exec(ctx, `UPDATE client_ops SET created_at = now() - interval '31 days' WHERE id = $1`, op.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupClientOps(ctx, time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	if stored, err := s.ClientOp(ctx, op.ID); err != nil || stored != nil {
		t.Fatalf("expired = %+v, %v", stored, err)
	}
	if stored, err := s.ClientOp(ctx, "00000000-0000-4000-8000-000000000001"); err != nil || stored == nil {
		t.Fatalf("recent receipt removed: %+v, %v", stored, err)
	}

	// A finished receipt is taken back only from the state it was read in, by one retry, and loses its answer.
	op.ID = "00000000-0000-4000-8000-000000000003"
	if _, _, err := s.BeginClientOp(ctx, op); err != nil {
		t.Fatal(err)
	}
	if taken, err := s.ReopenClientOp(ctx, op.ID, "pending"); err != nil || taken {
		t.Fatalf("reopened a pending receipt: %v, %v", taken, err)
	}
	if err := s.FinishClientOp(ctx, op.ID, "failed", json.RawMessage(`{"status":409,"body":"e30K"}`)); err != nil {
		t.Fatal(err)
	}
	if taken, err := s.ReopenClientOp(ctx, op.ID, "unknown"); err != nil || taken {
		t.Fatalf("reopened from a state it is not in: %v, %v", taken, err)
	}
	if taken, err := s.ReopenClientOp(ctx, op.ID, "failed"); err != nil || !taken {
		t.Fatalf("reopen = %v, %v", taken, err)
	}
	if taken, err := s.ReopenClientOp(ctx, op.ID, "failed"); err != nil || taken {
		t.Fatalf("a second retry reopened it too: %v, %v", taken, err)
	}
	if stored, err := s.ClientOp(ctx, op.ID); err != nil || stored.State != "pending" || stored.Result != nil {
		t.Fatalf("reopened = %+v, %v", stored, err)
	}
}

func TestPendingClientOpsIndexed(t *testing.T) {
	_, _, exec := openClientOps(t)
	ctx := context.Background()
	err := exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// A test table is too small for the planner to prefer any index on its own; rule the scan out to see the choice.
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN `+RecoverClientOpsSQL)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if plan := strings.Join(lines, "\n"); !strings.Contains(plan, "client_ops_pending") {
			t.Fatalf("%s\nplan:\n%s", RecoverClientOpsSQL, plan)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A slot switch behind the hub edge: the next hub's start makes the receipts still pending unknown, while the slot
// switched away from is still finishing one of them. Its outcome is written all the same, so a retry reads it instead
// of unknown for good; a receipt the executor finished as unknown itself, or finished already, is left as it is.
func TestClientOpFinishedAfterTheNextHubRecoveredIt(t *testing.T) {
	s, _, _ := openClientOps(t)
	ctx := context.Background()
	begin := func(id string) {
		t.Helper()
		if _, claimed, err := s.BeginClientOp(ctx, ClientOp{ID: id, Kind: "message", Target: json.RawMessage(`{}`), Digest: "d"}); err != nil || !claimed {
			t.Fatalf("claim %s: %v %v", id, claimed, err)
		}
	}
	state := func(id string) *ClientOp {
		t.Helper()
		op, err := s.ClientOp(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	const late, forgotten, final = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2", "00000000-0000-4000-8000-0000000000a3"
	for _, id := range []string{late, forgotten, final} {
		begin(id)
	}
	// The executor of final finished it as unknown itself (its answer said delivery is unknown), with a result.
	if err := s.FinishClientOp(ctx, final, "unknown", json.RawMessage(`{"status":202,"body":"e30="}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverClientOps(ctx); err != nil { // the next slot starts
		t.Fatal(err)
	}
	if op := state(late); op.State != "unknown" {
		t.Fatalf("recovered: %+v", op)
	}

	// The slot switched away from gets its answer and writes it.
	result := json.RawMessage(`{"status":200,"body":"eyJvayI6dHJ1ZX0="}`)
	if err := s.FinishClientOp(ctx, late, "done", result); err != nil {
		t.Fatal(err)
	}
	if op := state(late); op.State != "done" || len(op.Result) == 0 {
		t.Fatalf("finished after recovery: %+v", op)
	}
	// Once finished, a second outcome is not written over it.
	if err := s.FinishClientOp(ctx, late, "failed", json.RawMessage(`{"status":409,"body":""}`)); err != nil {
		t.Fatal(err)
	}
	if op := state(late); op.State != "done" {
		t.Fatalf("finished twice: %+v", op)
	}

	// An answer that keeps no receipt lets the recovered one go, so the same op id runs again.
	if err := s.ForgetClientOp(ctx, forgotten); err != nil {
		t.Fatal(err)
	}
	if op := state(forgotten); op != nil {
		t.Fatalf("forgotten after recovery: %+v", op)
	}

	// A receipt its executor made unknown, with a result, is not the start's to hand back.
	if err := s.FinishClientOp(ctx, final, "done", result); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetClientOp(ctx, final); err != nil {
		t.Fatal(err)
	}
	if op := state(final); op == nil || op.State != "unknown" {
		t.Fatalf("an executor's own unknown changed: %+v", op)
	}
}

// TestConvergeClientOpFencedReadSidePredicate pins the read-side convergence contract: a stale pending snapshot
// must not seal a row a slot switch just recovered, and an unknown snapshot must name the exact recovered_at. The
// executor-only FinishClientOpFenced keeps its permissive recovered-unknown branch for real executors.
func TestConvergeClientOpFencedReadSidePredicate(t *testing.T) {
	s, _, _ := openClientOps(t)
	ctx := context.Background()
	timeoutResult := json.RawMessage(`{"status":504,"body":"e30="}`)

	begin := func(id string) *ClientOp {
		t.Helper()
		op, claimed, err := s.BeginClientOp(ctx, ClientOp{
			ID: id, Kind: "message", Target: json.RawMessage(`{}`), Digest: "d",
		})
		if err != nil || !claimed {
			t.Fatalf("begin %s: claimed=%v err=%v", id, claimed, err)
		}
		return op
	}
	load := func(id string) *ClientOp {
		t.Helper()
		op, err := s.ClientOp(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if op == nil {
			t.Fatalf("%s missing", id)
		}
		return op
	}

	const (
		pendingStale = "00000000-0000-4000-8000-0000000000b1"
		executor     = "00000000-0000-4000-8000-0000000000b2"
		recovered    = "00000000-0000-4000-8000-0000000000b3"
		freshPending = "00000000-0000-4000-8000-0000000000b4"
	)
	stalePending := begin(pendingStale)
	executorOp := begin(executor)
	recoveredOp := begin(recovered)

	// A new hub slot recovers every pending receipt.
	if err := s.RecoverClientOps(ctx); err != nil {
		t.Fatal(err)
	}

	// P2: the read side still holds the old pending snapshot. It must not match the recovered-unknown row.
	applied, err := s.ConvergeClientOpFenced(ctx, pendingStale, "unknown", timeoutResult,
		"pending", stalePending.UpdatedAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("pending snapshot sealed a newly recovered row")
	}
	if op := load(pendingStale); op.State != "unknown" || op.RecoveredAt == nil || len(op.Result) != 0 {
		t.Fatalf("recovered row changed by a stale pending convergence: %+v", op)
	}

	// The exact recovered marker from the read snapshot does converge it.
	marker := load(pendingStale).RecoveredAt
	applied, err = s.ConvergeClientOpFenced(ctx, pendingStale, "unknown", timeoutResult,
		"unknown", time.Time{}, marker)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("exact recovered marker did not converge")
	}
	if op := load(pendingStale); op.State != "unknown" || len(op.Result) == 0 || op.RecoveredAt != nil {
		t.Fatalf("converged row not sealed: %+v", op)
	}

	// A wrong recovered marker misses and leaves the recovery intact.
	wrong := recoveredOp.RecoveredAt
	if wrong == nil {
		wrong = load(recovered).RecoveredAt
	}
	future := wrong.Add(time.Hour)
	applied, err = s.ConvergeClientOpFenced(ctx, recovered, "unknown", timeoutResult,
		"unknown", time.Time{}, &future)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("a non-matching recovered marker converged the row")
	}
	if op := load(recovered); op.RecoveredAt == nil || !op.RecoveredAt.Equal(*wrong) || len(op.Result) != 0 {
		t.Fatalf("recovery marker overwritten by a wrong token: %+v", op)
	}

	// The executor fence keeps its state-only recovery branch and may seal with the old pending token.
	applied, err = s.FinishClientOpFenced(ctx, executor, "unknown", timeoutResult, executorOp.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("executor FinishClientOpFenced lost its recovered-unknown branch")
	}
	if op := load(executor); len(op.Result) == 0 || op.RecoveredAt != nil {
		t.Fatalf("executor fence did not finish the recovered row: %+v", op)
	}

	// A fresh pending row only converges on its own updated_at token.
	fresh := begin(freshPending)
	applied, err = s.ConvergeClientOpFenced(ctx, freshPending, "unknown", timeoutResult,
		"pending", fresh.UpdatedAt.Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("pending convergence matched a stale updated_at token")
	}
	if op := load(freshPending); op.State != "pending" || len(op.Result) != 0 {
		t.Fatalf("fresh pending row changed on a token mismatch: %+v", op)
	}
}

// SettleClientOps settles only the unknown receipts of the kinds it is given whose settle names that manager and ref,
// returns each with its to-do, and finds nothing left when told again (#25289).
func TestSettleClientOpsSettlesOnlyItsUnknownReceipts(t *testing.T) {
	s, _, _ := openClientOps(t)
	ctx := context.Background()
	const ref = "todo_a1@2026-12-07T09:00:00Z"
	settle := func(manager, ref string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"status": 200, "settle": map[string]string{"manager": manager, "ref": ref, "todo": "todo_a1"}})
		return b
	}
	for _, op := range []struct {
		id, kind, state string
		result          json.RawMessage
	}{
		{"00000000-0000-4000-8000-0000000025a1", "todo_answer", "unknown", settle("assistant", ref)}, // settles
		{"00000000-0000-4000-8000-0000000025a2", "todo_route", "unknown", settle("assistant", ref)},  // settles
		{"00000000-0000-4000-8000-0000000025a3", "todo_answer", "done", settle("assistant", ref)},    // settled already
		{"00000000-0000-4000-8000-0000000025a4", "todo_answer", "unknown", settle("another", ref)},   // another manager's
		{"00000000-0000-4000-8000-0000000025a5", "todo_answer", "unknown", settle("assistant", "todo_b2@2026-12-07T09:00:00Z")},
		{"00000000-0000-4000-8000-0000000025a6", "message", "unknown", settle("assistant", ref)}, // not a kind asked for
		{"00000000-0000-4000-8000-0000000025a7", "todo_answer", "unknown", json.RawMessage(`{"status":502}`)},
	} {
		if _, claimed, err := s.BeginClientOp(ctx, ClientOp{ID: op.id, Kind: op.kind, Target: json.RawMessage(`{}`), Digest: "d"}); err != nil || !claimed {
			t.Fatalf("claim %s: %v %v", op.id, claimed, err)
		}
		if err := s.FinishClientOp(ctx, op.id, op.state, op.result); err != nil {
			t.Fatal(err)
		}
	}
	kinds := []string{"todo_answer", "todo_route"}
	settled, err := s.SettleClientOps(ctx, kinds, "assistant", ref, "done")
	if err != nil || len(settled) != 2 {
		t.Fatalf("settled %+v, %v; want the two unknown receipts of assistant's ref", settled, err)
	}
	for _, op := range settled {
		if got, _ := s.ClientOp(ctx, op.ID); op.Todo != "todo_a1" || got == nil || got.State != "done" {
			t.Fatalf("settled %+v: %+v", op, got)
		}
	}
	for _, id := range []string{"00000000-0000-4000-8000-0000000025a4", "00000000-0000-4000-8000-0000000025a5", "00000000-0000-4000-8000-0000000025a6", "00000000-0000-4000-8000-0000000025a7"} {
		if got, _ := s.ClientOp(ctx, id); got == nil || got.State != "unknown" {
			t.Fatalf("%s changed: %+v", id, got)
		}
	}
	if again, err := s.SettleClientOps(ctx, kinds, "assistant", ref, "failed"); err != nil || len(again) != 0 {
		t.Fatalf("told again: %+v, %v", again, err)
	}
}

// #42570: what the hub's repeated conversation start relies on in the store. The claim's mark stays in the target
// through a restart; a receipt without a result is taken back by one retry only, and a retry that learnt nothing
// puts it back without a result, where the next retry can take it again; one with a result gets that result back.
func TestClientOpStartTakenBackAndRestored(t *testing.T) {
	s, _, exec := openClientOps(t)
	ctx := context.Background()
	const id = "00000000-0000-4000-8000-000000042570"
	target := json.RawMessage(`{"path":"/api/v1/assistant/conversations","query":"manager=assistant","start_dedup":true}`)
	if _, claimed, err := s.BeginClientOp(ctx, ClientOp{ID: id, Kind: "assistant_start", Target: target, Digest: "d"}); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	read := func() *ClientOp {
		t.Helper()
		op, err := s.ClientOp(ctx, id)
		if err != nil || op == nil {
			t.Fatalf("receipt: %+v, %v", op, err)
		}
		var mark struct {
			StartDedup bool `json:"start_dedup"`
			Path       string
		}
		if err := json.Unmarshal(op.Target, &mark); err != nil || !mark.StartDedup || mark.Path != "/api/v1/assistant/conversations" {
			t.Fatalf("stored target %s lost the claim's mark: %v", op.Target, err)
		}
		return op
	}
	reopen := func(want bool) {
		t.Helper()
		if taken, err := s.ReopenClientOp(ctx, id, "unknown"); err != nil || taken != want {
			t.Fatalf("take back: %v %v, want %v", taken, err, want)
		}
	}
	if err := s.RecoverClientOps(ctx); err != nil { // the hub restarts while the start runs
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt == nil {
		t.Fatalf("after the restart: %+v", op)
	}
	reopen(true)
	reopen(false) // a second retry at the same moment finds it taken
	if op := read(); op.State != "pending" || len(op.Result) != 0 || op.RecoveredAt != nil {
		t.Fatalf("taken back: %+v", op)
	}
	// The repeat was refused: no result goes back, and none is invented.
	if err := s.FinishClientOp(ctx, id, "unknown", nil); err != nil {
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt != nil {
		t.Fatalf("restored without a result: %+v", op)
	}
	var null bool
	if err := exec.QueryRow(ctx, `SELECT result IS NULL FROM client_ops WHERE id = $1`, id).Scan(&null); err != nil || !null {
		t.Fatalf("stored result is NULL = %v, %v", null, err)
	}
	// A doubtful answer on record is restored as it was read.
	reopen(true)
	doubt := json.RawMessage(`{"status":502,"body":"eyJkZWxpdmVyZWQiOiJ1bmtub3duIn0="}`)
	if err := s.FinishClientOp(ctx, id, "unknown", doubt); err != nil {
		t.Fatal(err)
	}
	kept := read()
	reopen(true)
	if err := s.FinishClientOp(ctx, id, "unknown", kept.Result); err != nil {
		t.Fatal(err)
	}
	if op := read(); op.State != "unknown" || string(op.Result) != string(kept.Result) {
		t.Fatalf("restored %s, was %s", op.Result, kept.Result)
	}
	// The manager's answer is final: nothing takes the receipt back after it.
	reopen(true)
	if err := s.FinishClientOp(ctx, id, "done", json.RawMessage(`{"status":200,"body":"e30="}`)); err != nil {
		t.Fatal(err)
	}
	reopen(false)
	if op := read(); op.State != "done" {
		t.Fatalf("after the final answer: %+v", op)
	}
}

func TestBeginClientOpAtomicAndNoOrphanOnCancel(t *testing.T) {
	s, _, _ := openClientOps(t, db.WithRolePool(db.PoolSend, 4))

	// Pre-canceled context must never insert an orphan pending row.
	const canceledID = "10000000-0000-0000-0000-000000000001"
	canceledCtx, cancel := context.WithCancel(db.Send(t.Context()))
	cancel()
	if _, _, err := s.BeginClientOp(canceledCtx, ClientOp{
		ID: canceledID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-cancel",
	}); err == nil {
		t.Fatal("BeginClientOp succeeded on canceled context")
	}
	stored, err := s.ClientOp(db.Send(t.Context()), canceledID)
	if err != nil {
		t.Fatalf("ClientOp after cancel: %v", err)
	}
	if stored != nil {
		t.Fatalf("canceled BeginClientOp left orphan row: %+v", stored)
	}

	// Concurrent 16-goroutine BeginClientOp race: strictly 1 claimer, every caller observes the row.
	const raceID = "10000000-0000-0000-0000-000000000002"
	const workers = 16
	start := make(chan struct{})
	var claimedCount atomic.Int32
	var errs atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			got, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
				ID: raceID, DeviceID: "dev-1", Kind: "message",
				Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-race",
			})
			if err != nil || got == nil || got.ID != raceID {
				errs.Add(1)
				return
			}
			if claimed {
				claimedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if errs.Load() != 0 {
		t.Fatalf("concurrent BeginClientOp errors = %d, want 0", errs.Load())
	}
	if got := claimedCount.Load(); got != 1 {
		t.Fatalf("concurrent BeginClientOp claimers = %d, want 1", got)
	}
}

func TestClaimOrphanClientOpPGClockAndFencingToken(t *testing.T) {
	s, d, exec := openClientOps(t, db.WithRolePool(db.PoolSend, 4))

	// 1. Fresh (<15s on PG server clock) pending row must NOT be stolen (protects active blue-green peer).
	const freshID = "20000000-0000-0000-0000-000000000001"
	freshOp, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: freshID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-fresh",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp fresh = (%+v, %v, %v)", freshOp, claimed, err)
	}
	if _, taken, err := s.ClaimOrphanClientOp(t.Context(), freshID, freshOp.UpdatedAt, 15*time.Second); err != nil || taken {
		t.Fatalf("ClaimOrphanClientOp fresh = (taken=%v, err=%v), want (false, nil)", taken, err)
	}

	// 2. Aged (>15s on PG server clock) orphan with no sent_messages: strictly 1 of 8 concurrent claimers wins
	// and receives a new server-assigned updated_at fencing token that blocks stale Finish/Forget.
	const agedID = "20000000-0000-0000-0000-000000000002"
	if _, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: agedID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-aged",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp aged: claimed=%v err=%v", claimed, err)
	}
	if _, err := exec.Exec(db.Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, agedID); err != nil {
		t.Fatal(err)
	}
	agedOp, err := s.ClientOp(db.Send(t.Context()), agedID)
	if err != nil || agedOp == nil {
		t.Fatalf("ClientOp aged: %+v, %v", agedOp, err)
	}
	staleFence := agedOp.UpdatedAt
	const workers = 8
	start := make(chan struct{})
	var winners atomic.Int32
	var mu sync.Mutex
	var winnerFence time.Time
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			nextFence, ok, err := s.ClaimOrphanClientOp(t.Context(), agedID, staleFence, 15*time.Second)
			if err != nil {
				t.Errorf("ClaimOrphanClientOp error: %v", err)
				return
			}
			if ok {
				winners.Add(1)
				mu.Lock()
				winnerFence = nextFence
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("aged orphan takeover winners = %d, want 1", got)
	}
	if winnerFence.IsZero() || winnerFence.Equal(staleFence) {
		t.Fatalf("winner fencing token = %v (stale=%v), want distinct non-zero PG timestamp", winnerFence, staleFence)
	}

	// Stale original executor holding staleFence cannot overwrite or delete the new owner's row.
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), agedID, "failed", json.RawMessage(`{"status":502}`), staleFence); err != nil || applied {
		t.Fatalf("stale FinishClientOpFenced = (%v, %v), want (false, nil)", applied, err)
	}
	if applied, err := s.ForgetClientOpFenced(db.Send(t.Context()), agedID, staleFence); err != nil || applied {
		t.Fatalf("stale ForgetClientOpFenced = (%v, %v), want (false, nil)", applied, err)
	}
	stillPending, err := s.ClientOp(db.Send(t.Context()), agedID)
	if err != nil || stillPending == nil || stillPending.State != "pending" {
		t.Fatalf("row after stale Finish/Forget = (%+v, %v), want state=pending intact", stillPending, err)
	}
	// New owner holding winnerFence commits cleanly.
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), agedID, "done", json.RawMessage(`{"status":200,"body":"e30K"}`), winnerFence); err != nil || !applied {
		t.Fatalf("winner FinishClientOpFenced = (%v, %v), want (true, nil)", applied, err)
	}

	// 3. ReopenClientOpFenced returns a fresh fencing token that gates subsequent FinishClientOpFenced.
	const reopenID = "20000000-0000-0000-0000-000000000004"
	opR, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: reopenID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-reopen",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp reopen: claimed=%v err=%v", claimed, err)
	}
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), reopenID, "failed", json.RawMessage(`{"status":409,"body":"e30K"}`), opR.UpdatedAt); err != nil || !applied {
		t.Fatalf("FinishClientOpFenced failed = (%v, %v)", applied, err)
	}
	reopenFence, taken, err := s.ReopenClientOpFenced(db.Send(t.Context()), reopenID, "failed")
	if err != nil || !taken || reopenFence.IsZero() {
		t.Fatalf("ReopenClientOpFenced = (%v, %v, %v), want non-zero fence and taken=true", reopenFence, taken, err)
	}
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), reopenID, "done", json.RawMessage(`{"status":200}`), opR.UpdatedAt); err != nil || applied {
		t.Fatalf("old fence after reopen = (%v, %v), want (false, nil)", applied, err)
	}
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), reopenID, "done", json.RawMessage(`{"status":200}`), reopenFence); err != nil || !applied {
		t.Fatalf("reopen fence finish = (%v, %v), want (true, nil)", applied, err)
	}

	// 4. Blue-green RecoverClientOps compatibility: original executor may still finish a recovered unknown row.
	const recID = "20000000-0000-0000-0000-000000000005"
	opRec, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: recID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-rec",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp rec: claimed=%v err=%v", claimed, err)
	}
	if err := s.RecoverClientOps(t.Context()); err != nil {
		t.Fatalf("RecoverClientOps: %v", err)
	}
	if applied, err := s.FinishClientOpFenced(db.Send(t.Context()), recID, "done", json.RawMessage(`{"status":200}`), opRec.UpdatedAt); err != nil || !applied {
		t.Fatalf("FinishClientOpFenced after RecoverClientOps = (%v, %v), want (true, nil)", applied, err)
	}

	// 5. Aged (>15s) row that already has a sent_messages record must NEVER be taken over.
	const sentID = "20000000-0000-0000-0000-000000000003"
	if _, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: sentID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-sent",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp sent: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.ClaimSend(db.Send(t.Context()), sentID, "box-1", "asst-1"); err != nil {
		t.Fatalf("ClaimSend: %v", err)
	}
	if _, err := exec.Exec(db.Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, sentID); err != nil {
		t.Fatal(err)
	}
	sentOp, err := s.ClientOp(db.Send(t.Context()), sentID)
	if err != nil || sentOp == nil {
		t.Fatalf("ClientOp sent: %+v, %v", sentOp, err)
	}
	if _, taken, err := s.ClaimOrphanClientOp(t.Context(), sentID, sentOp.UpdatedAt, 15*time.Second); err != nil || taken {
		t.Fatalf("ClaimOrphanClientOp with sent_messages = (taken=%v, err=%v), want (false, nil)", taken, err)
	}

	// 6. ReclaimClientOp reclaims only an unknown receipt.
	const reclaimID = "20000000-0000-0000-0000-000000000006"
	if _, claimed, err := s.BeginClientOp(db.Send(t.Context()), ClientOp{
		ID: reclaimID, DeviceID: "dev-1", Kind: "recording_followup",
		Target: json.RawMessage(`{"path":"/followup"}`), Digest: "digest-reclaim",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp reclaim: claimed=%v err=%v", claimed, err)
	}
	if taken, err := s.ReclaimClientOp(t.Context(), reclaimID); err != nil || taken {
		t.Fatalf("ReclaimClientOp pending = (%v, %v), want (false, nil)", taken, err)
	}
	if err := s.RecoverClientOps(t.Context()); err != nil {
		t.Fatal(err)
	}
	if taken, err := s.ReclaimClientOp(t.Context(), reclaimID); err != nil || !taken {
		t.Fatalf("ReclaimClientOp unknown = (%v, %v), want (true, nil)", taken, err)
	}
	if taken, err := s.ReclaimClientOp(t.Context(), reclaimID); err != nil || taken {
		t.Fatalf("ReclaimClientOp second = (%v, %v), want (false, nil)", taken, err)
	}
}

func TestCleanupClientOpsCleansStartEchoesOnlyOnHubSet(t *testing.T) {
	s, d, exec := openClientOps(t)
	ctx := t.Context()
	now := time.Now().UTC().Add(-time.Minute)
	makeEcho := func(session string) json.RawMessage {
		b, err := json.Marshal(map[string]any{
			"session_start": true, "session_id": session, "client_msg_id": "id",
			"sent_at": now, "after_seq": 0, "text": "inspect report", "line": "line-" + session,
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := d.RecordEcho(ctx, "id", "a", makeEcho("s")); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordEcho(ctx, "id", "a", makeEcho("second")); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.Exec(ctx, `UPDATE session_start_echoes SET created_at = now() - interval '2 days' WHERE session_id = 'second'`); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupClientOps(ctx, now.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := exec.QueryRow(ctx, `SELECT count(*) FROM session_start_echoes`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("session_start_echoes count after HubSet cleanup = %d, err = %v; want 1", count, err)
	}
}

func TestPoolSendIsolatedUnder100PctSaturatedBackgroundAndPrimary(t *testing.T) {
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(
		t.Context(),
		rawURL,
		db.HubSet,
		db.WithMaxConns(2),
		db.WithRolePool(db.PoolBackground, 2),
		db.WithRolePool(db.PoolControl, 1),
		db.WithRolePool(db.PoolSend, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewFromDB(d)
	exec := db.NewExecutor(d)
	if _, err := exec.Exec(db.Send(t.Context()), `TRUNCATE client_ops, sent_messages`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = exec.Exec(db.Send(context.Background()), `TRUNCATE client_ops, sent_messages`)
	})

	// Hold every non-send connection using open transactions until the send assertions complete.
	satCtx, cancelSat := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelSat()
	release := make(chan struct{})
	defer close(release)
	var held sync.WaitGroup
	var satWG sync.WaitGroup
	hold := func(ctx context.Context) {
		held.Add(1)
		satWG.Add(1)
		go func() {
			defer satWG.Done()
			_ = exec.TransactionContext(ctx, func(_ context.Context, _ pgx.Tx) error {
				held.Done()
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			})
		}()
	}
	for _, ctx := range []context.Context{satCtx, satCtx, db.Background(satCtx), db.Background(satCtx), db.Control(satCtx)} {
		hold(ctx)
	}
	held.Wait()
	defer satWG.Wait()

	// Confirm non-send foreground pool is genuinely blocked right now.
	probeCtx, probeCancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	var one int
	probeErr := exec.QueryRow(probeCtx, `SELECT 1`).Scan(&one)
	probeCancel()
	if probeErr == nil {
		t.Fatal("expected PoolPrimary to be saturated")
	}

	// Run 10 consecutive full send-path DB transactions on PoolSend; every one must finish well under 3s.
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("30000000-0000-0000-0000-%012d", i)
		start := time.Now()
		sendCtx := db.Send(t.Context())
		op, claimed, err := s.BeginClientOp(sendCtx, ClientOp{
			ID: id, DeviceID: "dev-1", Kind: "message",
			Target: json.RawMessage(`{"path":"/send"}`), Digest: fmt.Sprintf("d-%d", i),
		})
		if err != nil || !claimed || op == nil {
			t.Fatalf("send #%d BeginClientOp failed: op=%+v claimed=%v err=%v", i, op, claimed, err)
		}
		if st, err := d.ClaimSend(sendCtx, id, "box-1", "asst-1"); err != nil || st != "" {
			t.Fatalf("send #%d ClaimSend = (%q, %v)", i, st, err)
		}
		if err := d.SettleSend(sendCtx, id, "delivered"); err != nil {
			t.Fatalf("send #%d SettleSend: %v", i, err)
		}
		if err := s.FinishClientOp(sendCtx, id, "done", json.RawMessage(`{"status":200,"body":"e30K"}`)); err != nil {
			t.Fatalf("send #%d FinishClientOp: %v", i, err)
		}
		elapsed := time.Since(start)
		t.Logf("PoolSend isolated tx #%d completed in %s", i, elapsed)
		if elapsed >= 3*time.Second {
			t.Fatalf("send #%d took %s (>= 3s) under saturated non-send pools", i, elapsed)
		}
	}
}
