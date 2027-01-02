package lockteststore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openDBAndStore(t testing.TB) (*db.DB, *Store) {
	t.Helper()
	rawURL := os.Getenv(dbtest.Env)
	if rawURL == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), rawURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := db.NewExecutor(d)
	if _, err := h.Exec(t.Context(), `TRUNCATE lock_tests, device_sessions CASCADE`); err != nil {
		t.Fatal(err)
	}
	return d, NewFromDB(d)
}

type lockTestStoreProvider struct{ s *Store }

func (p lockTestStoreProvider) LockTestStoreHandle() *Store { return p.s }

type customLockTestReader struct {
	called bool
}

func (c *customLockTestReader) LockTest(_ context.Context, deviceID, testID string) (*LockTest, error) {
	c.called = true
	return &LockTest{TestID: testID, DeviceID: deviceID, Status: "scheduled"}, nil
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
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := StoreOf(lockTestStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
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
		LockTest(context.Context, string, string) (*LockTest, error)
	}
	if _, ok := Resolve[reader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*Store)(nil)); ok {
		// Typed-nil *Store matches reader directly via type assertion; fail-closed check below verifies ErrNilExecutor.
		gotNil, _ := Resolve[reader]((*Store)(nil))
		if _, err := gotNil.LockTest(context.Background(), "dev", "lt_1"); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("Resolve((*Store)(nil)).LockTest err = %v, want db.ErrNilExecutor", err)
		}
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	// Custom fake is returned directly without wrapping.
	custom := &customLockTestReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.LockTest(context.Background(), "dev", "lt_1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB LockTest err = %v, want db.ErrNilExecutor", err)
	}
	// db.SQLHandle adapts through StoreOf too.
	gotHandle, ok := Resolve[reader](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.LockTest(context.Background(), "dev", "lt_1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle LockTest err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	shown := true

	var nilStore *Store
	cases := []struct {
		name  string
		store *Store
	}{
		{name: "nil store", store: nilStore},
		{name: "zero store", store: &Store{}},
		{name: "nil executor", store: New(nil)},
		{name: "nil db", store: NewFromDB(nil)},
		{name: "detached db", store: NewFromDB(&db.DB{})},
		{name: "zero SQLHandle", store: New(db.SQLHandle{})},
		{name: "nil *SQLHandle", store: New((*db.SQLHandle)(nil))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(op string, err error) {
				t.Helper()
				if !errors.Is(err, db.ErrNilExecutor) {
					t.Errorf("%s: got err=%v, want db.ErrNilExecutor", op, err)
				}
			}
			check("CreateLockTest", tc.store.CreateLockTest(ctx, LockTest{
				TestID: "lt_1", DeviceID: "dev", CreatedAt: now, DueAt: now.Add(time.Minute),
			}))
			_, err := tc.store.LockTest(ctx, "dev", "lt_1")
			check("LockTest", err)
			_, err = tc.store.DueLockTests(ctx, now)
			check("DueLockTests", err)
			_, err = tc.store.NextLockTestDue(ctx)
			check("NextLockTestDue", err)
			_, err = tc.store.AttemptLockTest(ctx, "lt_1", 0, now)
			check("AttemptLockTest", err)
			_, err = tc.store.ReceiveLockTest(ctx, "dev", "lt_1", &shown, now)
			check("ReceiveLockTest", err)
			check("RecoverLockTests", tc.store.RecoverLockTests(ctx, now))
			check("PruneLockTests", tc.store.PruneLockTests(ctx, now))
		})
	}
}

func TestLockTestJSONShape(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	base := LockTest{
		TestID:    "lt_shape",
		DeviceID:  "dev_1",
		CreatedAt: now,
		DueAt:     now.Add(30 * time.Second),
		Status:    "scheduled",
	}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"test_id", "device_id", "created_at", "due_at", "status"} {
		if _, ok := m[required]; !ok {
			t.Fatalf("missing required JSON key %q in %s", required, raw)
		}
	}
	for _, omitted := range []string{"device_session_id", "sent_at", "received_at", "notification_shown"} {
		if _, ok := m[omitted]; ok {
			t.Fatalf("expected optional JSON key %q to be omitted in %s", omitted, raw)
		}
	}
}

func TestLockTestNextDue(t *testing.T) {
	_, s := openDBAndStore(t)
	ctx := context.Background()
	if next, err := s.NextLockTestDue(ctx); err != nil || next != nil {
		t.Fatalf("empty table: %v, %v", next, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i, due := range []time.Time{now.Add(time.Hour), now.Add(time.Minute), now.Add(-time.Minute)} {
		test := LockTest{TestID: "lt_next_" + string(rune('a'+i)), DeviceID: "dev", CreatedAt: now.Add(-time.Hour), DueAt: due}
		if err := s.CreateLockTest(ctx, test); err != nil {
			t.Fatal(err)
		}
	}
	// The overdue test is no longer scheduled once it has been attempted.
	if ok, err := s.AttemptLockTest(ctx, "lt_next_c", 0, now); err != nil || !ok {
		t.Fatalf("attempt: %v, %v", ok, err)
	}
	if next, err := s.NextLockTestDue(ctx); err != nil || next == nil || !next.Equal(now.Add(time.Minute)) {
		t.Fatalf("next = %v, %v; want %v", next, err, now.Add(time.Minute))
	}
}
