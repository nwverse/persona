//go:build !persona_without_mail && !persona_core_only

package mailhost_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/connector/accountstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/mailhost"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func recoveryStore(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	address, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	store, err := db.Open(ctx, address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return store
}

func putRecoveryRuntimeGeneration(t *testing.T, store *db.DB, at time.Time) extension.Record {
	t.Helper()
	row := extension.Record{
		ID: "mail", Source: extension.SourceInstalled, Origin: extension.MarketOrigin("example", "mail"),
		MarketKey: "mail-name-runtime-key", Version: "1.0.0", Manifest: json.RawMessage(`{"id":"mail"}`),
		Enabled: true, InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := store.PrepareExtensionReinstall(t.Context(), &row); err != nil {
		t.Fatal(err)
	}
	if err := store.PutExtension(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestRecoveryRuntimeReloadsOnlyNameFromScopedStore(t *testing.T) {
	ctx := t.Context()
	store := recoveryStore(t)
	mailStore := accountstore.NewFromDB(store)
	dir := t.TempDir()
	box := secretkey.NewWithFallback(dir + "/secret.key")

	firstAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	first := putRecoveryRuntimeGeneration(t, store, firstAt)
	firstScope := db.ExtensionInstallationScope(first.StorageKey(), firstAt)
	firstStore, err := mailStore.ForInstallation(firstScope)
	if err != nil {
		t.Fatal(err)
	}
	password, err := box.Seal("first-password")
	if err != nil {
		t.Fatal(err)
	}
	oldRow := recoveryRuntimeRow(t, "old-account", "same@example.com", "Old Display Name", password)
	if err := firstStore.ReplaceMailAccounts(ctx, []mailwire.AccountRow{oldRow}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteExtensionRecordRetainingData(ctx, first, true); err != nil {
		t.Fatal(err)
	}

	currentAt := firstAt.Add(time.Hour)
	current := putRecoveryRuntimeGeneration(t, store, currentAt)
	currentScope := db.ExtensionInstallationScope(current.StorageKey(), currentAt)
	currentStore, err := mailStore.ForInstallation(currentScope)
	if err != nil {
		t.Fatal(err)
	}
	currentPassword, err := box.Seal("current-password")
	if err != nil {
		t.Fatal(err)
	}
	currentRow := recoveryRuntimeRow(t, "current-account", "same@example.com", "Current Display Name", currentPassword)
	if err := currentStore.ReplaceMailAccounts(ctx, []mailwire.AccountRow{currentRow}); err != nil {
		t.Fatal(err)
	}

	loadName := func() string {
		t.Helper()
		result, err := mailhost.StoreCall(ctx, dir, currentStore, box, sdk.RuntimeConfig{}, "mailstore.load", nil, currentScope)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, ok := result.(sdk.AccountSnapshot)
		if !ok || len(snapshot.Rows) != 1 {
			t.Fatalf("runtime account snapshot: %#v", result)
		}
		var account mailwire.MailAccount
		if err := json.Unmarshal(snapshot.Rows[0].Data, &account); err != nil {
			t.Fatal(err)
		}
		return account.Name
	}
	if got := loadName(); got != "Current Display Name" {
		t.Fatalf("initial runtime name = %q", got)
	}

	if err := store.RestoreDisplayNameRecovery(ctx, current, "current-account", firstAt); err != nil {
		t.Fatal(err)
	}
	if got := loadName(); got != "Old Display Name" {
		t.Fatalf("reloaded runtime name = %q", got)
	}
	rows, err := mailStore.MailAccountsScoped(ctx, currentScope)
	if err != nil || len(rows) != 1 {
		t.Fatalf("current account rows after restore: %+v %v", rows, err)
	}
	if rows[0].ID != currentRow.ID || rows[0].Email != currentRow.Email || rows[0].PasswordEnc != currentRow.PasswordEnc {
		t.Fatalf("restore replaced account identity or credentials: before=%+v after=%+v", currentRow, rows[0])
	}
}

func recoveryRuntimeRow(t *testing.T, id, email, name, passwordEnc string) mailwire.AccountRow {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"id": id, "email": email, "name": name, "username": email, "provider": "imap",
		"auth": "password", "status": "ok",
	})
	if err != nil {
		t.Fatal(err)
	}
	return mailwire.AccountRow{ID: id, Email: email, Data: data, PasswordEnc: passwordEnc}
}
