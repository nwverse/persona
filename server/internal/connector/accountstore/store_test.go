package accountstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/mailwire"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := context.Background()
	address, cleanup, err := dbtest.Own(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, err := db.Open(ctx, address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func testMailRow(t *testing.T, id, email, passwordEnc, oauthEnc string) MailAccountRow {
	t.Helper()
	data, err := json.Marshal(struct {
		ID       string `json:"id"`
		Email    string `json:"email"`
		Username string `json:"username"`
		Provider string `json:"provider"`
		Auth     string `json:"auth"`
	}{ID: id, Email: email, Username: email, Provider: "imap", Auth: "password"})
	if err != nil {
		t.Fatal(err)
	}
	return MailAccountRow{ID: id, Email: email, Data: data, PasswordEnc: passwordEnc, OAuthEnc: oauthEnc}
}

type accountStoreProvider struct{ s *Store }

func (p accountStoreProvider) MailAccountStore() *Store { return p.s }

type customMailStore struct {
	rows []MailAccountRow
}

func (c *customMailStore) MailAccounts(context.Context) ([]MailAccountRow, error) {
	return append([]MailAccountRow(nil), c.rows...), nil
}

func (c *customMailStore) ReplaceMailAccounts(_ context.Context, rows []MailAccountRow) error {
	c.rows = append([]MailAccountRow(nil), rows...)
	return nil
}

func (c *customMailStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (c *customMailStore) PutSetting(context.Context, string, any) error      { return nil }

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
	if got := StoreOf(accountStoreProvider{s: s}); got != s {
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
	type scopeProvider interface {
		ForInstallation(scope string) (mailwire.Store, error)
	}
	if _, ok := Resolve[mailwire.Store](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[mailwire.Store]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[mailwire.Store]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}
	if g, ok := Resolve[mailwire.Store]((*Store)(nil)); ok {
		if _, err := g.MailAccounts(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("Resolve((*Store)(nil)).MailAccounts err = %v, want db.ErrNilExecutor", err)
		}
	}

	custom := &customMailStore{rows: []MailAccountRow{{ID: "c1"}}}
	gotCustom, ok := Resolve[mailwire.Store](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if _, ok := Resolve[scopeProvider](custom); ok {
		t.Fatal("Resolve[scopeProvider](custom without ForInstallation) = true, want false")
	}

	gotDB, ok := Resolve[mailwire.Store](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve[mailwire.Store](&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.MailAccounts(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB MailAccounts err = %v, want db.ErrNilExecutor", err)
	}
	if _, err := gotDB.Setting(context.Background(), mailwire.MicrosoftClientSetting, new(map[string]string)); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB Setting err = %v, want db.ErrNilExecutor", err)
	}
	if err := gotDB.PutSetting(context.Background(), mailwire.MicrosoftClientSetting, map[string]string{}); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB PutSetting err = %v, want db.ErrNilExecutor", err)
	}

	gotScope, ok := Resolve[scopeProvider](&db.DB{})
	if !ok || gotScope == nil {
		t.Fatalf("Resolve[scopeProvider](&db.DB{}) = (%v, %v), want adapted *Store", gotScope, ok)
	}
	if _, err := gotScope.ForInstallation("mail@1000001"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB ForInstallation err = %v, want db.ErrNilExecutor", err)
	}

	gotHandle, ok := Resolve[mailwire.Store](db.NewExecutor(&db.DB{}))
	if !ok || gotHandle == nil {
		t.Fatalf("Resolve(db.SQLHandle) = (%v, %v), want adapted *Store", gotHandle, ok)
	}
	if _, err := gotHandle.MailAccounts(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached SQLHandle MailAccounts err = %v, want db.ErrNilExecutor", err)
	}

	// Composite stores exposing MailAccountStore() (such as repositorystore.Store) resolve cleanly.
	prov := accountStoreProvider{s: NewFromDB(&db.DB{})}
	gotProv, ok := Resolve[mailwire.Store](prov)
	if !ok || gotProv == nil {
		t.Fatalf("Resolve[mailwire.Store](provider) = (%v, %v), want adapted *Store", gotProv, ok)
	}
	if _, err := gotProv.MailAccounts(context.Background()); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted provider MailAccounts err = %v, want db.ErrNilExecutor", err)
	}
	gotProvScope, ok := Resolve[scopeProvider](prov)
	if !ok || gotProvScope == nil {
		t.Fatalf("Resolve[scopeProvider](provider) = (%v, %v), want adapted *Store", gotProvScope, ok)
	}
	if _, err := gotProvScope.ForInstallation("mail@1000001"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted provider ForInstallation err = %v, want db.ErrNilExecutor", err)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	var typedNilHandle *db.SQLHandle
	stores := []struct {
		name  string
		store *Store
	}{
		{"nil *Store", nil},
		{"zero *Store", &Store{}},
		{"New(nil)", New(nil)},
		{"New(typed-nil *SQLHandle)", New(typedNilHandle)},
		{"New(zero SQLHandle)", New(db.SQLHandle{})},
		{"NewFromDB(nil)", NewFromDB(nil)},
		{"NewFromDB(detached &db.DB{})", NewFromDB(&db.DB{})},
		{"New(NewExecutor(detached &db.DB{}))", New(db.NewExecutor(&db.DB{}))},
	}
	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.store
			if _, err := s.MailAccounts(ctx); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("MailAccounts err = %v, want ErrNilExecutor", err)
			}
			if err := s.ReplaceMailAccounts(ctx, nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReplaceMailAccounts err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.MailAccountsScoped(ctx, "mail@1000001"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("MailAccountsScoped err = %v, want ErrNilExecutor", err)
			}
			if err := s.ReplaceMailAccountsScoped(ctx, "mail@1000001", nil); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ReplaceMailAccountsScoped err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := s.MailClientSettingScoped(ctx, "mail@1000001"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("MailClientSettingScoped err = %v, want ErrNilExecutor", err)
			}
			if err := s.PutMailClientSettingScoped(ctx, "mail@1000001", "enc"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutMailClientSettingScoped err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.ForInstallation("mail@1000001"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ForInstallation err = %v, want ErrNilExecutor", err)
			}
			if _, err := s.Setting(ctx, mailwire.MicrosoftClientSetting, new(map[string]string)); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("Setting err = %v, want ErrNilExecutor", err)
			}
			if err := s.PutSetting(ctx, mailwire.MicrosoftClientSetting, map[string]string{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutSetting err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestMailAccountsReplacePostgres(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	s := NewFromDB(d)
	rows := []MailAccountRow{
		{ID: "1", Email: "a@x", Data: json.RawMessage(`{"name":"A"}`), PasswordEnc: "enc"},
		{ID: "2", Email: "b@x", Data: json.RawMessage(`{}`)},
	}
	if err := s.ReplaceMailAccounts(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceMailAccounts(ctx, rows[1:]); err != nil {
		t.Fatal(err)
	}
	got, err := s.MailAccounts(ctx)
	if err != nil || len(got) != 1 || got[0].ID != "2" {
		t.Fatalf("accounts = %+v, %v", got, err)
	}
}

func TestMailAccountsScopedIsolationAndConstraints(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	s := NewFromDB(d)
	exec := db.NewExecutor(d)
	const (
		scopeA = "mail@1000001"
		scopeB = "mail@2000002"
		id     = "same-id"
		email  = "same@example.com"
	)
	if err := s.ReplaceMailAccounts(ctx, []MailAccountRow{testMailRow(t, id, email, "legacy-secret", "")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceMailAccountsScoped(ctx, scopeA, []MailAccountRow{testMailRow(t, id, email, "a-secret", "")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceMailAccountsScoped(ctx, scopeB, []MailAccountRow{testMailRow(t, id, email, "b-secret", "")}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ scope, want string }{{scopeA, "a-secret"}, {scopeB, "b-secret"}} {
		rows, err := s.MailAccountsScoped(ctx, tc.scope)
		if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Email != email || rows[0].PasswordEnc != tc.want {
			t.Fatalf("%s: rows %+v, err %v", tc.scope, rows, err)
		}
	}
	legacy, err := s.MailAccounts(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].PasswordEnc != "legacy-secret" {
		t.Fatalf("legacy rows %+v, err %v", legacy, err)
	}

	// Both identity constraints are per installation: the same values exist in three scopes, but not twice in one.
	if _, err := exec.Exec(ctx, `INSERT INTO mail_accounts_scoped
		(installation_scope, id, email, data) VALUES ($1, 'other-id', $2, '{}')`, scopeA, email); err == nil {
		t.Fatal("duplicate email inside one installation was accepted")
	}
	if _, err := exec.Exec(ctx, `INSERT INTO mail_accounts_scoped
		(installation_scope, id, email, data) VALUES ($1, $2, 'other@example.com', '{}')`, scopeA, id); err == nil {
		t.Fatal("duplicate id inside one installation was accepted")
	}

	if err := s.ReplaceMailAccountsScoped(ctx, scopeA, nil); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.MailAccountsScoped(ctx, scopeA); err != nil || len(rows) != 0 {
		t.Fatalf("empty replacement did not clear scope A: %+v %v", rows, err)
	}
	if rows, err := s.MailAccountsScoped(ctx, scopeB); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "b-secret" {
		t.Fatalf("empty replacement in scope A touched scope B: %+v %v", rows, err)
	}
	if rows, err := s.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "legacy-secret" {
		t.Fatalf("empty replacement in scope A touched legacy rows: %+v %v", rows, err)
	}

	if _, err := s.MailAccountsScoped(ctx, ""); err == nil {
		t.Fatal("empty scope was accepted for read")
	}
	if err := s.ReplaceMailAccountsScoped(ctx, "", nil); err == nil {
		t.Fatal("empty scope was accepted for replace")
	}
	if _, _, err := s.MailClientSettingScoped(ctx, ""); err == nil {
		t.Fatal("empty scope was accepted for setting read")
	}
	if err := s.PutMailClientSettingScoped(ctx, "", ""); err == nil {
		t.Fatal("empty scope was accepted for setting write")
	}
	if _, err := s.ForInstallation(""); err == nil {
		t.Fatal("empty scope was accepted for ForInstallation")
	}
}

func TestMailClientSettingScopedIsolation(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	s := NewFromDB(d)
	exec := db.NewExecutor(d)
	const scopeA, scopeB = "mail@1000001", "mail@2000002"

	found, enc, err := s.MailClientSettingScoped(ctx, scopeA)
	if err != nil || found || enc != "" {
		t.Fatalf("missing setting: found=%v enc=%q err=%v", found, enc, err)
	}
	if err := s.PutMailClientSettingScoped(ctx, scopeA, "a-client"); err != nil {
		t.Fatal(err)
	}
	if found, _, err := s.MailClientSettingScoped(ctx, scopeB); err != nil || found {
		t.Fatalf("scope B saw A's setting: found=%v err=%v", found, err)
	}
	if err := s.PutMailClientSettingScoped(ctx, scopeB, "b-client"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ scope, want string }{{scopeA, "a-client"}, {scopeB, "b-client"}} {
		found, enc, err := s.MailClientSettingScoped(ctx, tc.scope)
		if err != nil || !found || enc != tc.want {
			t.Fatalf("%s: found=%v enc=%q err=%v", tc.scope, found, enc, err)
		}
	}
	var globalRows int
	if err := exec.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key = 'mail.microsoft_client'`).Scan(&globalRows); err != nil {
		t.Fatal(err)
	}
	if globalRows != 0 {
		t.Fatalf("scoped Microsoft writes touched the legacy settings row: %d", globalRows)
	}

	scopedA, err := s.ForInstallation(scopeA)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Enc string `json:"enc"`
	}
	if ok, err := scopedA.Setting(ctx, mailwire.MicrosoftClientSetting, &got); err != nil || !ok || got.Enc != "a-client" {
		t.Fatalf("ForInstallation.Setting = (%v, %+v, %v), want (true, a-client, nil)", ok, got, err)
	}
	if _, err := scopedA.Setting(ctx, "unknown.key", &got); err == nil {
		t.Fatal("ForInstallation.Setting accepted unknown key")
	}
	if err := scopedA.PutSetting(ctx, "unknown.key", got); err == nil {
		t.Fatal("ForInstallation.PutSetting accepted unknown key")
	}
	if err := scopedA.PutSetting(ctx, mailwire.MicrosoftClientSetting, map[string]string{"enc": "a-client-2"}); err != nil {
		t.Fatal(err)
	}
	if found, enc, err := s.MailClientSettingScoped(ctx, scopeA); err != nil || !found || enc != "a-client-2" {
		t.Fatalf("after PutSetting: found=%v enc=%q err=%v", found, enc, err)
	}
}

func TestMailAccountsScopedConcurrentReplacements(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	s := NewFromDB(d)
	const scopeA, scopeB = "mail@1000001", "mail@2000002"
	if err := s.ReplaceMailAccounts(ctx, []MailAccountRow{testMailRow(t, "legacy", "legacy@example.com", "legacy", "")}); err != nil {
		t.Fatal(err)
	}
	rowsA := []MailAccountRow{testMailRow(t, "same-id", "same@example.com", "a-secret", "")}
	rowsB := []MailAccountRow{testMailRow(t, "same-id", "same@example.com", "b-secret", "")}

	const iterations = 12
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, tc := range []struct {
		scope string
		rows  []MailAccountRow
		want  string
	}{{scopeA, rowsA, "a-secret"}, {scopeB, rowsB, "b-secret"}} {
		wg.Add(1)
		go func(scope string, rows []MailAccountRow, want string) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				if err := s.ReplaceMailAccountsScoped(ctx, scope, rows); err != nil {
					errs <- fmt.Errorf("%s replace %d: %w", scope, i, err)
					return
				}
				got, err := s.MailAccountsScoped(ctx, scope)
				if err != nil {
					errs <- fmt.Errorf("%s read %d: %w", scope, i, err)
					return
				}
				if len(got) != 1 || got[0].PasswordEnc != want {
					errs <- fmt.Errorf("%s read %d: %+v", scope, i, got)
					return
				}
			}
		}(tc.scope, tc.rows, tc.want)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if rows, err := s.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].ID != "legacy" {
		t.Fatalf("concurrent scoped writes touched legacy rows: %+v %v", rows, err)
	}
}

func TestMailScopedReinstallIsolationAndLegacyReadback(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	s := NewFromDB(d)
	installed := time.Date(2026, 12, 23, 1, 2, 3, 456789000, time.UTC)
	first := db.ExtensionInstallationScope("mail", installed)
	second := db.ExtensionInstallationScope("mail", installed.Add(time.Microsecond))
	if want := "mail@" + strconv.FormatInt(installed.UnixMicro(), 10); first != want {
		t.Fatalf("scope %q, want %q", first, want)
	}
	if first == second {
		t.Fatal("a new InstalledAt did not produce a new scope")
	}
	legacy := testMailRow(t, "same-id", "same@example.com", "legacy-secret", "")
	if err := s.ReplaceMailAccounts(ctx, []MailAccountRow{legacy}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceMailAccountsScoped(ctx, first, []MailAccountRow{
		testMailRow(t, "same-id", "same@example.com", "first-install-secret", ""),
	}); err != nil {
		t.Fatal(err)
	}

	if rows, err := s.MailAccountsScoped(ctx, second); err != nil || len(rows) != 0 {
		t.Fatalf("reinstall inherited rows: %+v %v", rows, err)
	}
	if err := s.ReplaceMailAccountsScoped(ctx, second, nil); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.MailAccountsScoped(ctx, first); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "first-install-secret" {
		t.Fatalf("reinstall's empty replacement touched the previous install: %+v %v", rows, err)
	}

	legacy.PasswordEnc = "legacy-written-by-old-version"
	if err := s.ReplaceMailAccounts(ctx, []MailAccountRow{legacy}); err != nil {
		t.Fatal(err)
	}
	got, err := s.MailAccounts(ctx)
	if err != nil || len(got) != 1 || got[0].PasswordEnc != "legacy-written-by-old-version" {
		t.Fatalf("legacy readback: %+v %v", got, err)
	}
	if rows, err := s.MailAccountsScoped(ctx, first); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "first-install-secret" {
		t.Fatalf("legacy write touched scoped rows: %+v %v", rows, err)
	}
}
