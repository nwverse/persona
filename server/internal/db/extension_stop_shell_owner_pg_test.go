package db

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/mailwire"
)

func stopShellOwnerManifest(t *testing.T, id, version string) []byte {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(orphanTestManifest(t, id, version), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["permissions"] = map[string]any{}
	delete(manifest, "secrets")
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newStopShellOwnerRegistry(t *testing.T, d *DB, root, id string, raw []byte, defaultEnabled bool) *extension.Registry {
	t.Helper()
	builtin, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(root, &planTestStore{DB: d}, planTestSealer{}, 202611100000)
	reg.AllowBuiltinHandoff(id)
	if id == "mail" {
		err = reg.AddStandardBuiltin(builtin, defaultEnabled, nil)
	} else {
		err = reg.AddBuiltin(builtin, t.TempDir(), defaultEnabled)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func stopShellMailRow(id, email, secret string) MailAccountRow {
	data, _ := json.Marshal(map[string]any{"id": id, "email": email, "provider": "imap", "name": id})
	return MailAccountRow{ID: id, Email: email, Data: data, PasswordEnc: secret}
}

func requireGlobalMailCount(t *testing.T, d *DB, want int) {
	t.Helper()
	rows, err := d.MailAccounts(t.Context())
	if err != nil || len(rows) != want {
		t.Fatalf("global mail rows = %d, want %d: %v", len(rows), want, err)
	}
}

func TestStopShellReinstallKeepsMailScopedOwnership(t *testing.T) {
	for _, keepData := range []bool{true, false} {
		t.Run(map[bool]string{true: "keep_data", false: "delete_data"}[keepData], func(t *testing.T) {
			ctx := t.Context()
			d := open(t)
			const id = "mail"
			root := t.TempDir()
			raw := stopShellOwnerManifest(t, id, "9.0.0")
			pkg := stopShellOwnerManifest(t, id, "1.0.0")
			market := newOrphanTestMarket(t, true)
			market.upgrade = id

			reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
			pv, err := market.preview(t, reg, pkg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
				t.Fatal(err)
			}
			installed := reg.SnapshotExact(id).Record
			if installed.VerifiedLegacyDataOwner() {
				t.Fatal("memory-only built-in's first package handoff acquired global ownership")
			}
			// An owner write before uninstall advances the old installation revision. The replacement shell gets
			// its own revision and must still be recognizable as untouched.
			if _, err := d.pool.Exec(ctx, `UPDATE plugins SET updated_at=updated_at+interval '1 microsecond' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
			firstScope := ExtensionInstallationScope(id, installed.InstalledAt)
			if err := d.ReplaceMailAccountsScoped(ctx, firstScope, []MailAccountRow{
				stopShellMailRow("old-login", "same@example.com", "old-secret"),
			}); err != nil {
				t.Fatal(err)
			}
			if err := reg.Uninstall(ctx, id, keepData, "test"); err != nil {
				t.Fatal(err)
			}
			var stopped bool
			if err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM settings WHERE key=$1)`,
				builtinStopShellPrefix+id).Scan(&stopped); err != nil || !stopped {
				t.Fatalf("uninstall did not leave its stop-shell marker: %v", err)
			}

			reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
			shell := reg.SnapshotExact(id)
			if shell == nil || shell.Record.Source != extension.SourceBuiltin || shell.Record.Enabled || shell.Record.UpdatedAt.IsZero() {
				t.Fatalf("restart did not load the persisted disabled shell: %+v", shell)
			}
			pv, err = market.preview(t, reg, pkg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
				t.Fatal(err)
			}
			second := reg.SnapshotExact(id).Record
			if second.LegacyDataOwner || second.VerifiedLegacyDataOwner() || second.KeepsBuiltinDefaults() {
				t.Fatalf("stop-shell reinstall inherited predecessor ownership: %+v", second)
			}
			secondScope := ExtensionInstallationScope(id, second.InstalledAt)
			if secondScope == firstScope {
				t.Fatal("reinstall reused the old installation scope")
			}

			store, err := d.ForInstallation(secondScope)
			if err != nil {
				t.Fatal(err)
			}
			current := stopShellMailRow("new-login", "same@example.com", "new-secret")
			if err := store.ReplaceMailAccounts(ctx, []mailwire.AccountRow{current}); err != nil {
				t.Fatal(err)
			}
			rows, err := store.MailAccounts(ctx)
			if err != nil || len(rows) != 1 || rows[0].ID != current.ID || rows[0].PasswordEnc != current.PasswordEnc {
				t.Fatalf("new scoped login was not read back: %+v %v", rows, err)
			}
			requireGlobalMailCount(t, d, 0)
			oldRows, err := d.MailAccountsScoped(ctx, firstScope)
			if err != nil {
				t.Fatal(err)
			}
			if keepData && (len(oldRows) != 1 || oldRows[0].PasswordEnc != "old-secret") {
				t.Fatalf("retained old scoped account changed: %+v", oldRows)
			}
			if !keepData && len(oldRows) != 0 {
				t.Fatalf("delete-data uninstall left the old scope: %+v", oldRows)
			}
		})
	}
}

func TestStopShellMailNameRecoveryThroughRegistryAndPostgres(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "mail"
	root := t.TempDir()
	raw := stopShellOwnerManifest(t, id, "9.0.0")
	pkg := stopShellOwnerManifest(t, id, "1.0.0")
	market := newOrphanTestMarket(t, true)
	market.upgrade = id

	reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err := market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	first := reg.SnapshotExact(id).Record
	firstScope := ExtensionInstallationScope(id, first.InstalledAt)
	oldAccount := mailNameTestRow(t, "old-login", "same@example.com", "imap", "Old Display Name", "old-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, firstScope, []MailAccountRow{oldAccount}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	requireMailNameSnapshotCount(t, d, 1)

	reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err = market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	second := reg.SnapshotExact(id).Record
	if second.LegacyDataOwner || second.VerifiedLegacyDataOwner() {
		t.Fatalf("stop-shell reinstall acquired global ownership: %+v", second)
	}
	secondScope := ExtensionInstallationScope(id, second.InstalledAt)
	if secondScope == firstScope {
		t.Fatal("reinstall reused the old installation scope")
	}
	current := mailNameTestRow(t, "new-login", "same@example.com", "imap", "Current Name", "new-secret")
	if err := d.ReplaceMailAccountsScoped(ctx, secondScope, []MailAccountRow{current}); err != nil {
		t.Fatal(err)
	}

	view, err := d.DisplayNameRecoveryAccounts(ctx, second)
	if err != nil || len(view.Accounts) != 1 || len(view.Accounts[0].Candidates) != 1 ||
		view.Accounts[0].Candidates[0].DisplayName != "Old Display Name" {
		t.Fatalf("recovery view = %+v, err = %v", view, err)
	}
	if err := d.RestoreDisplayNameRecovery(ctx, second, current.ID, first.InstalledAt); err != nil {
		t.Fatal(err)
	}
	requireMailNameUnchangedExceptName(t, d, secondScope, current.ID, current, "Old Display Name")
	requireMailNameSnapshotCount(t, d, 0)
	oldRows, err := d.MailAccountsScoped(ctx, firstScope)
	if err != nil || len(oldRows) != 1 || oldRows[0].PasswordEnc != oldAccount.PasswordEnc {
		t.Fatalf("restore consumed or changed the old account row: %+v %v", oldRows, err)
	}
	requireGlobalMailCount(t, d, 0)
}

func TestStopShellReinstallDoesNotInheritBuiltinDefaults(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "voice"
	root := t.TempDir()
	raw := voiceOrphanManifest(t, id, "9.0.0", false)
	pkg := voiceOrphanManifest(t, id, "1.0.0", true)
	market := newOrphanTestMarket(t, true)
	market.upgrade = id

	reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err := market.preview(t, reg, pkg, "bin/voice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err = market.preview(t, reg, pkg, "bin/voice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	got := reg.SnapshotExact(id).Record
	if got.LegacyDataOwner || got.VerifiedLegacyDataOwner() || got.KeepsBuiltinDefaults() {
		t.Fatalf("non-mail stop-shell reinstall inherited defaults or ownership: %+v", got)
	}
}

func TestDefaultOffMemoryShellCanBeEnabledAfterUninstallWithoutRestart(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "voice"
	root := t.TempDir()
	raw := voiceOrphanManifest(t, id, "9.0.0", false)
	pkg := voiceOrphanManifest(t, id, "1.0.0", true)
	market := newOrphanTestMarket(t, true)
	market.upgrade = id

	reg := newStopShellOwnerRegistry(t, d, root, id, raw, false)
	pv, err := market.preview(t, reg, pkg, "bin/voice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if got := reg.SnapshotExact(id).Record; got.LegacyDataOwner || got.MemoryOnlyBuiltin() {
		t.Fatalf("default-off uninstall changed ownership or persisted-shell state: %+v", got)
	}
	if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	got := reg.SnapshotExact(id).Record
	if !got.Enabled || got.MemoryOnlyBuiltin() || got.LegacyDataOwner {
		t.Fatalf("default-off shell did not persist its first explicit enable: %+v", got)
	}
}

func TestGenuinePersistedBuiltinHandoffKeepsLegacyOwner(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "voice"
	at := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
	raw := voiceOrphanManifest(t, id, "9.0.0", false)
	_, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	row := extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "9.0.0", Manifest: raw,
		Enabled: false, InstalledAt: at, UpdatedAt: at, Config: json.RawMessage(`{}`)}
	row.NewInstallation = true
	if err := d.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	market := newOrphanTestMarket(t, true)
	market.upgrade = id
	reg := newStopShellOwnerRegistry(t, d, t.TempDir(), id, raw, true)
	pkg := voiceOrphanManifest(t, id, "1.0.0", true)
	pv, err := market.preview(t, reg, pkg, "bin/voice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	got := reg.SnapshotExact(id).Record
	if !got.LegacyDataOwner || !got.VerifiedLegacyDataOwner() || !got.KeepsBuiltinDefaults() {
		t.Fatalf("genuine persisted built-in lost first-handoff ownership: %+v", got)
	}
}

func TestAlreadyAffectedStopShellRowsStayOnVisibleGlobalStore(t *testing.T) {
	for _, reloggedIn := range []bool{false, true} {
		t.Run(map[bool]string{true: "global_account_present", false: "before_relogin"}[reloggedIn], func(t *testing.T) {
			ctx := t.Context()
			d := open(t)
			const id = "mail"
			root := t.TempDir()
			raw := stopShellOwnerManifest(t, id, "9.0.0")
			pkg := stopShellOwnerManifest(t, id, "1.0.0")
			market := newOrphanTestMarket(t, true)
			market.upgrade = id

			reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
			pv, err := market.preview(t, reg, pkg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
				t.Fatal(err)
			}
			scope := ExtensionInstallationScope(id, reg.SnapshotExact(id).Record.InstalledAt)
			if err := d.ReplaceMailAccountsScoped(ctx, scope, []MailAccountRow{
				stopShellMailRow("old-scoped", "same@example.com", "scoped-secret"),
			}); err != nil {
				t.Fatal(err)
			}

			// Recreate the durable state written by the defective v0.29/v0.30 reinstall:
			// a valid official successor carries the incorrect owner bit and the old receipt.
			if _, err = d.pool.Exec(ctx, `UPDATE plugins SET legacy_data_owner=true WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			if _, err = d.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,'true')
				ON CONFLICT (key) DO UPDATE SET value='true'`, builtinStopShellPrefix+id); err != nil {
				t.Fatal(err)
			}
			if reloggedIn {
				if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{
					stopShellMailRow("new-global", "same@example.com", "global-secret"),
				}); err != nil {
					t.Fatal(err)
				}
			}

			reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
			pkg = stopShellOwnerManifest(t, id, "2.0.0")
			pv, err = market.preview(t, reg, pkg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
				t.Fatal(err)
			}
			got := reg.SnapshotExact(id).Record
			if !got.LegacyDataOwner || !got.VerifiedLegacyDataOwner() {
				t.Fatalf("upgrade guessed a correction and changed global-store ownership: %+v", got)
			}
			if !reloggedIn {
				if err := d.ReplaceMailAccounts(ctx, []MailAccountRow{
					stopShellMailRow("post-fix-login", "same@example.com", "global-secret"),
				}); err != nil {
					t.Fatal(err)
				}
			}

			reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
			got = reg.SnapshotExact(id).Record
			if !got.LegacyDataOwner || !got.VerifiedLegacyDataOwner() {
				t.Fatalf("restart changed global-store ownership: %+v", got)
			}
			rows, err := d.MailAccounts(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatalf("global account became unavailable: %+v %v", rows, err)
			}
			wantID, wantSecret := "post-fix-login", "global-secret"
			if reloggedIn {
				wantID = "new-global"
			}
			if rows[0].ID != wantID || rows[0].PasswordEnc != wantSecret {
				t.Fatalf("global account changed: %+v", rows)
			}
			scoped, err := d.MailAccountsScoped(ctx, scope)
			if err != nil || len(scoped) != 1 || scoped[0].PasswordEnc != "scoped-secret" {
				t.Fatalf("old scoped data was moved or deleted: %+v %v", scoped, err)
			}
		})
	}
}
