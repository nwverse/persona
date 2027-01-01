package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func newScopedMailDB(t *testing.T) *DB {
	t.Helper()
	url := migratedDatabase(t, ManagerSet)
	d, err := Open(t.Context(), url, ManagerSet)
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

func TestMailAccountsScopedIsolationAndConstraints(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	const (
		scopeA = "mail@1000001"
		scopeB = "mail@2000002"
		id     = "same-id"
		email  = "same@example.com"
	)
	if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{testMailRow(t, id, email, "legacy-secret", "")}); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, scopeA, []MailAccountRow{testMailRow(t, id, email, "a-secret", "")}); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, scopeB, []MailAccountRow{testMailRow(t, id, email, "b-secret", "")}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ scope, want string }{{scopeA, "a-secret"}, {scopeB, "b-secret"}} {
		rows, err := d.MailAccountsScoped(ctx, tc.scope)
		if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Email != email || rows[0].PasswordEnc != tc.want {
			t.Fatalf("%s: rows %+v, err %v", tc.scope, rows, err)
		}
	}
	legacy, err := d.MailAccounts(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].PasswordEnc != "legacy-secret" {
		t.Fatalf("legacy rows %+v, err %v", legacy, err)
	}

	// Both identity constraints are per installation: the same values exist in three scopes, but not twice in one.
	if _, err := d.pool.Exec(ctx, `INSERT INTO mail_accounts_scoped
		(installation_scope, id, email, data) VALUES ($1, 'other-id', $2, '{}')`, scopeA, email); err == nil {
		t.Fatal("duplicate email inside one installation was accepted")
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO mail_accounts_scoped
		(installation_scope, id, email, data) VALUES ($1, $2, 'other@example.com', '{}')`, scopeA, id); err == nil {
		t.Fatal("duplicate id inside one installation was accepted")
	}

	if err := d.ReplaceMailAccountsScoped(ctx, scopeA, nil); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.MailAccountsScoped(ctx, scopeA); err != nil || len(rows) != 0 {
		t.Fatalf("empty replacement did not clear scope A: %+v %v", rows, err)
	}
	if rows, err := d.MailAccountsScoped(ctx, scopeB); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "b-secret" {
		t.Fatalf("empty replacement in A touched B: %+v %v", rows, err)
	}
	if rows, err := d.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "legacy-secret" {
		t.Fatalf("empty replacement in A touched the legacy table: %+v %v", rows, err)
	}

	if _, err := d.MailAccountsScoped(ctx, ""); err == nil {
		t.Fatal("empty scope was accepted for read")
	}
	if err := d.ReplaceMailAccountsScoped(ctx, "", nil); err == nil {
		t.Fatal("empty scope was accepted for replace")
	}
	if _, _, err := d.MailClientSettingScoped(ctx, ""); err == nil {
		t.Fatal("empty scope was accepted for setting read")
	}
	if err := d.PutMailClientSettingScoped(ctx, "", ""); err == nil {
		t.Fatal("empty scope was accepted for setting write")
	}
}

func TestMailClientSettingScopedIsolation(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	const scopeA, scopeB = "mail@1000001", "mail@2000002"

	found, enc, err := d.MailClientSettingScoped(ctx, scopeA)
	if err != nil || found || enc != "" {
		t.Fatalf("missing setting: found=%v enc=%q err=%v", found, enc, err)
	}
	if err := d.PutMailClientSettingScoped(ctx, scopeA, "a-client"); err != nil {
		t.Fatal(err)
	}
	if found, _, err := d.MailClientSettingScoped(ctx, scopeB); err != nil || found {
		t.Fatalf("scope B saw A's setting: found=%v err=%v", found, err)
	}
	if err := d.PutMailClientSettingScoped(ctx, scopeB, "b-client"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ scope, want string }{{scopeA, "a-client"}, {scopeB, "b-client"}} {
		found, enc, err := d.MailClientSettingScoped(ctx, tc.scope)
		if err != nil || !found || enc != tc.want {
			t.Fatalf("%s: found=%v enc=%q err=%v", tc.scope, found, enc, err)
		}
	}
	var globalRows int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key = 'mail.microsoft_client'`).Scan(&globalRows); err != nil {
		t.Fatal(err)
	}
	if globalRows != 0 {
		t.Fatalf("scoped Microsoft writes touched the legacy settings row: %d", globalRows)
	}
}

func TestMailAccountsScopedConcurrentReplacements(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	const scopeA, scopeB = "mail@1000001", "mail@2000002"
	if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{testMailRow(t, "legacy", "legacy@example.com", "legacy", "")}); err != nil {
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
				if err := d.ReplaceMailAccountsScoped(ctx, scope, rows); err != nil {
					errs <- fmt.Errorf("%s replace %d: %w", scope, i, err)
					return
				}
				got, err := d.MailAccountsScoped(ctx, scope)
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
	if rows, err := d.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].ID != "legacy" {
		t.Fatalf("concurrent scoped writes touched legacy rows: %+v %v", rows, err)
	}
}

func TestMailScopedSecretsResealAndBackup(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	old, next := mustKey(t), mustKey(t)
	const scopeA, scopeB = "mail@1000001", "mail@2000002"
	rowsA := []MailAccountRow{{
		ID: "a", Email: "a@example.com", Data: []byte(`{"id":"a","email":"a@example.com"}`),
		PasswordEnc: mustSeal(t, old, "pw-a"), OAuthEnc: mustSeal(t, old, "oauth-a"),
	}}
	rowsB := []MailAccountRow{{
		ID: "b", Email: "b@example.com", Data: []byte(`{"id":"b","email":"b@example.com"}`),
		PasswordEnc: mustSeal(t, old, "pw-b"),
	}}
	if err := d.ReplaceMailAccountsScoped(ctx, scopeA, rowsA); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, scopeB, rowsB); err != nil {
		t.Fatal(err)
	}
	if err := d.PutMailClientSettingScoped(ctx, scopeA, mustSeal(t, old, "client-a")); err != nil {
		t.Fatal(err)
	}

	rep, err := d.ResealSecrets(ctx, reseal(next, old), "", &SealingKey{
		Fingerprint: secretkey.Fingerprint(next), Previous: secretkey.Fingerprint(old),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Resealed != 4 || rep.Kept != 0 || len(rep.Unreadable) != 0 {
		t.Fatalf("reseal report %+v", rep)
	}
	assertOpen := func(sealed, want string) {
		t.Helper()
		plain, err := secretkey.OpenWith(next, sealed)
		if err != nil || plain != want {
			t.Fatalf("open with next key: %q %v, want %q", plain, err, want)
		}
		if _, err := secretkey.OpenWith(old, sealed); err == nil {
			t.Fatal("ciphertext still opens with the old key")
		}
	}
	gotA, err := d.MailAccountsScoped(ctx, scopeA)
	if err != nil || len(gotA) != 1 {
		t.Fatalf("A rows: %+v %v", gotA, err)
	}
	assertOpen(gotA[0].PasswordEnc, "pw-a")
	assertOpen(gotA[0].OAuthEnc, "oauth-a")
	gotB, err := d.MailAccountsScoped(ctx, scopeB)
	if err != nil || len(gotB) != 1 {
		t.Fatalf("B rows: %+v %v", gotB, err)
	}
	assertOpen(gotB[0].PasswordEnc, "pw-b")
	found, clientEnc, err := d.MailClientSettingScoped(ctx, scopeA)
	if err != nil || !found {
		t.Fatalf("client setting: found=%v err=%v", found, err)
	}
	assertOpen(clientEnc, "client-a")

	values, err := d.SealedValues(ctx)
	if err != nil || len(values) != 4 {
		t.Fatalf("SealedValues: %d values, %v", len(values), err)
	}
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	backup, err := BackupSealedValues(ctx, conn.Conn())
	if err != nil || len(backup) != 4 {
		t.Fatalf("BackupSealedValues: %d values, %v", len(backup), err)
	}
	for _, value := range backup {
		if _, err := secretkey.OpenWith(next, value.Sealed); err != nil {
			t.Fatalf("backup value did not rotate: %v", err)
		}
	}
}

func TestMailScopedReinstallIsolationAndLegacyReadback(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	installed := time.Date(2026, 12, 23, 1, 2, 3, 456789000, time.UTC)
	first := ExtensionInstallationScope("mail", installed)
	second := ExtensionInstallationScope("mail", installed.Add(time.Microsecond))
	if want := "mail@" + strconv.FormatInt(installed.UnixMicro(), 10); first != want {
		t.Fatalf("scope %q, want %q", first, want)
	}
	if first == second {
		t.Fatal("a new InstalledAt did not produce a new scope")
	}
	legacy := testMailRow(t, "same-id", "same@example.com", "legacy-secret", "")
	if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{legacy}); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, first, []MailAccountRow{
		testMailRow(t, "same-id", "same@example.com", "first-install-secret", ""),
	}); err != nil {
		t.Fatal(err)
	}

	// Reinstalling with a new InstalledAt starts empty and cannot read the previous scope's ciphertext.
	if rows, err := d.MailAccountsScoped(ctx, second); err != nil || len(rows) != 0 {
		t.Fatalf("reinstall inherited rows: %+v %v", rows, err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, second, nil); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.MailAccountsScoped(ctx, first); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "first-install-secret" {
		t.Fatalf("reinstall's empty replacement touched the previous install: %+v %v", rows, err)
	}

	// An older manager still reads and writes the unchanged global table, even with identical IDs and emails in
	// scoped tables.
	legacy.PasswordEnc = "legacy-written-by-old-version"
	if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{legacy}); err != nil {
		t.Fatal(err)
	}
	got, err := d.MailAccounts(ctx)
	if err != nil || len(got) != 1 || got[0].PasswordEnc != "legacy-written-by-old-version" {
		t.Fatalf("legacy readback: %+v %v", got, err)
	}
	if rows, err := d.MailAccountsScoped(ctx, first); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "first-install-secret" {
		t.Fatalf("legacy write touched scoped rows: %+v %v", rows, err)
	}
}

const purgeMailID = "mail"

func seedMailPurgeScope(t *testing.T, d *DB, scope, secret string) {
	t.Helper()
	if err := d.ReplaceMailAccountsScoped(t.Context(), scope, []MailAccountRow{
		testMailRow(t, "same-id", "same@example.com", secret, ""),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutMailClientSettingScoped(t.Context(), scope, "client-"+secret); err != nil {
		t.Fatal(err)
	}
}

func requireMailPurgeScope(t *testing.T, d *DB, scope, secret string, want bool) {
	t.Helper()
	rows, err := d.MailAccountsScoped(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	found, enc, err := d.MailClientSettingScoped(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if !want {
		if len(rows) != 0 || found {
			t.Fatalf("scope %q survived purge: %+v setting=%v %q", scope, rows, found, enc)
		}
		return
	}
	if len(rows) != 1 || rows[0].PasswordEnc != secret || !found || enc != "client-"+secret {
		t.Fatalf("scope %q was damaged: rows=%+v setting=%v %q err=%v", scope, rows, found, enc, err)
	}
}

func seedLegacyMailPurgeRow(t *testing.T, d *DB) {
	t.Helper()
	if err := d.ReplaceMailAccounts(t.Context(), []MailAccountRow{
		testMailRow(t, "legacy-id", "legacy@example.com", "legacy-global-secret", ""),
	}); err != nil {
		t.Fatal(err)
	}
}

func requireLegacyMailPurgeRow(t *testing.T, d *DB) {
	t.Helper()
	rows, err := d.MailAccounts(t.Context())
	if err != nil || len(rows) != 1 || rows[0].PasswordEnc != "legacy-global-secret" {
		t.Fatalf("legacy global table changed: %+v %v", rows, err)
	}
}

func TestMailScopedPurgeFollowsUninstallDataChoice(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	at := time.Date(2026, 12, 23, 3, 4, 5, 0, time.UTC)
	row, _ := StorageFixtureAt(t, d, purgeMailID, at)
	scope := ExtensionInstallationScope(purgeMailID, at)
	otherGeneration := ExtensionInstallationScope(purgeMailID, at.Add(time.Hour))
	otherInstallation := ExtensionInstallationScope("mail-other", at)
	for item, secret := range map[string]string{
		scope:             "live-secret",
		otherGeneration:   "other-generation-secret",
		otherInstallation: "other-installation-secret",
	} {
		seedMailPurgeScope(t, d, item, secret)
	}
	seedLegacyMailPurgeRow(t, d)

	// keep_data=1 retains both the registry row and the scoped credentials.
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	requireMailPurgeScope(t, d, scope, "live-secret", true)

	// Explicitly purge the settings generation (no business space in this fixture).
	purged, err := d.PurgeRetainedSpace(ctx, extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: at}, "settings", func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("settings purge: %v %v", purged, err)
	}
	requireMailPurgeScope(t, d, scope, "live-secret", false)
	requireMailPurgeScope(t, d, otherGeneration, "other-generation-secret", true)
	requireMailPurgeScope(t, d, otherInstallation, "other-installation-secret", true)
	requireLegacyMailPurgeRow(t, d)
}

func TestMailScopedRowsDeletedByUninstallWithoutData(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	at := time.Date(2026, 12, 23, 4, 5, 6, 0, time.UTC)
	row, _ := StorageFixtureAt(t, d, purgeMailID, at)
	scope := ExtensionInstallationScope(purgeMailID, at)
	otherGeneration := ExtensionInstallationScope(purgeMailID, at.Add(time.Hour))
	otherInstallation := ExtensionInstallationScope("mail-other", at)
	seedMailPurgeScope(t, d, scope, "live-secret")
	seedMailPurgeScope(t, d, otherGeneration, "retained-secret")
	seedMailPurgeScope(t, d, otherInstallation, "other-installation-secret")
	seedLegacyMailPurgeRow(t, d)

	if err := d.DeleteExtensionRecordRetainingData(ctx, row, false); err != nil {
		t.Fatal(err)
	}
	requireMailPurgeScope(t, d, scope, "live-secret", false)
	// Explicit no-retention uninstall erases every generation under this stable storage key, even when reinstall
	// consumed the metadata that once identified an older generation.
	requireMailPurgeScope(t, d, otherGeneration, "retained-secret", false)
	requireMailPurgeScope(t, d, otherInstallation, "other-installation-secret", true)
	requireLegacyMailPurgeRow(t, d)
}

func TestMailScopedPurgeSingleGenerationAndFullRetention(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	firstAt := time.Date(2026, 12, 23, 5, 6, 7, 0, time.UTC)
	first, firstScope := StorageFixtureAt(t, d, purgeMailID, firstAt)
	if _, err := d.ExtensionStorage(ctx, firstScope, fixtureInitial(), fixtureStorageUpdate("first")); err != nil {
		t.Fatal(err)
	}
	firstMailScope := ExtensionInstallationScope(purgeMailID, firstAt)
	seedMailPurgeScope(t, d, firstMailScope, "first-secret")
	if err := d.DeleteExtensionRecordRetainingData(ctx, first, true); err != nil {
		t.Fatal(err)
	}

	secondAt := firstAt.Add(time.Hour)
	second, secondScope := StorageFixtureAt(t, d, purgeMailID, secondAt)
	if _, err := d.ExtensionStorage(ctx, secondScope, fixtureInitial(), fixtureStorageUpdate("second")); err != nil {
		t.Fatal(err)
	}
	secondMailScope := ExtensionInstallationScope(purgeMailID, secondAt)
	seedMailPurgeScope(t, d, secondMailScope, "second-secret")
	if err := d.DeleteExtensionRecordRetainingData(ctx, second, true); err != nil {
		t.Fatal(err)
	}
	otherInstallation := ExtensionInstallationScope("mail-other", firstAt)
	seedMailPurgeScope(t, d, otherInstallation, "other-installation-secret")
	seedLegacyMailPurgeRow(t, d)

	target := extension.StorageScope{PublicID: purgeMailID, Owner: true}
	retained, err := d.RetainedExtensionStorage(ctx, target)
	if err != nil || len(retained) < 2 {
		t.Fatalf("retained generations: %+v %v", retained, err)
	}
	var firstSource string
	for _, item := range retained {
		if item.Generation.UnixMicro() == firstAt.UnixMicro() && item.ID != "settings" {
			firstSource = item.ID
		}
	}
	if firstSource == "" {
		t.Fatalf("first retained space missing: %+v", retained)
	}
	purged, err := d.PurgeRetainedSpace(ctx, extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: firstAt}, firstSource, func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("single-generation purge: %v %v", purged, err)
	}
	requireMailPurgeScope(t, d, firstMailScope, "first-secret", false)
	requireMailPurgeScope(t, d, secondMailScope, "second-secret", true)

	purged, err = d.PurgeExtensionRetention(ctx, purgeMailID, nil, func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("full retention purge: %v %v", purged, err)
	}
	requireMailPurgeScope(t, d, secondMailScope, "second-secret", false)
	requireMailPurgeScope(t, d, otherInstallation, "other-installation-secret", true)
	requireLegacyMailPurgeRow(t, d)
}

// Mail normally has no generic storage space row. A compatible reinstall consumes the retained-settings row that
// identified G1, so a later keep_data=0 uninstall must purge every generation under the stable storage key rather
// than reconstruct timestamps from metadata that no longer exists.
func TestMailScopedPurgeAfterReinstallConsumesRetainedGeneration(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g1At := time.Date(2026, 12, 23, 8, 9, 10, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	seedMailPurgeScope(t, d, g1Scope, "g1-secret")

	spaces := func() int {
		t.Helper()
		var count int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_storage_spaces WHERE extension_key=$1`, purgeMailID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if n := spaces(); n != 0 {
		t.Fatalf("Mail fixture unexpectedly has %d storage spaces", n)
	}

	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	requireMailPurgeScope(t, d, g1Scope, "g1-secret", true)
	if exists, err := d.RetainedSlotExists(ctx, purgeMailID); err != nil || !exists {
		t.Fatalf("G1 retention was not recorded: exists=%v err=%v", exists, err)
	}

	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	if exists, err := d.RetainedSlotExists(ctx, purgeMailID); err != nil || exists {
		t.Fatalf("compatible reinstall did not consume G1 retention: exists=%v err=%v", exists, err)
	}
	if n := spaces(); n != 0 {
		t.Fatalf("reinstall created storage spaces: %d", n)
	}
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	seedMailPurgeScope(t, d, g2Scope, "g2-secret")
	requireMailPurgeScope(t, d, g1Scope, "g1-secret", true)

	otherKeyScope := ExtensionInstallationScope("mail-other", g1At)
	dottedKeyScope := ExtensionInstallationScope("mail.old", g1At)
	seedMailPurgeScope(t, d, otherKeyScope, "other-key-secret")
	seedMailPurgeScope(t, d, dottedKeyScope, "dotted-key-secret")
	seedLegacyMailPurgeRow(t, d)

	if err := d.DeleteExtensionRecordRetainingData(ctx, g2, false); err != nil {
		t.Fatal(err)
	}
	requireMailPurgeScope(t, d, g1Scope, "g1-secret", false)
	requireMailPurgeScope(t, d, g2Scope, "g2-secret", false)
	requireMailPurgeScope(t, d, otherKeyScope, "other-key-secret", true)
	requireMailPurgeScope(t, d, dottedKeyScope, "dotted-key-secret", true)
	requireLegacyMailPurgeRow(t, d)
}

func mailNameTestRow(t *testing.T, id, email, provider, name, secret string) MailAccountRow {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"id": id, "email": email, "name": name, "provider": provider, "auth": "password",
		"username": email, "imap_host": "imap.example.com", "imap_port": 993,
		"smtp_host": "smtp.example.com", "smtp_port": 465, "status": "ok", "error": "private diagnostic",
	})
	if err != nil {
		t.Fatal(err)
	}
	return MailAccountRow{ID: id, Email: email, Data: data, PasswordEnc: secret}
}

func requireMailNameSnapshotCount(t *testing.T, d *DB, want int) {
	t.Helper()
	var got int
	if err := d.pool.QueryRow(t.Context(), `SELECT count(*) FROM mail_name_recovery`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("mail name snapshots = %d, want %d", got, want)
	}
}

func requireMailNameUnchangedExceptName(t *testing.T, d *DB, scope, id string, before MailAccountRow, wantName string) {
	t.Helper()
	rows, err := d.MailAccountsScoped(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	var after *MailAccountRow
	for i := range rows {
		if rows[i].ID == id {
			after = &rows[i]
		}
	}
	if after == nil {
		t.Fatalf("current account %s missing", id)
	}
	if after.Email != before.Email || after.PasswordEnc != before.PasswordEnc || after.OAuthEnc != before.OAuthEnc {
		t.Fatalf("identity or credentials changed: before=%+v after=%+v", before, *after)
	}
	var beforeData, afterData map[string]any
	if json.Unmarshal(before.Data, &beforeData) != nil || json.Unmarshal(after.Data, &afterData) != nil {
		t.Fatal("invalid account JSON")
	}
	if afterData["name"] != wantName {
		t.Fatalf("name = %v, want %q", afterData["name"], wantName)
	}
	beforeData["name"] = wantName
	if !reflect.DeepEqual(beforeData, afterData) {
		t.Fatalf("unexpected public JSON change: before=%+v after=%+v", beforeData, afterData)
	}
}

func TestMailNameRecoveryExplicitExactAccountAndGeneration(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g0At := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	g0, _ := StorageFixtureAt(t, d, purgeMailID, g0At)
	g0Scope := ExtensionInstallationScope(purgeMailID, g0At)
	if err := d.ReplaceMailAccountsScoped(ctx, g0Scope, []MailAccountRow{
		mailNameTestRow(t, "older-me", "me@example.com", "imap", "Older Me", "older-me-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g0, true); err != nil {
		t.Fatal(err)
	}
	g1At := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old-me", "me@example.com", "imap", "Old Me", "old-me-secret"),
		mailNameTestRow(t, "old-other", "other@example.com", "gmail", "Old Other", "old-other-secret"),
		mailNameTestRow(t, "old-alias", "plus+alias@example.com", "imap", "Alias Only", "old-alias-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutMailClientSettingScoped(ctx, g1Scope, "old-microsoft-client"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 4)
	var columns string
	if err := d.pool.QueryRow(ctx, `SELECT string_agg(column_name,',' ORDER BY ordinal_position)
		FROM information_schema.columns WHERE table_name='mail_name_recovery'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"id,", "password", "oauth", "data", "sync", "archive", "inbox"} {
		if strings.Contains(columns, forbidden) {
			t.Fatalf("forbidden snapshot column fragment %q in %s", forbidden, columns)
		}
	}

	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	current := mailNameTestRow(t, "new-me", "me@example.com", "imap", "New Me", "new-me-secret")
	other := mailNameTestRow(t, "new-unrelated", "someone@example.com", "imap", "Someone", "new-other-secret")
	alias := mailNameTestRow(t, "new-alias", "me+work@example.com", "imap", "Work Alias", "new-alias-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{current, other, alias}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutMailClientSettingScoped(ctx, g2Scope, "new-microsoft-client"); err != nil {
		t.Fatal(err)
	}
	view, err := d.DisplayNameRecoveryAccounts(ctx, g2)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Pending || len(view.Accounts) != 1 || view.Accounts[0].AccountID != "new-me" ||
		len(view.Accounts[0].Candidates) != 2 {
		t.Fatalf("owner candidates must be exact and explicit: %+v", view)
	}
	candidates := view.Accounts[0].Candidates
	if candidates[0].Generation != g0At.Format(time.RFC3339Nano) || candidates[0].DisplayName != "Older Me" ||
		candidates[1].Generation != g1At.Format(time.RFC3339Nano) || candidates[1].DisplayName != "Old Me" {
		t.Fatalf("candidate generations changed: %+v", candidates)
	}
	raw, _ := json.Marshal(view)
	for _, leaked := range []string{"older-me", "old-me", "other@example.com", "plus+alias", "old-me-secret", "older-me-secret", "old-microsoft-client"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("candidate view leaked %q: %s", leaked, raw)
		}
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-me", time.Time{}); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("implicit latest generation was accepted: %v", err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-me", g1At.Add(time.Minute)); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("unknown generation was accepted: %v", err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-unrelated", g1At); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("alias/unrelated account matched: %v", err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-alias", g1At); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("plus alias was treated as the same mailbox: %v", err)
	}
	requireMailNameUnchangedExceptName(t, d, g2Scope, "new-alias", alias, "Work Alias")
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-me", g1At); err != nil {
		t.Fatal(err)
	}
	requireMailNameUnchangedExceptName(t, d, g2Scope, "new-me", current, "Old Me")
	requireMailNameUnchangedExceptName(t, d, g2Scope, "new-unrelated", other, "Someone")
	if found, enc, err := d.MailClientSettingScoped(ctx, g2Scope); err != nil || !found || enc != "new-microsoft-client" {
		t.Fatalf("current Microsoft setting changed: %v %q %v", found, enc, err)
	}
	if found, enc, err := d.MailClientSettingScoped(ctx, g1Scope); err != nil || !found || enc != "old-microsoft-client" {
		t.Fatalf("old Microsoft setting was copied or removed: %v %q %v", found, enc, err)
	}
	requireMailNameSnapshotCount(t, d, 3)
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "new-me", g1At); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("consumed snapshot was reused: %v", err)
	}
	view, err = d.DisplayNameRecoveryAccounts(ctx, g2)
	if err != nil || len(view.Accounts) != 1 || len(view.Accounts[0].Candidates) != 1 ||
		view.Accounts[0].Candidates[0].Generation != g0At.Format(time.RFC3339Nano) {
		t.Fatalf("restoring one generation consumed another: %+v %v", view, err)
	}
}

func TestMailNameRecoveryRejectsChangedProviderAndAmbiguousCurrentAccount(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g1At := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old", "same@example.com", "imap", "Old Name", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	current := mailNameTestRow(t, "current", "same@example.com", "imap", "Current", "current-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{current}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET market_key='different-signer' WHERE id=$1`, purgeMailID); err != nil {
		t.Fatal(err)
	}
	view, err := d.DisplayNameRecoveryAccounts(ctx, g2)
	if err != nil {
		t.Fatal(err)
	}
	if view.Pending || len(view.Accounts) != 0 {
		t.Fatalf("changed provider enumerated old names: %+v", view)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "current", g1At); !errors.Is(err, ErrMailNameRecoveryChanged) {
		t.Fatalf("changed provider restored: %v", err)
	}
	requireMailNameUnchangedExceptName(t, d, g2Scope, "current", current, "Current")
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET market_key=$2 WHERE id=$1`, purgeMailID, g2.MarketKey); err != nil {
		t.Fatal(err)
	}
	// Mail normalizes addresses before insert. A case-variant duplicate can only arise from direct DB corruption;
	// fail closed instead of choosing one of two current identities.
	duplicate := mailNameTestRow(t, "current-two", "SAME@example.com", "imap", "Duplicate", "duplicate-secret")
	if _, err := d.pool.Exec(ctx, `INSERT INTO mail_accounts_scoped (installation_scope,id,email,data,password_enc)
		VALUES ($1,$2,$3,$4,$5)`, g2Scope, duplicate.ID, duplicate.Email, duplicate.Data, duplicate.PasswordEnc); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "current", g1At); !errors.Is(err, ErrMailNameRecoveryAmbiguous) {
		t.Fatalf("ambiguous current account restored: %v", err)
	}
	requireMailNameSnapshotCount(t, d, 1)
}

func TestMailNameRecoveryRequiresRetainedSourceAccount(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	firstAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	first, _ := StorageFixtureAt(t, d, purgeMailID, firstAt)
	firstScope := ExtensionInstallationScope(purgeMailID, firstAt)
	if err := d.ReplaceMailAccountsScoped(ctx, firstScope, []MailAccountRow{
		mailNameTestRow(t, "old", "same@example.com", "imap", "Old Display Name", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, first, true); err != nil {
		t.Fatal(err)
	}

	secondAt := firstAt.Add(time.Hour)
	second, _ := StorageFixtureAt(t, d, purgeMailID, secondAt)
	secondScope := ExtensionInstallationScope(purgeMailID, secondAt)
	current := mailNameTestRow(t, "current", "same@example.com", "imap", "Current Name", "current-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, secondScope, []MailAccountRow{current}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM mail_accounts_scoped WHERE installation_scope=$1`, firstScope); err != nil {
		t.Fatal(err)
	}

	view, err := d.DisplayNameRecoveryAccounts(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Accounts) != 0 || view.Pending {
		t.Fatalf("orphan snapshot remained enumerable: %+v", view)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, second, current.ID, firstAt); !errors.Is(err, ErrMailNameRecoveryMissing) {
		t.Fatalf("orphan snapshot restore error = %v, want missing", err)
	}
	requireMailNameUnchangedExceptName(t, d, secondScope, current.ID, current, "Current Name")
}

func TestMailNameRecoveryTwoAccountsRemainIndependent(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g1At := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old-one", "one@example.com", "imap", "Old One", "old-one-secret"),
		mailNameTestRow(t, "old-two", "two@example.com", "gmail", "Old Two", "old-two-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}

	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	one := mailNameTestRow(t, "current-one", "ONE@example.com", "imap", "Current One", "current-one-secret")
	two := mailNameTestRow(t, "current-two", "two@example.com", "gmail", "Current Two", "current-two-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{one, two}); err != nil {
		t.Fatal(err)
	}
	view, err := d.DisplayNameRecoveryAccounts(ctx, g2)
	if err != nil || len(view.Accounts) != 2 || view.Pending {
		t.Fatalf("two current accounts: %+v %v", view, err)
	}
	for _, account := range view.Accounts {
		if len(account.Candidates) != 1 || account.Candidates[0].Generation != g1At.Format(time.RFC3339Nano) {
			t.Fatalf("wrong independent candidates: %+v", account)
		}
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "current-two", g1At); err != nil {
		t.Fatal(err)
	}
	requireMailNameUnchangedExceptName(t, d, g2Scope, "current-two", two, "Old Two")
	requireMailNameUnchangedExceptName(t, d, g2Scope, "current-one", one, "Current One")
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "current-one", g1At); err != nil {
		t.Fatal(err)
	}
	requireMailNameUnchangedExceptName(t, d, g2Scope, "current-one", one, "Old One")
	requireMailNameSnapshotCount(t, d, 0)
	view, err = d.DisplayNameRecoveryAccounts(ctx, g2)
	if err != nil || view.Pending || len(view.Accounts) != 0 {
		t.Fatalf("matched snapshots still wait for verification: %+v %v", view, err)
	}
}

func TestMailNameRecoveryRejectsForgedSnapshotAndCurrentLogin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, d *DB, g1At, g2At time.Time, g2Scope string)
	}{
		{name: "provider", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET provider='forged-provider'`)
		}},
		{name: "version-major", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET version='99.0.0'`)
		}},
		{name: "scope", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET installation_scope='mail@forged'`)
		}},
		{name: "storage-key", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET storage_key='forged-key'`)
		}},
		{name: "extension-key", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET extension_key='forged-mail'`)
		}},
		{name: "installed-at", mutate: func(t *testing.T, d *DB, g1At, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET installed_at=$1`, g1At.Add(time.Microsecond))
		}},
		{name: "future-generation", mutate: func(t *testing.T, d *DB, _, g2At time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET installed_at=$1`, g2At.Add(time.Hour))
		}},
		{name: "mail-provider", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET mail_provider='gmail'`)
		}},
		{name: "normalized-email", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET email_normalized='alias+other@example.com'`)
		}},
		{name: "control-character-name", mutate: func(t *testing.T, d *DB, _, _ time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET display_name=E'Bad\nName'`)
		}},
		{name: "same-as-current-generation", mutate: func(t *testing.T, d *DB, _, g2At time.Time, _ string) {
			execMailNameTestSQL(t, d, `UPDATE mail_name_recovery SET installed_at=$1`, g2At)
		}},
		{name: "current-not-ok", mutate: func(t *testing.T, d *DB, _, _ time.Time, scope string) {
			execMailNameTestSQL(t, d, `UPDATE mail_accounts_scoped SET data=jsonb_set(data,'{status}','"error"') WHERE installation_scope=$1`, scope)
		}},
		{name: "current-signed-out", mutate: func(t *testing.T, d *DB, _, _ time.Time, scope string) {
			execMailNameTestSQL(t, d, `UPDATE mail_accounts_scoped SET password_enc='',oauth_enc='' WHERE installation_scope=$1`, scope)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d := newScopedMailDB(t)
			g1At := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
			g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
			g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
			if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
				mailNameTestRow(t, "old", "same@example.com", "imap", "Recoverable Old Name", "old-secret"),
			}); err != nil {
				t.Fatal(err)
			}
			if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
				t.Fatal(err)
			}
			g2At := g1At.Add(time.Hour)
			g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
			g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
			current := mailNameTestRow(t, "current", "same@example.com", "imap", "Current Name", "current-secret")
			if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{current}); err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, d, g1At, g2At, g2Scope)

			view, err := d.DisplayNameRecoveryAccounts(ctx, g2)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.Accounts) != 0 {
				t.Fatalf("forged or signed-out identity enumerated a candidate: %+v", view.Accounts)
			}
			raw, _ := json.Marshal(view)
			if strings.Contains(string(raw), "Recoverable Old Name") {
				t.Fatalf("rejected snapshot leaked its display name: %s", raw)
			}
			if err := d.RestoreDisplayNameRecovery(ctx, g2, "current", g1At); err == nil ||
				!errors.Is(err, ErrMailNameRecoveryMissing) && !errors.Is(err, ErrMailNameRecoveryChanged) {
				t.Fatalf("forged restore result: %v", err)
			}
			afterMutation, err := d.MailAccountsScoped(ctx, g2Scope)
			if err != nil || len(afterMutation) != 1 {
				t.Fatalf("read mutated current account: %+v %v", afterMutation, err)
			}
			requireMailNameUnchangedExceptName(t, d, g2Scope, "current", afterMutation[0], "Current Name")
		})
	}
}

func execMailNameTestSQL(t *testing.T, d *DB, query string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestMailNameRecoveryPurgeScopesAndGlobalRows(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{
		mailNameTestRow(t, "global", "global@example.com", "imap", "Global Legacy", "global-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	g1At := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old", "scoped@example.com", "imap", "Scoped Old", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g1, "old", g1At); err == nil {
		t.Fatal("uninstalled generation restored itself")
	}
	owner := extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: g1At}
	if purged, err := d.PurgeRetainedSpace(ctx, owner, "settings", func(string) error { return nil }); err != nil || !purged {
		t.Fatalf("generation purge: %v %v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 0)
	if rows, err := d.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "global-secret" {
		t.Fatalf("global legacy row changed by scoped purge: %+v %v", rows, err)
	}

	seedGeneration := func(at time.Time, email string) extension.Record {
		row, _ := StorageFixtureAt(t, d, purgeMailID, at)
		scope := ExtensionInstallationScope(purgeMailID, at)
		if err := d.ReplaceMailAccountsScoped(ctx, scope, []MailAccountRow{
			mailNameTestRow(t, "id-"+strconv.FormatInt(at.UnixNano(), 10), email, "imap", "Name", "secret"),
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
			t.Fatal(err)
		}
		return row
	}
	g2At := g1At.Add(2 * time.Hour)
	seedGeneration(g2At, "two@example.com")
	requireMailNameSnapshotCount(t, d, 1)

	// Consume g2's retained settings through the real compatible reinstall path before retaining g3.
	g3At := g2At.Add(time.Hour)
	g3, _ := StorageFixtureAt(t, d, purgeMailID, g3At)
	g3Scope := ExtensionInstallationScope(purgeMailID, g3At)
	if err := d.ReplaceMailAccountsScoped(ctx, g3Scope, []MailAccountRow{
		mailNameTestRow(t, "three", "three@example.com", "imap", "Three", "three-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g3, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 2)
	if err := d.DeleteExtensionRecordRetainingData(ctx, g3, false); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("same generation was uninstalled twice: %v", err)
	}

	if _, err := d.pool.Exec(ctx, `INSERT INTO mail_name_recovery
		(storage_key,extension_key,installation_scope,installed_at,provider,version,email_normalized,mail_provider,display_name)
		VALUES ('other-key','other-extension','other-key@2000000','2026-12-31T10:00:00Z','other-provider','1.0.0','other@example.com','imap','Other')`); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 3)

	if purged, err := d.PurgeExtensionRetention(ctx, purgeMailID, nil, func(string) error { return nil }); err != nil || !purged {
		t.Fatalf("full retention purge: %v %v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	var otherSnapshots int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM mail_name_recovery WHERE storage_key='other-key'`).Scan(&otherSnapshots); err != nil || otherSnapshots != 1 {
		t.Fatalf("another stable key was purged: %d %v", otherSnapshots, err)
	}
	if rows, err := d.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "global-secret" {
		t.Fatalf("full purge touched global row: %+v %v", rows, err)
	}
}

func TestMailNameRecoveryNeverBackfillsLegacyOrBuiltinHistory(t *testing.T) {
	for _, kind := range []string{"verified-predecessor", "bare-predecessor", "builtin"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			d := newScopedMailDB(t)
			at := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
			row, _ := StorageFixtureAt(t, d, purgeMailID, at)
			row.Origin = "market:official/mail"
			row.MarketKey = extension.Official.SigningKey
			row.BuiltinPredecessor = kind != "builtin"
			row.Source = extension.SourceInstalled
			if kind == "builtin" {
				row.Source = extension.SourceBuiltin
				row.BuiltinPredecessor = false
			}
			if _, err := d.pool.Exec(ctx, `UPDATE plugins SET source=$2,origin=$3,market_key=$4,builtin_predecessor=$5,
				legacy_data_owner=$6 WHERE id=$1`, purgeMailID, row.Source, row.Origin, row.MarketKey,
				row.BuiltinPredecessor, kind == "verified-predecessor"); err != nil {
				t.Fatal(err)
			}
			if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{
				mailNameTestRow(t, "global-old", "same@example.com", "imap", "Global Old", "global-secret"),
			}); err != nil {
				t.Fatal(err)
			}
			scope := ExtensionInstallationScope(purgeMailID, at)
			if err := d.ReplaceMailAccountsScoped(ctx, scope, []MailAccountRow{
				mailNameTestRow(t, "scoped-old", "scoped@example.com", "imap", "Scoped Old", "scoped-secret"),
			}); err != nil {
				t.Fatal(err)
			}
			if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
				t.Fatal(err)
			}
			wantSnapshots := 0
			if kind == "bare-predecessor" {
				// The bare bit proves no global ownership. Its own accurately scoped package rows still have package
				// provenance, but the global-only account below must never be backfilled into this or any later generation.
				wantSnapshots = 1
			}
			requireMailNameSnapshotCount(t, d, wantSnapshots)

			nextAt := at.Add(time.Hour)
			next := row
			next.InstalledAt, next.UpdatedAt = nextAt, nextAt
			next.NewInstallation = true
			next.ExpectedRetention = time.Time{}
			if err := d.PrepareExtensionReinstall(ctx, &next); err != nil {
				t.Fatal(err)
			}
			if err := d.PutExtension(ctx, next); err != nil {
				t.Fatal(err)
			}
			nextScope := ExtensionInstallationScope(purgeMailID, nextAt)
			if err := d.ReplaceMailAccountsScoped(ctx, nextScope, []MailAccountRow{
				mailNameTestRow(t, "current", "same@example.com", "imap", "Current", "current-secret"),
			}); err != nil {
				t.Fatal(err)
			}
			view, err := d.DisplayNameRecoveryAccounts(ctx, next)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.Accounts) != 0 || kind != "bare-predecessor" && view.Pending {
				t.Fatalf("global address was backfilled or matched an unrelated scoped snapshot: %+v", view)
			}
			if err := d.RestoreDisplayNameRecovery(ctx, next, "current", at); !errors.Is(err, ErrMailNameRecoveryMissing) {
				t.Fatalf("legacy/builtin generation was restorable: %v", err)
			}
			requireMailNameUnchangedExceptName(t, d, nextScope, "current", mailNameTestRow(t, "current", "same@example.com", "imap", "Current", "current-secret"), "Current")
			if rows, err := d.MailAccounts(ctx); err != nil || len(rows) != 1 || rows[0].PasswordEnc != "global-secret" {
				t.Fatalf("global legacy account changed: %+v %v", rows, err)
			}
		})
	}
}

func TestMailNameRecoveryRetainSkipsUnprovableAccountsWithoutBlockingUninstall(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	at := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	row, _ := StorageFixtureAt(t, d, purgeMailID, at)
	scope := ExtensionInstallationScope(purgeMailID, at)
	valid := mailNameTestRow(t, "valid", "valid@example.com", "imap", "Valid", "valid-secret")
	emptyEmail := mailNameTestRow(t, "empty-email", "", "imap", "Empty", "empty-secret")
	mismatch := mailNameTestRow(t, "mismatch", "row@example.com", "imap", "Mismatch", "mismatch-secret")
	var mismatchData map[string]any
	if err := json.Unmarshal(mismatch.Data, &mismatchData); err != nil {
		t.Fatal(err)
	}
	mismatchData["email"] = "json@example.com"
	mismatch.Data, _ = json.Marshal(mismatchData)
	if err := d.ReplaceMailAccountsScoped(ctx, scope, []MailAccountRow{valid, emptyEmail, mismatch}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	var email, name string
	if err := d.pool.QueryRow(ctx, `SELECT email_normalized,display_name FROM mail_name_recovery`).Scan(&email, &name); err != nil {
		t.Fatal(err)
	}
	if email != "valid@example.com" || name != "Valid" {
		t.Fatalf("wrong retained snapshot: %q %q", email, name)
	}
	if rows, err := d.MailAccountsScoped(ctx, scope); err != nil || len(rows) != 3 {
		t.Fatalf("unprovable source rows were removed: %+v %v", rows, err)
	}
}

func TestMailNameRecoveryNoDataUninstallAndSingleGenerationPurge(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g1At := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(purgeMailID, g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old-one", "one@example.com", "imap", "Old One", "old-one-secret"),
		mailNameTestRow(t, "old-two", "two@example.com", "imap", "Old Two", "old-two-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 2)

	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{
		mailNameTestRow(t, "current-one", "one@example.com", "imap", "Current One", "current-one-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	// Compatible reinstall consumed G1's retained-settings row. The name snapshots still identify its stable key.
	if exists, err := d.RetainedSlotExists(ctx, purgeMailID); err != nil || exists {
		t.Fatalf("G1 settings were not consumed: exists=%v err=%v", exists, err)
	}
	owner := extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: g1At}
	if purged, err := d.PurgeRetainedSpace(ctx, owner, "settings", func(string) error { return nil }); err != nil || !purged {
		t.Fatalf("snapshot-only generation purge: purged=%v err=%v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 0)
	if rows, err := d.MailAccountsScoped(ctx, g1Scope); err != nil || len(rows) != 0 {
		t.Fatalf("G1 accounts survived explicit purge: %+v %v", rows, err)
	}
	if rows, err := d.MailAccountsScoped(ctx, g2Scope); err != nil || len(rows) != 1 {
		t.Fatalf("G2 current accounts changed by G1 purge: %+v %v", rows, err)
	}
	if purged, err := d.PurgeRetainedSpace(ctx, owner, "settings", func(string) error { return nil }); err != nil || purged {
		t.Fatalf("repeated purge reported work: purged=%v err=%v", purged, err)
	}

	if err := d.DeleteExtensionRecordRetainingData(ctx, g2, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	g3At := g2At.Add(time.Hour)
	g3, _ := StorageFixtureAt(t, d, purgeMailID, g3At)
	g3Scope := ExtensionInstallationScope(purgeMailID, g3At)
	if err := d.ReplaceMailAccountsScoped(ctx, g3Scope, []MailAccountRow{
		mailNameTestRow(t, "current-three", "three@example.com", "imap", "Current Three", "current-three-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g3, false); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 0)
	for _, scope := range []string{g1Scope, g2Scope, g3Scope} {
		if rows, err := d.MailAccountsScoped(ctx, scope); err != nil || len(rows) != 0 {
			t.Fatalf("keep_data=0 left accounts in %s: %+v %v", scope, rows, err)
		}
	}
}

func TestMailNameRecoverySettingsPurgeWaitsForRetainedSpace(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	at := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	row, scope := StorageFixtureAt(t, d, purgeMailID, at)
	mailScope := ExtensionInstallationScope(purgeMailID, at)
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("business-data")); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, mailScope, []MailAccountRow{
		mailNameTestRow(t, "old", "same@example.com", "imap", "Old Name", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	owner := extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: at}
	purged, err := d.PurgeRetainedSpace(ctx, owner, "settings", func(string) error { return nil })
	if err != nil || purged {
		t.Fatalf("settings purge bypassed the retained-space guard: purged=%v err=%v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	if rows, err := d.MailAccountsScoped(ctx, mailScope); err != nil || len(rows) != 1 {
		t.Fatalf("blocked settings purge deleted Mail rows: %+v %v", rows, err)
	}
	if exists, err := d.RetainedSlotExists(ctx, purgeMailID); err != nil || !exists {
		t.Fatalf("retained settings were removed: exists=%v err=%v", exists, err)
	}
}

func TestMailNameRecoverySpacePurgeWaitsForEveryRetainedSpace(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	at := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	row, scope := StorageFixtureAt(t, d, purgeMailID, at)
	mailScope := ExtensionInstallationScope(purgeMailID, at)
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("first-space")); err != nil {
		t.Fatal(err)
	}
	secondSource := NewFixtureStorageID(91)
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces
		(id,extension_key,retained,installed_at,retained_installed_at,retired_at,state)
		VALUES($1,$2,true,NULL,$3,$3,'{}')`, secondSource, purgeMailID, at); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceMailAccountsScoped(ctx, mailScope, []MailAccountRow{
		mailNameTestRow(t, "old", "same@example.com", "imap", "Old Name", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	var firstSource string
	if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces
		WHERE extension_key=$1 AND retained_installed_at=$2 AND id<>$3`, purgeMailID, at, secondSource).Scan(&firstSource); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE extension_storage_spaces
		SET retained_installed_at=NULL,retired_at=$2 WHERE id=$1`, firstSource, at); err != nil {
		t.Fatal(err)
	}

	owner := extension.StorageScope{PublicID: purgeMailID, Owner: true, InstalledAt: at}
	purged, err := d.PurgeRetainedSpace(ctx, owner, firstSource, func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("first retained space purge: purged=%v err=%v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	if rows, err := d.MailAccountsScoped(ctx, mailScope); err != nil || len(rows) != 1 {
		t.Fatalf("one remaining retained space allowed Mail deletion: %+v %v", rows, err)
	}

	purged, err = d.PurgeRetainedSpace(ctx, owner, secondSource, func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("last retained space purge: purged=%v err=%v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 0)
	if rows, err := d.MailAccountsScoped(ctx, mailScope); err != nil || len(rows) != 0 {
		t.Fatalf("last retained space purge left Mail rows: %+v %v", rows, err)
	}
}

func TestMailNameRecoveryFullPurgeUsesStableKeyAcrossPublicRename(t *testing.T) {
	ctx := t.Context()
	d := newScopedMailDB(t)
	g1At := time.Date(2026, 12, 31, 13, 0, 0, 0, time.UTC)
	g1, _ := StorageFixtureAt(t, d, purgeMailID, g1At)
	g1Scope := ExtensionInstallationScope(g1.StorageKey(), g1At)
	if err := d.ReplaceMailAccountsScoped(ctx, g1Scope, []MailAccountRow{
		mailNameTestRow(t, "old", "same@example.com", "imap", "Old Name", "old-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, g1, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 1)

	g2At := g1At.Add(time.Hour)
	g2, _ := StorageFixtureAt(t, d, purgeMailID, g2At)
	g2Scope := ExtensionInstallationScope(purgeMailID, g2At)
	if err := d.ReplaceMailAccountsScoped(ctx, g2Scope, []MailAccountRow{
		mailNameTestRow(t, "current", "same@example.com", "imap", "Current Name", "current-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET public_id='mail-renamed' WHERE id=$1`, g2.StorageKey()); err != nil {
		t.Fatal(err)
	}
	g2.StorageID = purgeMailID
	g2.ID = "mail-renamed"
	if _, err := d.DisplayNameRecoveryAccounts(ctx, g2); !errors.Is(err, ErrMailNameRecoveryChanged) {
		t.Fatalf("renamed installation enumerated old names: %v", err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, g2, "current", g1At); !errors.Is(err, ErrMailNameRecoveryChanged) {
		t.Fatalf("renamed installation restored an old name: %v", err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	if err := d.DeleteExtensionRecordRetainingData(ctx, g2, true); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 1)
	purged, err := d.PurgeExtensionRetention(ctx, "mail-renamed", nil, func(string) error { return nil })
	if err != nil || !purged {
		t.Fatalf("full purge through the current public ID: purged=%v err=%v", purged, err)
	}
	requireMailNameSnapshotCount(t, d, 0)
	for _, scope := range []string{g1Scope, g2Scope} {
		if rows, err := d.MailAccountsScoped(ctx, scope); err != nil || len(rows) != 0 {
			t.Fatalf("full purge left accounts in %s: %+v %v", scope, rows, err)
		}
	}
}
