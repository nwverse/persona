package db

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
)

// Transactional cleanup helpers for installation-scoped Mail tables, invoked from
// extension_storage.go inside the same transaction as uninstall or retention purge.
// Exported Mail account persistence lives in server/internal/connector/accountstore.

// deleteMailScopedScopes removes exactly the named installations from all Mail scoped tables. It runs in the
// same transaction as the owner-requested uninstall or retention delete and never touches the legacy global table.
func deleteMailScopedScopes(ctx context.Context, tx pgx.Tx, scopes []string) error {
	unique := make([]string, 0, len(scopes))
	seen := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		if scope == "" || seen[scope] {
			continue
		}
		seen[scope] = true
		unique = append(unique, scope)
	}
	if len(unique) == 0 {
		return nil
	}
	for _, query := range []string{
		`DELETE FROM mail_accounts_scoped WHERE installation_scope = ANY($1)`,
		`DELETE FROM mail_client_settings_scoped WHERE installation_scope = ANY($1)`,
		`DELETE FROM mail_name_recovery WHERE installation_scope = ANY($1)`,
	} {
		if _, err := tx.Exec(ctx, query, unique); err != nil {
			return err
		}
	}
	return nil
}

// deleteMailScopedStorageKeys removes every retained generation of the named stable storage keys. The prefix is
// matched on the exact key followed by the scope separator, so another key sharing a textual prefix is untouched.
func deleteMailScopedStorageKeys(ctx context.Context, tx pgx.Tx, keys []string) error {
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		for _, query := range []string{
			`DELETE FROM mail_accounts_scoped WHERE left(installation_scope, length($1) + 1) = $1 || '@'`,
			`DELETE FROM mail_client_settings_scoped WHERE left(installation_scope, length($1) + 1) = $1 || '@'`,
		} {
			if _, err := tx.Exec(ctx, query, key); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mail_name_recovery WHERE storage_key=$1`, key); err != nil {
			return err
		}
	}
	return nil
}

// mailUninstallStorageKeys returns the stable keys whose Mail generations an explicit keep_data=0 uninstall
// erases. StorageKey alone covers generations whose retained-settings row was already consumed by a compatible
// reinstall; the metadata lookup also covers a retained slot recorded under a different storage identity.
func mailUninstallStorageKeys(ctx context.Context, tx pgx.Tx, row extension.Record) ([]string, error) {
	keys := []string{row.StorageKey()}
	rows, err := tx.Query(ctx, `SELECT storage_id FROM extension_retained_settings WHERE extension_key=$1
		UNION SELECT plugin FROM extension_storage_spaces WHERE plugin IS NOT NULL AND extension_key=$1
		UNION SELECT storage_key FROM mail_name_recovery WHERE extension_key=$1`, row.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}
