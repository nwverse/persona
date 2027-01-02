package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/mailwire"
)

type testMailAccountRow = mailwire.AccountRow

func testMailAccounts(ctx context.Context, d *DB) ([]testMailAccountRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, email, data, password_enc, oauth_enc FROM mail_accounts ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (testMailAccountRow, error) {
		var m testMailAccountRow
		var data []byte
		err := r.Scan(&m.ID, &m.Email, &data, &m.PasswordEnc, &m.OAuthEnc)
		m.Data = data
		return m, err
	})
}

func testReplaceMailAccounts(ctx context.Context, d *DB, rows []testMailAccountRow) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
			if _, err := tx.Exec(ctx, `INSERT INTO mail_accounts (id, email, data, password_enc, oauth_enc) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (id) DO UPDATE SET email = $2, data = $3, password_enc = $4, oauth_enc = $5, updated_at = now()`,
				r.ID, r.Email, []byte(r.Data), r.PasswordEnc, r.OAuthEnc); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM mail_accounts WHERE NOT (id = ANY($1))`, ids)
		return err
	})
}

func testMailAccountsScoped(ctx context.Context, d *DB, scope string) ([]testMailAccountRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, email, data, password_enc, oauth_enc
		FROM mail_accounts_scoped WHERE installation_scope = $1 ORDER BY created_at, id`, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (testMailAccountRow, error) {
		var m testMailAccountRow
		var data []byte
		err := r.Scan(&m.ID, &m.Email, &data, &m.PasswordEnc, &m.OAuthEnc)
		m.Data = data
		return m, err
	})
}

func testReplaceMailAccountsScoped(ctx context.Context, d *DB, scope string, rows []testMailAccountRow) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.ID)
			if _, err := tx.Exec(ctx, `INSERT INTO mail_accounts_scoped
				(installation_scope, id, email, data, password_enc, oauth_enc)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (installation_scope, id) DO UPDATE SET
					email = EXCLUDED.email, data = EXCLUDED.data, password_enc = EXCLUDED.password_enc,
					oauth_enc = EXCLUDED.oauth_enc, updated_at = now()`,
				scope, r.ID, r.Email, []byte(r.Data), r.PasswordEnc, r.OAuthEnc); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM mail_accounts_scoped
			WHERE installation_scope = $1 AND NOT (id = ANY($2))`, scope, ids)
		return err
	})
}

func testMailClientSettingScoped(ctx context.Context, d *DB, scope string) (bool, string, error) {
	var enc string
	err := d.pool.QueryRow(ctx, `SELECT enc FROM mail_client_settings_scoped WHERE installation_scope = $1`, scope).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, enc, nil
}

func testPutMailClientSettingScoped(ctx context.Context, d *DB, scope, enc string) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO mail_client_settings_scoped (installation_scope, enc)
		VALUES ($1, $2)
		ON CONFLICT (installation_scope) DO UPDATE SET enc = EXCLUDED.enc, updated_at = now()`, scope, enc)
	return err
}
