// Package accountstore persists global and installation-scoped Mail account rows
// and scoped Microsoft client settings in PostgreSQL over the domain-neutral
// db.Executor seam.
//
//persona:layer application
package accountstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/mailwire"
)

// MailAccountRow is one account as the mail module persists it (mailwire.AccountRow).
type MailAccountRow = mailwire.AccountRow

// Store owns PostgreSQL persistence for mail_accounts, mail_accounts_scoped, and
// mail_client_settings_scoped without expanding *db.DB.
type Store struct {
	exec     db.Executor
	settings settingsStore
}

type settingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// MailAccountStore returns s itself so composite stores embedding *Store expose
// their accountstore handle cleanly to StoreOf without shadowing Setting/PutSetting.
func (s *Store) MailAccountStore() *Store { return s }

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement and
// transaction uses the guarded pool, role bulkheads, and manager writer-lease
// fence. Setting and PutSetting delegate to database so *Store satisfies
// mailwire.Store for legacy global Mail calls while failing closed with
// db.ErrNilExecutor on nil or detached *db.DB handles.
func NewFromDB(database *db.DB) *Store {
	s := New(db.NewExecutor(database))
	if database != nil {
		s.settings = database
	}
	return s
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, or db.Executor, adapts it to a *Store.
// Returns nil when raw cannot provide a mail account store.
func StoreOf(raw any) *Store {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		if v == nil {
			return nil
		}
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		if v == nil {
			return nil
		}
		return New(v)
	}
	if p, ok := raw.(interface{ MailAccountStore() *Store }); ok {
		return p.MailAccountStore()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		s := New(exec)
		if st, ok := raw.(settingsStore); ok {
			s.settings = st
		}
		return s
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T, else adapts raw via
// StoreOf and asserts T on the resulting *Store. It preserves custom test fakes
// and wrappers while seamlessly adapting raw *db.DB / db.SQLHandle stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v, true
		}
	}
	return zero, false
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	switch h := s.exec.(type) {
	case db.SQLHandle:
		if !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return h, nil
	case *db.SQLHandle:
		if h == nil || !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	default:
		return s.exec, nil
	}
}

func checkMailInstallationScope(scope string) error {
	if scope == "" {
		return errors.New("mail: empty installation scope")
	}
	return nil
}

// Setting delegates legacy global Mail settings (such as mail.microsoft_client)
// to the underlying *db.DB when constructed via NewFromDB or a settings-capable
// executor, failing closed with db.ErrNilExecutor when the executor is nil or
// detached.
func (s *Store) Setting(ctx context.Context, key string, out any) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	if s.settings != nil {
		return s.settings.Setting(ctx, key, out)
	}
	var raw []byte
	err = exec.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

// PutSetting delegates legacy global Mail settings writes to the underlying
// *db.DB when constructed via NewFromDB or a settings-capable executor, failing
// closed with db.ErrNilExecutor when the executor is nil or detached.
func (s *Store) PutSetting(ctx context.Context, key string, v any) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if s.settings != nil {
		return s.settings.PutSetting(ctx, key, v)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, raw)
	return err
}

var _ mailwire.Store = (*Store)(nil)

// MailAccounts returns all legacy global mail_accounts rows ordered by created_at.
func (s *Store) MailAccounts(ctx context.Context) ([]MailAccountRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT id, email, data, password_enc, oauth_enc FROM mail_accounts ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MailAccountRow, error) {
		var m MailAccountRow
		var data []byte
		err := r.Scan(&m.ID, &m.Email, &data, &m.PasswordEnc, &m.OAuthEnc)
		m.Data = data
		return m, err
	})
}

// ReplaceMailAccounts makes the table equal to rows (the mail package always saves its whole account set).
func (s *Store) ReplaceMailAccounts(ctx context.Context, rows []MailAccountRow) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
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

// MailAccountsScoped returns one installation's accounts, never another scope's or the legacy global rows.
func (s *Store) MailAccountsScoped(ctx context.Context, scope string) ([]MailAccountRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if err := checkMailInstallationScope(scope); err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT id, email, data, password_enc, oauth_enc
		FROM mail_accounts_scoped WHERE installation_scope = $1 ORDER BY created_at, id`, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MailAccountRow, error) {
		var m MailAccountRow
		var data []byte
		err := r.Scan(&m.ID, &m.Email, &data, &m.PasswordEnc, &m.OAuthEnc)
		m.Data = data
		return m, err
	})
}

// ReplaceMailAccountsScoped makes exactly this installation's rows equal to rows. Every statement names the scope,
// so an empty set cannot delete another installation's accounts or the legacy table.
func (s *Store) ReplaceMailAccountsScoped(ctx context.Context, scope string, rows []MailAccountRow) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if err := checkMailInstallationScope(scope); err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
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

// MailClientSettingScoped returns one installation's Microsoft client ciphertext. found reports whether the setting
// row exists even when its enc value is empty, matching the global settings row's semantics.
func (s *Store) MailClientSettingScoped(ctx context.Context, scope string) (found bool, enc string, err error) {
	exec, err := s.executor()
	if err != nil {
		return false, "", err
	}
	if err := checkMailInstallationScope(scope); err != nil {
		return false, "", err
	}
	err = exec.QueryRow(ctx, `SELECT enc FROM mail_client_settings_scoped WHERE installation_scope = $1`, scope).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, enc, nil
}

// PutMailClientSettingScoped writes only this installation's Microsoft client ciphertext.
func (s *Store) PutMailClientSettingScoped(ctx context.Context, scope, enc string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if err := checkMailInstallationScope(scope); err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO mail_client_settings_scoped (installation_scope, enc)
		VALUES ($1, $2)
		ON CONFLICT (installation_scope) DO UPDATE SET enc = EXCLUDED.enc, updated_at = now()`, scope, enc)
	return err
}

// ForInstallation returns the existing Mail store surface bound to one host-derived installation scope. Passing it
// to mailhost.StoreCall keeps the account and Microsoft setting methods unchanged while every query stays scoped.
func (s *Store) ForInstallation(scope string) (mailwire.Store, error) {
	if _, err := s.executor(); err != nil {
		return nil, err
	}
	if err := checkMailInstallationScope(scope); err != nil {
		return nil, err
	}
	return &mailInstallationStore{store: s, scope: scope}, nil
}

type mailInstallationStore struct {
	store *Store
	scope string
}

var _ mailwire.Store = (*mailInstallationStore)(nil)

func (s *mailInstallationStore) MailAccounts(ctx context.Context) ([]mailwire.AccountRow, error) {
	return s.store.MailAccountsScoped(ctx, s.scope)
}

func (s *mailInstallationStore) ReplaceMailAccounts(ctx context.Context, rows []mailwire.AccountRow) error {
	return s.store.ReplaceMailAccountsScoped(ctx, s.scope, rows)
}

func (s *mailInstallationStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key != mailwire.MicrosoftClientSetting {
		return false, errors.New("unknown mail setting")
	}
	found, enc, err := s.store.MailClientSettingScoped(ctx, s.scope)
	if err != nil || !found {
		return false, err
	}
	raw, err := json.Marshal(struct {
		Enc string `json:"enc"`
	}{Enc: enc})
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *mailInstallationStore) PutSetting(ctx context.Context, key string, v any) error {
	if key != mailwire.MicrosoftClientSetting {
		return errors.New("unknown mail setting")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var setting struct {
		Enc string `json:"enc"`
	}
	if err := json.Unmarshal(raw, &setting); err != nil {
		return err
	}
	return s.store.PutMailClientSettingScoped(ctx, s.scope, setting.Enc)
}
