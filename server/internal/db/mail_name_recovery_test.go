package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// mailNameStatusRow builds a current account row. A nil status omits the data.status field,
// mirroring rows written by Mail versions that predate the status normalization.
func mailNameStatusRow(t *testing.T, id, email, provider, name, secret string, status *string) testMailAccountRow {
	t.Helper()
	data := map[string]any{
		"id": id, "email": email, "name": name, "provider": provider, "auth": "password",
		"username": email, "imap_host": "imap.example.com", "imap_port": 993,
		"smtp_host": "smtp.example.com", "smtp_port": 465,
	}
	if status != nil {
		data["status"] = *status
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return testMailAccountRow{ID: id, Email: email, Data: raw, PasswordEnc: secret}
}

func mailNameStatusPtr(status string) *string { return &status }

// setupMailNameStatusRecovery keeps one older generation with a retained display name and a
// fresh current generation whose single account carries the given data.status representation.
func setupMailNameStatusRecovery(t *testing.T, status *string) (
	d *DB, current extension.Record, scope string, currentRow testMailAccountRow, oldAt time.Time,
) {
	t.Helper()
	ctx := t.Context()
	d = newScopedMailDB(t)

	oldAt = time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	old, _ := StorageFixtureAt(t, d, purgeMailID, oldAt)
	oldScope := ExtensionInstallationScope(purgeMailID, oldAt)
	oldRow := mailNameStatusRow(t, "old-me", "me@example.com", "imap", "Old Me", "old-me-secret",
		mailNameStatusPtr(mailNameRecoveryStatusOK))
	if err := testReplaceMailAccountsScoped(ctx, d, oldScope, []testMailAccountRow{oldRow}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, old, true); err != nil {
		t.Fatal(err)
	}

	currentAt := oldAt.Add(time.Hour)
	current, _ = StorageFixtureAt(t, d, purgeMailID, currentAt)
	scope = ExtensionInstallationScope(purgeMailID, currentAt)
	currentRow = mailNameStatusRow(t, "new-me", "me@example.com", "imap", "Current Me", "current-me-secret", status)
	if err := testReplaceMailAccountsScoped(ctx, d, scope, []testMailAccountRow{currentRow}); err != nil {
		t.Fatal(err)
	}
	return d, current, scope, currentRow, oldAt
}

func TestMailNameRecoveryMissingOrEmptyStatusIsOK(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status *string
	}{
		{name: "status omitted", status: nil},
		{name: "status empty string", status: mailNameStatusPtr("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, current, scope, currentRow, oldAt := setupMailNameStatusRecovery(t, tc.status)

			view, err := d.DisplayNameRecoveryAccounts(t.Context(), current)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.Accounts) != 1 || view.Accounts[0].AccountID != "new-me" ||
				len(view.Accounts[0].Candidates) != 1 ||
				view.Accounts[0].Candidates[0].DisplayName != "Old Me" {
				t.Fatalf("empty status must be treated as ready: %+v", view)
			}

			if err := d.RestoreDisplayNameRecovery(t.Context(), current, "new-me", oldAt); err != nil {
				t.Fatalf("restore with empty status rejected: %v", err)
			}
			requireMailNameUnchangedExceptName(t, d, scope, "new-me", currentRow, "Old Me")
		})
	}
}

func TestMailNameRecoveryRejectsNonOKStatus(t *testing.T) {
	for _, status := range []string{"error", "disabled"} {
		t.Run(status, func(t *testing.T) {
			d, current, scope, currentRow, oldAt := setupMailNameStatusRecovery(t, mailNameStatusPtr(status))

			view, err := d.DisplayNameRecoveryAccounts(t.Context(), current)
			if err != nil {
				t.Fatal(err)
			}
			if len(view.Accounts) != 0 {
				t.Fatalf("abnormal status %q must not list candidates: %+v", status, view.Accounts)
			}

			err = d.RestoreDisplayNameRecovery(t.Context(), current, "new-me", oldAt)
			if !errors.Is(err, ErrMailNameRecoveryChanged) {
				t.Fatalf("restore with status %q: want ErrMailNameRecoveryChanged, got %v", status, err)
			}
			requireMailNameUnchangedExceptName(t, d, scope, "new-me", currentRow, "Current Me")
		})
	}
}
