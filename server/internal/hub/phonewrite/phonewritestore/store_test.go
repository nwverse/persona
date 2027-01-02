package phonewritestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openPhoneWriteQueue(t *testing.T) (*Store, db.SQLHandle) {
	t.Helper()
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), rawURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	exec := db.NewExecutor(d)
	clear := func() {
		if _, err := exec.Exec(context.Background(), `TRUNCATE phone_write_queue`); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	return NewFromDB(d), exec
}

type phoneWriteStoreProvider struct{ s *Store }

func (p phoneWriteStoreProvider) PhoneWriteStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type nestedEmbeddedDBWrapper struct {
	*embeddedDBWrapper
}

type customPhoneWriteFinder struct {
	called bool
}

func (c *customPhoneWriteFinder) FindQueuedPhoneWrite(context.Context, string, json.RawMessage) (*PhoneWrite, error) {
	c.called = true
	return &PhoneWrite{ID: "custom-1", Tool: "phone_reminders_create", State: "queued"}, nil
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
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := s.PhoneWriteStoreHandle(); got != s {
		t.Fatalf("PhoneWriteStoreHandle() = %p, want %p", got, s)
	}
	if got := StoreOf(phoneWriteStoreProvider{s: s}); got != s {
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
	type finder interface {
		FindQueuedPhoneWrite(context.Context, string, json.RawMessage) (*PhoneWrite, error)
	}
	if _, ok := Resolve[finder](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[finder]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[finder]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[finder]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[finder]((*customPhoneWriteFinder)(nil)); ok {
		t.Fatal("Resolve((*customPhoneWriteFinder)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[finder]((*embeddedDBWrapper)(nil)); ok {
		t.Fatal("Resolve((*embeddedDBWrapper)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[finder](&embeddedDBWrapper{}); ok {
		t.Fatal("Resolve(&embeddedDBWrapper{DB: nil}) succeeded, want false")
	}
	if _, ok := Resolve[finder]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	// Custom fake is returned directly without wrapping.
	custom := &customPhoneWriteFinder{}
	gotCustom, ok := Resolve[finder](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if row, err := gotCustom.FindQueuedPhoneWrite(context.Background(), "phone_reminders_create", json.RawMessage(`{}`)); err != nil || !custom.called || row == nil || row.ID != "custom-1" {
		t.Fatalf("custom finder = (%+v, %v, called=%v)", row, err, custom.called)
	}

	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[finder](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.FindQueuedPhoneWrite(context.Background(), "phone_reminders_create", json.RawMessage(`{}`)); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB err = %v, want db.ErrNilExecutor", err)
	}

	// Embedded *db.DB wrapper (both direct and nested) adapts through StoreOf.
	for name, raw := range map[string]any{
		"ptr":    &embeddedDBWrapper{DB: &db.DB{}},
		"value":  embeddedDBWrapper{DB: &db.DB{}},
		"nested": &nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}},
	} {
		gotWrapped, ok := Resolve[finder](raw)
		if !ok || gotWrapped == nil {
			t.Fatalf("Resolve(%s) = (%v, %v), want adapted *Store", name, gotWrapped, ok)
		}
		if _, err := gotWrapped.FindQueuedPhoneWrite(context.Background(), "phone_reminders_create", json.RawMessage(`{}`)); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("adapted %s err = %v, want db.ErrNilExecutor", name, err)
		}
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	validArgs := json.RawMessage(`{"title":"test"}`)
	validResult := json.RawMessage(`{"content":[]}`)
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
			if _, err := s.FindQueuedPhoneWrite(ctx, "phone_reminders_create", validArgs); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("FindQueuedPhoneWrite err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.EnqueuePhoneWrite(ctx, "pw_1", "phone_reminders_create", validArgs); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("EnqueuePhoneWrite err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.PhoneWrites(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PhoneWrites err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.QueuedPhoneWrites(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("QueuedPhoneWrites err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ClaimPhoneWrite(ctx, "pw_1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ClaimPhoneWrite err = %v, want ErrNilExecutor", err)
			}
			if err := s.FinishPhoneWrite(ctx, "pw_1", "succeeded", validResult); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("FinishPhoneWrite err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.CancelPhoneWrite(ctx, "pw_1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("CancelPhoneWrite err = %v, want ErrNilExecutor", err)
			}
			if err := s.RecoverPhoneWrites(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RecoverPhoneWrites err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestPhoneWriteQueuePersistence(t *testing.T) {
	s, _ := openPhoneWriteQueue(t)
	ctx := context.Background()
	for _, id := range []string{"first", "second", "third"} {
		if _, err := s.EnqueuePhoneWrite(ctx, id, "phone_reminders_create", json.RawMessage(fmt.Sprintf(`{"title":%q}`, id))); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.ClaimPhoneWrite(ctx, "first")
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if write, err := s.CancelPhoneWrite(ctx, "third"); err != nil || write.State != "cancelled" {
		t.Fatalf("cancel: %+v %v", write, err)
	}
	// A fresh pool represents hub restart without restarting the database server.
	otherDB, err := db.Open(ctx, os.Getenv(dbtest.Env), db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer otherDB.Close()
	other := NewFromDB(otherDB)
	if err := other.RecoverPhoneWrites(ctx); err != nil {
		t.Fatal(err)
	}
	writes, err := other.PhoneWrites(ctx)
	if err != nil || len(writes) != 3 {
		t.Fatalf("restored: %+v %v", writes, err)
	}
	for i, want := range []struct{ id, state string }{{"first", "uncertain"}, {"second", "queued"}, {"third", "cancelled"}} {
		got := writes[i]
		if got.ID != want.id || got.State != want.state || got.Tool != "phone_reminders_create" || got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
			t.Errorf("receipt %d: %+v, want %+v", i, got, want)
		}
	}
	if claimed, err := other.ClaimPhoneWrite(ctx, "first"); err != nil || claimed {
		t.Fatalf("uncertain write was reclaimed: %v %v", claimed, err)
	}
	if err := s.FinishPhoneWrite(ctx, "first", "succeeded", json.RawMessage(`{"content":[]}`)); err != nil {
		t.Fatal(err)
	}
	writes, err = other.PhoneWrites(ctx)
	if err != nil || writes[0].State != "uncertain" {
		t.Fatalf("late result replaced uncertainty: %+v %v", writes, err)
	}
}

func TestPhoneWriteQueueDeduplicatesConcurrentJSON(t *testing.T) {
	s, _ := openPhoneWriteQueue(t)
	ctx := context.Background()
	otherDB, err := db.Open(ctx, os.Getenv(dbtest.Env), db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer otherDB.Close()
	other := NewFromDB(otherDB)
	var wg sync.WaitGroup
	ids := make(chan string, 24)
	for i := range 24 {
		wg.Go(func() {
			pool, args := s, json.RawMessage(`{"value":1,"nested":{"a":true,"b":[2,3]}}`)
			if i%2 == 1 {
				pool, args = other, json.RawMessage(` { "nested": {"b":[2.0,3e0], "a":true}, "value":1.0 } `)
			}
			write, err := pool.EnqueuePhoneWrite(ctx, fmt.Sprintf("request-%d", i), "phone_health_write_sample", args)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- write.ID
		})
	}
	wg.Wait()
	close(ids)
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatalf("duplicates got different IDs: %s and %s", first, id)
		}
	}
	writes, err := s.PhoneWrites(ctx)
	if err != nil || len(writes) != 1 {
		t.Fatalf("deduplicated receipts: %+v %v", writes, err)
	}
	if write, err := other.FindQueuedPhoneWrite(ctx, "phone_health_write_sample", json.RawMessage(`{"nested":{"b":[2.0,3e0],"a":true},"value":1.00}`)); err != nil || write == nil || write.ID != first {
		t.Fatalf("lookup equivalent arguments: %+v %v", write, err)
	}
	for i, args := range []string{`{"value":9007199254740992}`, `{"value":9007199254740993}`} {
		if _, err := s.EnqueuePhoneWrite(ctx, fmt.Sprintf("precise-%d", i), "phone_health_write_sample", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.EnqueuePhoneWrite(ctx, "other-tool", "phone_reminders_create", writes[0].Args); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimPhoneWrite(ctx, first); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if write, err := other.FindQueuedPhoneWrite(ctx, writes[0].Tool, writes[0].Args); err != nil || write != nil {
		t.Fatalf("lookup included delivering write: %+v %v", write, err)
	}
	if write, err := s.EnqueuePhoneWrite(ctx, "new-attempt", writes[0].Tool, writes[0].Args); err != nil || write.ID != "new-attempt" {
		t.Fatalf("delivering write must not deduplicate a new request: %+v %v", write, err)
	}
	writes, err = s.PhoneWrites(ctx)
	if err != nil || len(writes) != 5 {
		t.Fatalf("distinct receipts: %+v %v", writes, err)
	}
}

func TestPhoneWriteQueueTransitions(t *testing.T) {
	for _, state := range []string{"succeeded", "declined", "uncertain", "failed"} {
		t.Run(state, func(t *testing.T) {
			s, _ := openPhoneWriteQueue(t)
			ctx := context.Background()
			write, err := s.EnqueuePhoneWrite(ctx, "receipt", "phone_reminders_create", json.RawMessage(`{"title":"Example"}`))
			if err != nil {
				t.Fatal(err)
			}
			result := json.RawMessage(`{"content":[{"type":"text","text":"Example result"}]}`)
			if err := s.FinishPhoneWrite(ctx, write.ID, state, result); err != nil {
				t.Fatal(err)
			}
			if claimed, err := s.ClaimPhoneWrite(ctx, write.ID); err != nil || !claimed {
				t.Fatalf("finish changed queued write: %v %v", claimed, err)
			}
			if claimed, err := s.ClaimPhoneWrite(ctx, write.ID); err != nil || claimed {
				t.Fatalf("second claim: %v %v", claimed, err)
			}
			if write, err := s.CancelPhoneWrite(ctx, write.ID); err != nil || write.State != "delivering" {
				t.Fatalf("cancel delivering: %+v %v", write, err)
			}
			if err := s.FinishPhoneWrite(ctx, write.ID, state, result); err != nil {
				t.Fatal(err)
			}
			writes, err := s.PhoneWrites(ctx)
			if err != nil || len(writes) != 1 || writes[0].State != state || !strings.Contains(string(writes[0].Result), "Example result") {
				t.Fatalf("finished receipt: %+v %v", writes, err)
			}
			if got, err := s.CancelPhoneWrite(ctx, write.ID); err != nil || got.State != state {
				t.Fatalf("cancel terminal: %+v %v", got, err)
			}
		})
	}
	t.Run("cancel races claim", func(t *testing.T) {
		s, _ := openPhoneWriteQueue(t)
		ctx := context.Background()
		for i := range 20 {
			id := fmt.Sprintf("race-%d", i)
			if _, err := s.EnqueuePhoneWrite(ctx, id, "phone_reminders_create", json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			start, claim := make(chan struct{}), make(chan bool, 1)
			go func() {
				<-start
				claimed, err := s.ClaimPhoneWrite(ctx, id)
				if err != nil {
					t.Error(err)
				}
				claim <- claimed
			}()
			close(start)
			write, err := s.CancelPhoneWrite(ctx, id)
			claimed := <-claim
			if err != nil || write == nil {
				t.Fatalf("cancel: %+v %v", write, err)
			}
			if (claimed && write.State != "delivering") || (!claimed && write.State != "cancelled") {
				t.Fatalf("claim and cancel disagree: claimed=%v receipt=%+v", claimed, write)
			}
		}
		if write, err := s.CancelPhoneWrite(ctx, "missing"); err != nil || write != nil {
			t.Fatalf("missing receipt: %+v %v", write, err)
		}
	})
}

func TestPhoneWriteQueueBoundsAndRetention(t *testing.T) {
	s, exec := openPhoneWriteQueue(t)
	ctx := context.Background()
	for i := range PhoneWritePendingLimit {
		if _, err := s.EnqueuePhoneWrite(ctx, fmt.Sprintf("pending-%d", i), "phone_reminders_create", json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.EnqueuePhoneWrite(ctx, "overflow", "phone_reminders_create", json.RawMessage(`{"n":100}`)); !errors.Is(err, ErrPhoneWriteQueueFull) {
		t.Fatalf("overflow: %v", err)
	}
	if write, err := s.EnqueuePhoneWrite(ctx, "duplicate", "phone_reminders_create", json.RawMessage(`{"n":1.0}`)); err != nil || write.ID != "pending-1" {
		t.Fatalf("deduplication at limit: %+v %v", write, err)
	}
	if _, err := s.CancelPhoneWrite(ctx, "pending-0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueuePhoneWrite(ctx, "replacement", "phone_reminders_create", json.RawMessage(`{"n":100}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.Exec(ctx, `UPDATE phone_write_queue SET updated_at = now() - interval '31 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.Exec(ctx, `INSERT INTO phone_write_queue (id, tool, args, state, updated_at)
		SELECT 'history-' || n, 'phone_reminders_create', '{}', 'succeeded', now() - n * interval '1 second'
		FROM generate_series(1, $1::int) n`, PhoneWriteHistoryLimit+5); err != nil {
		t.Fatal(err)
	}
	// Reads expose retained receipts without pruning; the next admission cleans old and excess history.
	if writes, err := s.PhoneWrites(ctx); err != nil || len(writes) != PhoneWritePendingLimit+PhoneWriteHistoryLimit+6 {
		t.Fatalf("read changed history: size=%d err=%v", len(writes), err)
	}
	if _, err := s.EnqueuePhoneWrite(ctx, "duplicate-after-history", "phone_reminders_create", json.RawMessage(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	writes, err := s.PhoneWrites(ctx)
	if err != nil || len(writes) != PhoneWritePendingLimit+PhoneWriteHistoryLimit {
		t.Fatalf("retention size=%d err=%v", len(writes), err)
	}
	for _, write := range writes {
		if write.ID == "pending-0" || write.ID == fmt.Sprintf("history-%d", PhoneWriteHistoryLimit+1) {
			t.Fatalf("old terminal receipt survived: %+v", write)
		}
	}
	if writes[0].ID != "pending-1" || writes[0].State != "queued" {
		t.Fatalf("old pending receipt disappeared: %+v", writes[0])
	}
}

func TestPhoneWriteQueueReadsDoNotLockOrDelete(t *testing.T) {
	s, exec := openPhoneWriteQueue(t)
	ctx := context.Background()
	for _, id := range []string{"first", "second", "third"} {
		if _, err := s.EnqueuePhoneWrite(ctx, id, "phone_reminders_create", json.RawMessage(fmt.Sprintf(`{"title":%q}`, id))); err != nil {
			t.Fatal(err)
		}
	}
	if claimed, err := s.ClaimPhoneWrite(ctx, "third"); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if _, err := exec.Exec(ctx, `INSERT INTO phone_write_queue (id, tool, args, state, updated_at)
		VALUES ('expired', 'phone_reminders_create', '{}', 'succeeded', now() - interval '31 days')`); err != nil {
		t.Fatal(err)
	}
	// Hold the advisory lock and SHARE table lock on a separate connection so reads on s run concurrently.
	lockConn, err := pgx.Connect(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close(ctx)
	tx, err := lockConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('phone_write_queue', 0))`); err != nil {
		t.Fatal(err)
	}
	// SHARE permits ordinary reads but blocks DELETE/UPDATE on another connection.
	if _, err := tx.Exec(ctx, `LOCK TABLE phone_write_queue IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	writes, err := s.PhoneWrites(readCtx)
	if err != nil || len(writes) != 4 || writes[3].ID != "expired" {
		t.Fatalf("receipt read blocked or pruned: %+v %v", writes, err)
	}
	queued, err := s.QueuedPhoneWrites(readCtx)
	if err != nil || len(queued) != 2 || queued[0].ID != "first" || queued[1].ID != "second" {
		t.Fatalf("queued read blocked or included other states: %+v %v", queued, err)
	}
	if write, err := s.FindQueuedPhoneWrite(readCtx, "phone_reminders_create", json.RawMessage(`{"title":"first"}`)); err != nil || write == nil || write.ID != "first" {
		t.Fatalf("deduplication read blocked: %+v %v", write, err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM phone_write_queue WHERE id = 'expired'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("receipt read deleted expired history: count=%d err=%v", count, err)
	}
}

func TestQueuedPhoneWritesBoundedAndIndexed(t *testing.T) {
	s, exec := openPhoneWriteQueue(t)
	ctx := context.Background()
	if _, err := exec.Exec(ctx, `INSERT INTO phone_write_queue (id, tool, args, state)
		SELECT 'history-' || n, 'phone_reminders_create', '{}', 'succeeded'
		FROM generate_series(1, $1::int) n`, PhoneWriteHistoryLimit); err != nil {
		t.Fatal(err)
	}
	if writes, err := s.QueuedPhoneWrites(ctx); err != nil || len(writes) != 0 {
		t.Fatalf("idle delivery read returned history: %+v %v", writes, err)
	}
	// An overfull fixture checks the query's defensive bound independently of admission's limit.
	if _, err := exec.Exec(ctx, `INSERT INTO phone_write_queue (id, tool, args)
		SELECT 'queued-' || n, 'phone_reminders_create', '{}' FROM generate_series(1, $1::int) n`, PhoneWritePendingLimit+5); err != nil {
		t.Fatal(err)
	}
	writes, err := s.QueuedPhoneWrites(ctx)
	if err != nil || len(writes) != PhoneWritePendingLimit {
		t.Fatalf("pending batch size=%d err=%v", len(writes), err)
	}
	for i, write := range writes {
		if write.ID != fmt.Sprintf("queued-%d", i+1) || write.State != "queued" {
			t.Fatalf("pending order at %d: %+v", i, write)
		}
	}
	err = exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN `+queuedPhoneWritesSQL, PhoneWritePendingLimit)
		if err != nil {
			return err
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			plan = append(plan, line)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !strings.Contains(strings.Join(plan, "\n"), "phone_write_queue_pending") {
			t.Fatalf("queued query cannot use the pending index:\n%s", strings.Join(plan, "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPhoneWriteQueueCompletionCleansDeferredHistory(t *testing.T) {
	s, exec := openPhoneWriteQueue(t)
	ctx := context.Background()
	for _, id := range []string{"cancel", "recover", "finish"} {
		if _, err := s.EnqueuePhoneWrite(ctx, id, "phone_reminders_create", json.RawMessage(fmt.Sprintf(`{"title":%q}`, id))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := exec.Exec(ctx, `INSERT INTO phone_write_queue (id, tool, args, state, updated_at)
		VALUES ('expired', 'phone_reminders_create', '{}', 'succeeded', now() - interval '31 days')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelPhoneWrite(ctx, "cancel"); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimPhoneWrite(ctx, "recover"); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := s.RecoverPhoneWrites(ctx); err != nil {
		t.Fatal(err)
	}
	if writes, err := s.PhoneWrites(ctx); err != nil || len(writes) != 4 {
		t.Fatalf("cancellation or recovery pruned history: %+v %v", writes, err)
	}
	if claimed, err := s.ClaimPhoneWrite(ctx, "finish"); err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := s.FinishPhoneWrite(ctx, "finish", "succeeded", json.RawMessage(`{"content":[]}`)); err != nil {
		t.Fatal(err)
	}
	if writes, err := s.PhoneWrites(ctx); err != nil || len(writes) != 3 {
		t.Fatalf("completion did not prune history: %+v %v", writes, err)
	}
}

func TestPhoneWriteQueueRejectsInvalidInput(t *testing.T) {
	s, _ := openPhoneWriteQueue(t)
	ctx := context.Background()
	for _, args := range []string{"null", "[]", "true", "{", `{"value":"` + strings.Repeat("x", PhoneWriteArgsLimit) + `"}`} {
		if _, err := s.EnqueuePhoneWrite(ctx, "invalid", "phone_reminders_create", json.RawMessage(args)); err == nil {
			t.Fatalf("accepted invalid arguments (length %d)", len(args))
		}
		if _, err := s.FindQueuedPhoneWrite(ctx, "phone_reminders_create", json.RawMessage(args)); err == nil {
			t.Fatalf("lookup accepted invalid arguments (length %d)", len(args))
		}
	}
	if err := s.FinishPhoneWrite(ctx, "missing", "queued", nil); err == nil {
		t.Fatal("accepted nonterminal finish state")
	}
	if err := s.FinishPhoneWrite(ctx, "missing", "succeeded", json.RawMessage(`"`+strings.Repeat("x", PhoneWriteResultLimit)+`"`)); err == nil {
		t.Fatal("accepted oversized result")
	}
}
