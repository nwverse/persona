package truststore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openDB(t *testing.T) (*db.DB, *Store) {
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
		if _, err := exec.Exec(context.Background(), `TRUNCATE machine_trust, device_tokens, pair_tokens, devices, phone_tools RESTART IDENTITY`); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	return d, NewFromDB(d)
}

type trustStoreProvider struct{ s *Store }

func (p trustStoreProvider) TrustStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type nestedEmbeddedDBWrapper struct {
	*embeddedDBWrapper
}

type dbOverrideLikeWrapper struct {
	*db.DB
	over any
}

type cyclicEmbeddedWrapper struct {
	*cyclicEmbeddedWrapper
}

type customLinkInUseChecker struct {
	called bool
}

func (c *customLinkInUseChecker) MachineLinkInUse(_ context.Context, machine string) (bool, error) {
	c.called = true
	return machine == "busy", nil
}

type fakeExecutor struct{}

func (*fakeExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (*fakeExecutor) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (*fakeExecutor) QueryRow(context.Context, string, ...any) pgx.Row        { return nil }
func (*fakeExecutor) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults  { return nil }
func (*fakeExecutor) Transaction(context.Context, func(pgx.Tx) error) error   { return nil }
func (*fakeExecutor) ReadSnapshot(context.Context, func(pgx.Tx) error) error  { return nil }
func (*fakeExecutor) TransactionContext(context.Context, func(context.Context, pgx.Tx) error) error {
	return nil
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
	var nilExec *fakeExecutor
	if got := StoreOf(nilExec); got != nil {
		t.Fatalf("StoreOf((*fakeExecutor)(nil)) = %v, want nil", got)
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
	if got := StoreOf(dbOverrideLikeWrapper{over: struct{}{}}); got != nil {
		t.Fatalf("StoreOf(dbOverrideLikeWrapper{DB: nil}) = %v, want nil", got)
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if got := StoreOf(cyclic); got != nil {
		t.Fatalf("StoreOf(cyclicEmbeddedWrapper) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := s.TrustStoreHandle(); got != s {
		t.Fatalf("TrustStoreHandle() = %p, want %p", got, s)
	}
	if got := StoreOf(trustStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&fakeExecutor{}); got == nil {
		t.Fatal("StoreOf(&fakeExecutor{}) = nil, want non-nil adapted *Store")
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
	if got := StoreOf(dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}}); got == nil {
		t.Fatal("StoreOf(dbOverrideLikeWrapper) = nil, want non-nil adapted *Store")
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
	type linkChecker interface {
		MachineLinkInUse(context.Context, string) (bool, error)
	}
	if _, ok := Resolve[linkChecker](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]((*customLinkInUseChecker)(nil)); ok {
		t.Fatal("Resolve((*customLinkInUseChecker)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]((*embeddedDBWrapper)(nil)); ok {
		t.Fatal("Resolve((*embeddedDBWrapper)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker](&embeddedDBWrapper{}); ok {
		t.Fatal("Resolve(&embeddedDBWrapper{DB: nil}) succeeded, want false")
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if _, ok := Resolve[linkChecker](cyclic); ok {
		t.Fatal("Resolve(cyclicEmbeddedWrapper) succeeded, want false")
	}
	if _, ok := Resolve[linkChecker]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	// Custom fake is returned directly without wrapping.
	custom := &customLinkInUseChecker{}
	gotCustom, ok := Resolve[linkChecker](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if used, err := gotCustom.MachineLinkInUse(context.Background(), "busy"); err != nil || !custom.called || !used {
		t.Fatalf("custom checker = (%v, %v, called=%v)", used, err, custom.called)
	}

	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[linkChecker](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.MachineLinkInUse(context.Background(), "laptop"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB err = %v, want db.ErrNilExecutor", err)
	}

	// Embedded *db.DB wrappers (direct, value, nested, override-like) adapt through StoreOf.
	for name, raw := range map[string]any{
		"ptr":      &embeddedDBWrapper{DB: &db.DB{}},
		"value":    embeddedDBWrapper{DB: &db.DB{}},
		"nested":   &nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}},
		"override": dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}},
		"provider": trustStoreProvider{s: NewFromDB(&db.DB{})},
		"handle":   db.NewExecutor(&db.DB{}),
	} {
		gotWrapped, ok := Resolve[linkChecker](raw)
		if !ok || gotWrapped == nil {
			t.Fatalf("Resolve(%s) = (%v, %v), want adapted *Store", name, gotWrapped, ok)
		}
		if _, err := gotWrapped.MachineLinkInUse(context.Background(), "laptop"); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("adapted %s err = %v, want db.ErrNilExecutor", name, err)
		}
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	var nilHandle *db.SQLHandle
	var nilExec *fakeExecutor

	cases := []struct {
		name  string
		store *Store
	}{
		{"nil store", nil},
		{"zero store", &Store{}},
		{"nil executor", New(nil)},
		{"typed-nil executor", New(nilExec)},
		{"typed-nil SQLHandle", New(nilHandle)},
		{"zero SQLHandle", New(db.SQLHandle{})},
		{"nil db", NewFromDB(nil)},
		{"detached db", NewFromDB(&db.DB{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.store
			if _, err := s.PendingMachines(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PendingMachines err = %v, want ErrNilExecutor", err)
			}
			if err := s.SetMachinePending(ctx, "laptop", "dev-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SetMachinePending err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ConfirmMachine(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ConfirmMachine err = %v, want ErrNilExecutor", err)
			}
			if err := s.ForgetMachineTrust(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ForgetMachineTrust err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.RevokeMachineCredentials(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RevokeMachineCredentials err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.MachineLinkInUse(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("MachineLinkInUse err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LinkSwitchLatest(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LinkSwitchLatest err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.LinkSwitchHistory(ctx, "laptop", "ls_a"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("LinkSwitchHistory err = %v, want ErrNilExecutor", err)
			}
			if err := s.AddMachineAudit(ctx, "laptop", "confirm", "dev-1", nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("AddMachineAudit err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.MachineAudits(ctx, "laptop"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("MachineAudits err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestMachineTrust(t *testing.T) {
	_, s := openDB(t)
	ctx := context.Background()
	if list, err := s.PendingMachines(ctx); err != nil || len(list) != 0 {
		t.Fatalf("no rows: every computer is confirmed: %v %v", list, err)
	}
	if err := s.SetMachinePending(ctx, "laptop", "dev-1"); err != nil {
		t.Fatal(err)
	}
	list, err := s.PendingMachines(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "laptop" || list[0].AddedBy != "dev-1" || list[0].CreatedAt.IsZero() {
		t.Fatalf("pending %+v %v", list, err)
	}
	if ok, err := s.ConfirmMachine(ctx, "other"); err != nil || ok {
		t.Fatalf("confirming one that is not pending: %v %v", ok, err)
	}
	if ok, err := s.ConfirmMachine(ctx, "laptop"); err != nil || !ok {
		t.Fatalf("confirm %v %v", ok, err)
	}
	if ok, _ := s.ConfirmMachine(ctx, "laptop"); ok {
		t.Fatal("confirmed twice")
	}
	if list, _ := s.PendingMachines(ctx); len(list) != 0 {
		t.Fatalf("confirmed is not pending: %+v", list)
	}
	if err := s.SetMachinePending(ctx, "laptop", "dev-2"); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PendingMachines(ctx); len(list) != 1 || list[0].AddedBy != "dev-2" {
		t.Fatalf("pending again %+v", list)
	}
	if err := s.ForgetMachineTrust(ctx, "laptop"); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PendingMachines(ctx); len(list) != 0 {
		t.Fatalf("forgotten %+v", list)
	}
}

func TestRevokeMachineCredentials(t *testing.T) {
	d, s := openDB(t)
	ctx := context.Background()
	for _, tok := range []db.DeviceToken{
		{ID: "link-1", Name: "laptop", Kind: "link", Role: "link", MachineID: "laptop"},
		{ID: "link-2", Name: "desk", Kind: "link", Role: "link", MachineID: "desk"},
		{ID: "phone-1", Name: "phone", Kind: "phone", Role: "full"},
		{ID: "peer-1", Name: "hub", Kind: "peer", Role: "peer", MachineID: "laptop"}, // a peer hub whose id is the same
	} {
		if err := d.CreateDeviceToken(ctx, tok, "hash-"+tok.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.CreatePairToken(ctx, "pair-laptop", time.Now().Add(10*time.Minute), "laptop"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.RevokeMachineCredentials(ctx, "laptop")
	if err != nil || len(ids) != 1 || ids[0] != "link-1" {
		t.Fatalf("revoked %v %v", ids, err)
	}
	if tok, _ := d.DeviceTokenByHash(ctx, "hash-link-1"); tok != nil {
		t.Fatal("the laptop's credential still works")
	}
	for _, h := range []string{"hash-link-2", "hash-phone-1", "hash-peer-1"} {
		if tok, _ := d.DeviceTokenByHash(ctx, h); tok == nil {
			t.Fatalf("%s was revoked too", h)
		}
	}
	if p, _ := d.PairTokenByHash(ctx, "pair-laptop"); p == nil || p.ExpiresAt.After(time.Now()) {
		t.Fatalf("the laptop's pairing code still works: %+v", p)
	}
}

// Whether a computer has a Persona Link already (a switch from ssh refuses one that has): a live link credential or
// a pairing code for it that is still open counts; a revoked credential, a used or expired code, another computer's,
// and a peer hub's credential that binds the same id do not.
func TestMachineLinkInUse(t *testing.T) {
	d, s := openDB(t)
	ctx := context.Background()
	inUse := func(machine string) bool {
		t.Helper()
		got, err := s.MachineLinkInUse(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if inUse("laptop") {
		t.Fatal("nothing yet")
	}
	if err := d.CreateDeviceToken(ctx, db.DeviceToken{ID: "peer-1", Name: "hub", Kind: "peer", Role: "peer", MachineID: "laptop"}, "hash-peer"); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateDeviceToken(ctx, db.DeviceToken{ID: "link-desk", Name: "desk", Kind: "link", Role: "link", MachineID: "desk"}, "hash-desk"); err != nil {
		t.Fatal(err)
	}
	if err := d.CreatePairToken(ctx, "pair-desk", time.Now().Add(time.Hour), "desk"); err != nil {
		t.Fatal(err)
	}
	if err := d.CreatePairToken(ctx, "pair-over", time.Now().Add(-time.Minute), "laptop"); err != nil {
		t.Fatal(err)
	}
	if err := d.CreatePairToken(ctx, "pair-app", time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if inUse("laptop") {
		t.Fatal("a peer's credential, another computer's, an expired code or an app's code counts")
	}
	if err := d.CreatePairToken(ctx, "pair-open", time.Now().Add(time.Hour), "laptop"); err != nil {
		t.Fatal(err)
	}
	if !inUse("laptop") {
		t.Fatal("an open pairing code does not count")
	}
	link := db.DeviceToken{ID: "link-1", Name: "laptop", Kind: "link", Role: "link", MachineID: "laptop"}
	if ok, err := d.RedeemPairToken(ctx, "pair-open", link, "hash-link-1"); err != nil || !ok {
		t.Fatalf("redeem: %v %v", ok, err)
	}
	if !inUse("laptop") {
		t.Fatal("a live credential does not count")
	}
	if ok, err := d.RevokeDeviceToken(ctx, "link-1"); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if inUse("laptop") {
		t.Fatal("a revoked credential or a used code counts")
	}
	if !inUse("desk") {
		t.Fatal("desk's credential and code do not count")
	}
	if _, err := s.MachineLinkInUse(ctx, ""); err == nil {
		t.Fatal("no machine accepted")
	}
}

// A switch's audit rows: the computer's latest, and one operation's history, oldest first; another action's rows and
// another computer's are not in them. The audit is not cleared between tests: the computers are this run's.
func TestLinkSwitchRows(t *testing.T) {
	_, s := openDB(t)
	ctx := context.Background()
	run := fmt.Sprintf("%x", time.Now().UnixNano())
	laptop, desk := "rows-laptop-"+run, "rows-desk-"+run
	if latest, err := s.LinkSwitchLatest(ctx, laptop); err != nil || latest != nil {
		t.Fatalf("never switched: %+v %v", latest, err)
	}
	for _, a := range []struct{ machine, action, detail string }{
		{laptop, "link_switch", `{"operation":"ls_a","step":"begin","by":"device"}`},
		{laptop, "link_switch", `{"operation":"ls_a","step":"begun","pair_hash":"h-a"}`},
		{desk, "link_switch", `{"operation":"ls_a","step":"begin"}`},
		{laptop, "code", `{"operation":"ls_a","step":"rolled_back"}`},
		{laptop, "link_switch", `{"operation":"ls_a","step":"succeeded"}`},
		{laptop, "link_switch", `{"operation":"ls_b","step":"begin"}`},
	} {
		if err := s.AddMachineAudit(ctx, a.machine, a.action, "manager:assistant", json.RawMessage(a.detail)); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := s.LinkSwitchLatest(ctx, laptop)
	if err != nil || latest == nil || latest.Operation != "ls_b" || latest.Step != "begin" || latest.Actor != "manager:assistant" || latest.At.IsZero() {
		t.Fatalf("latest %+v %v", latest, err)
	}
	history, err := s.LinkSwitchHistory(ctx, laptop, "ls_a")
	var steps []string
	for _, r := range history {
		steps = append(steps, r.Step+":"+r.PairHash)
	}
	if err != nil || strings.Join(steps, " ") != "begin: begun:h-a succeeded:" {
		t.Fatalf("history %v %v", steps, err)
	}
	if history, err := s.LinkSwitchHistory(ctx, laptop, "ls_none"); err != nil || len(history) != 0 {
		t.Fatalf("an operation that never began: %+v %v", history, err)
	}
	if _, err := s.LinkSwitchHistory(ctx, laptop, ""); err == nil {
		t.Fatal("no operation accepted")
	}
}

func TestMachineAudit(t *testing.T) {
	_, s := openDB(t)
	ctx := context.Background()
	machine := fmt.Sprintf("audit-laptop-%x", time.Now().UnixNano())
	if err := s.AddMachineAudit(ctx, machine, "confirm", "dev-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMachineAudit(ctx, machine, "reject", "dev-1", []byte(`{"why":"x"}`)); err != nil {
		t.Fatal(err)
	}
	list, err := s.MachineAudits(ctx, machine)
	if err != nil || len(list) != 2 || list[0].Action != "confirm" || list[1].Action != "reject" || string(list[1].Detail) != `{"why": "x"}` {
		t.Fatalf("audit %+v %v", list, err)
	}
}
