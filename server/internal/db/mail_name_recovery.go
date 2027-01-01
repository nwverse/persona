package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
)

// MailNameRecoveryAccount is one currently authenticated mailbox and the old display names that
// match its exact normalized address and provider. The current email is owner-only input; old email
// addresses never appear in this projection.
type MailNameRecoveryAccount struct {
	AccountID  string                      `json:"account_id"`
	Email      string                      `json:"email"`
	Provider   string                      `json:"provider"`
	Candidates []MailNameRecoveryCandidate `json:"candidates"`
}

type MailNameRecoveryCandidate struct {
	Generation  string `json:"generation"`
	DisplayName string `json:"display_name"`
}

type MailNameRecoveryView struct {
	Accounts []MailNameRecoveryAccount `json:"accounts"`
	Pending  bool                      `json:"pending"`
}

type mailNameInstallation struct {
	row   extension.Record
	scope string
}

type mailNameSnapshot struct {
	scope        string
	installedAt  time.Time
	provider     string
	version      string
	email        string
	mailProvider string
	displayName  string
}

var (
	ErrMailNameRecoveryMissing   = errors.New("mail display-name snapshot not found")
	ErrMailNameRecoveryChanged   = errors.New("mail display-name identity or installation changed")
	ErrMailNameRecoveryAmbiguous = errors.New("mail display-name match is ambiguous")
)

// mailNameRecoveryStatusOK mirrors the Mail decoder (extensions/mail/internal/mail/store.go): a row whose data omits
// status or stores an empty string is the same authenticated, ready account as "ok".
const mailNameRecoveryStatusOK = "ok"

func normalizeMailRecoveryEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func validMailRecoveryName(name string) bool {
	for _, r := range name {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func retainMailNamesTx(ctx context.Context, tx pgx.Tx, row extension.Record) error {
	actual, err := mailNameInstallationTx(ctx, tx, row, false)
	if err != nil {
		if errors.Is(err, ErrMailNameRecoveryChanged) {
			return nil
		}
		return err
	}
	row = actual.row
	if row.Source == extension.SourceBuiltin || row.VerifiedLegacyDataOwner() || row.DataProvider() == "" {
		return nil
	}
	scope := ExtensionInstallationScope(row.StorageKey(), row.InstalledAt)
	_, err = tx.Exec(ctx, `INSERT INTO mail_name_recovery
		(storage_key, extension_key, installation_scope, installed_at, provider, version, email_normalized, mail_provider, display_name)
		SELECT $2, $6, $1, $3, $4, $5, lower(btrim(a.email)), a.data->>'provider', a.data->>'name'
		FROM mail_accounts_scoped a
		WHERE a.installation_scope=$1 AND a.data->>'provider' <> ''
		  AND btrim(a.email) <> ''
		  AND jsonb_typeof(a.data->'name') = 'string'
		  AND lower(btrim(a.email)) = lower(btrim(COALESCE(a.data->>'email','')))
		  AND a.data->>'id' = a.id
		  AND (SELECT count(*) FROM mail_accounts_scoped b WHERE b.installation_scope=a.installation_scope
			AND lower(btrim(b.email))=lower(btrim(a.email)) AND b.data->>'provider'=a.data->>'provider')=1
		ON CONFLICT (installation_scope, email_normalized, mail_provider) DO NOTHING`,
		scope, row.StorageKey(), row.InstalledAt, row.DataProvider(), row.Version, row.ID)
	return err
}

func mailNameInstallationTx(ctx context.Context, tx pgx.Tx, expected extension.Record, forUpdate bool) (mailNameInstallation, error) {
	if expected.ID != "mail" || expected.InstalledAt.IsZero() {
		return mailNameInstallation{}, ErrMailNameRecoveryChanged
	}
	row := expected
	var publicID, source, origin, marketKey, packageDigest, version string
	var builtinPredecessor, legacyOwner bool
	query := `SELECT COALESCE(NULLIF(public_id,''),id),source,origin,market_key,package_digest,version,
		builtin_predecessor,legacy_data_owner FROM plugins WHERE ` + extensionRecordMatch
	if forUpdate {
		query += ` FOR UPDATE`
	}
	err := tx.QueryRow(ctx, query, expected.StorageKey(), expected.ID, expected.Version, expected.InstalledAt,
		expected.Source, expected.BuiltinPredecessor).Scan(&publicID, &source, &origin, &marketKey, &packageDigest,
		&version, &builtinPredecessor, &legacyOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		return mailNameInstallation{}, ErrMailNameRecoveryChanged
	}
	if err != nil {
		return mailNameInstallation{}, err
	}
	row.ID = publicID
	row.StorageID = expected.StorageKey()
	row.Source, row.Origin, row.MarketKey, row.PackageDigest = source, origin, marketKey, packageDigest
	row.Version, row.BuiltinPredecessor, row.LegacyDataOwner = version, builtinPredecessor, legacyOwner
	if row.Source == extension.SourceBuiltin {
		return mailNameInstallation{row: row, scope: ExtensionInstallationScope(row.StorageKey(), row.InstalledAt)}, nil
	}
	if row.VerifiedLegacyDataOwner() {
		return mailNameInstallation{row: row, scope: ExtensionInstallationScope(row.StorageKey(), row.InstalledAt)}, nil
	}
	if row.Source != extension.SourceInstalled || row.DataProvider() == "" {
		return mailNameInstallation{}, ErrMailNameRecoveryChanged
	}
	return mailNameInstallation{row: row, scope: ExtensionInstallationScope(row.StorageKey(), row.InstalledAt)}, nil
}

func compatibleMailNameSnapshot(row extension.Record, snapshot mailNameSnapshot) bool {
	return snapshot.scope == ExtensionInstallationScope(row.StorageKey(), snapshot.installedAt) &&
		snapshot.installedAt.Before(row.InstalledAt) && snapshot.provider == row.DataProvider() &&
		row.AcceptsData(snapshot.provider, snapshot.version)
}

type mailNameCurrentAccount struct {
	id, email, provider, status string
	passwordEnc, oauthEnc       string
}

func decodeMailNameCurrent(row pgx.CollectableRow) (mailNameCurrentAccount, error) {
	var account mailNameCurrentAccount
	var data []byte
	if err := row.Scan(&account.id, &account.email, &data, &account.passwordEnc, &account.oauthEnc); err != nil {
		return account, err
	}
	var public struct {
		ID       string `json:"id"`
		Email    string `json:"email"`
		Provider string `json:"provider"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal(data, &public); err != nil {
		return account, err
	}
	if public.ID != account.id || normalizeMailRecoveryEmail(public.Email) != normalizeMailRecoveryEmail(account.email) {
		return account, errors.New("mail account email mismatch")
	}
	account.provider, account.status = public.Provider, public.Status
	if account.status == "" {
		account.status = mailNameRecoveryStatusOK
	}
	return account, nil
}

func (d *DB) DisplayNameRecoveryAccounts(ctx context.Context, expected extension.Record) (MailNameRecoveryView, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	defer storageRollback(tx)
	installation, err := mailNameInstallationTx(ctx, tx, expected, false)
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	if installation.row.Source == extension.SourceBuiltin || installation.row.VerifiedLegacyDataOwner() {
		return MailNameRecoveryView{Accounts: []MailNameRecoveryAccount{}}, extensionCommitResult(tx.Commit(ctx))
	}
	rows, err := tx.Query(ctx, `SELECT id,email,data,password_enc,oauth_enc FROM mail_accounts_scoped
		WHERE installation_scope=$1 ORDER BY created_at,id`, installation.scope)
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	current, err := pgx.CollectRows(rows, decodeMailNameCurrent)
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	rows, err = tx.Query(ctx, `SELECT n.installation_scope,n.installed_at,n.provider,n.version,n.email_normalized,n.mail_provider,n.display_name
		FROM mail_name_recovery n WHERE n.storage_key=$1 AND n.extension_key=$2
		  AND EXISTS (SELECT FROM mail_accounts_scoped a WHERE a.installation_scope=n.installation_scope
		    AND lower(btrim(a.email))=n.email_normalized AND a.data->>'provider'=n.mail_provider)
		ORDER BY n.installed_at,n.email_normalized`,
		installation.row.StorageKey(), installation.row.ID)
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	snapshots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mailNameSnapshot, error) {
		var snapshot mailNameSnapshot
		err := row.Scan(&snapshot.scope, &snapshot.installedAt, &snapshot.provider, &snapshot.version, &snapshot.email,
			&snapshot.mailProvider, &snapshot.displayName)
		return snapshot, err
	})
	if err != nil {
		return MailNameRecoveryView{}, err
	}
	view := MailNameRecoveryView{Accounts: []MailNameRecoveryAccount{}}
	identityCounts := map[string]int{}
	for _, account := range current {
		identityCounts[normalizeMailRecoveryEmail(account.email)+"\x00"+account.provider]++
	}
	matchedSnapshots := make(map[string]bool)
	for _, account := range current {
		email := normalizeMailRecoveryEmail(account.email)
		if identityCounts[email+"\x00"+account.provider] != 1 || account.provider == "" || account.status != mailNameRecoveryStatusOK ||
			account.passwordEnc == "" && account.oauthEnc == "" {
			continue
		}
		out := MailNameRecoveryAccount{AccountID: account.id, Email: account.email, Provider: account.provider,
			Candidates: []MailNameRecoveryCandidate{}}
		for _, snapshot := range snapshots {
			if snapshot.email != email || snapshot.mailProvider != account.provider ||
				!compatibleMailNameSnapshot(installation.row, snapshot) ||
				!validMailRecoveryName(snapshot.displayName) {
				continue
			}
			out.Candidates = append(out.Candidates, MailNameRecoveryCandidate{
				Generation: snapshot.installedAt.UTC().Format(time.RFC3339Nano), DisplayName: snapshot.displayName,
			})
			matchedSnapshots[snapshot.scope+"\x00"+snapshot.email+"\x00"+snapshot.mailProvider] = true
		}
		if len(out.Candidates) > 0 {
			view.Accounts = append(view.Accounts, out)
		}
	}
	for _, snapshot := range snapshots {
		if snapshot.scope != installation.scope && compatibleMailNameSnapshot(installation.row, snapshot) &&
			validMailRecoveryName(snapshot.displayName) &&
			!matchedSnapshots[snapshot.scope+"\x00"+snapshot.email+"\x00"+snapshot.mailProvider] {
			view.Pending = true
			break
		}
	}
	return view, extensionCommitResult(tx.Commit(ctx))
}

// RestoreDisplayNameRecovery changes only name on one current authenticated account and consumes exactly the
// selected old generation/address snapshot. It never inserts or replaces an account row.
func (d *DB) RestoreDisplayNameRecovery(ctx context.Context, expected extension.Record, accountID string, generation time.Time) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer storageRollback(tx)
	installation, err := mailNameInstallationTx(ctx, tx, expected, true)
	if err != nil {
		return err
	}
	if installation.row.Source == extension.SourceBuiltin || installation.row.VerifiedLegacyDataOwner() {
		return ErrMailNameRecoveryMissing
	}
	rows, err := tx.Query(ctx, `SELECT id,email,data,password_enc,oauth_enc FROM mail_accounts_scoped
		WHERE installation_scope=$1 AND id=$2 FOR UPDATE`, installation.scope, accountID)
	if err != nil {
		return err
	}
	accounts, err := pgx.CollectRows(rows, decodeMailNameCurrent)
	if err != nil {
		return err
	}
	if len(accounts) != 1 {
		return ErrMailNameRecoveryMissing
	}
	account := accounts[0]
	email := normalizeMailRecoveryEmail(account.email)
	if account.provider == "" || account.status != mailNameRecoveryStatusOK || account.passwordEnc == "" && account.oauthEnc == "" {
		return ErrMailNameRecoveryChanged
	}
	var matches int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM mail_accounts_scoped WHERE installation_scope=$1
		AND lower(btrim(email))=$2 AND data->>'provider'=$3`, installation.scope, email, account.provider).Scan(&matches); err != nil {
		return err
	}
	if matches != 1 {
		return ErrMailNameRecoveryAmbiguous
	}
	var snapshot mailNameSnapshot
	err = tx.QueryRow(ctx, `SELECT n.installation_scope,n.installed_at,n.provider,n.version,n.email_normalized,n.mail_provider,n.display_name
		FROM mail_name_recovery n WHERE n.storage_key=$1 AND n.extension_key=$5 AND n.installed_at=$2
		  AND n.email_normalized=$3 AND n.mail_provider=$4
		  AND EXISTS (SELECT FROM mail_accounts_scoped a WHERE a.installation_scope=n.installation_scope
		    AND lower(btrim(a.email))=n.email_normalized AND a.data->>'provider'=n.mail_provider)
		FOR UPDATE OF n`, installation.row.StorageKey(), generation, email, account.provider, installation.row.ID).Scan(
		&snapshot.scope, &snapshot.installedAt, &snapshot.provider, &snapshot.version, &snapshot.email, &snapshot.mailProvider, &snapshot.displayName)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMailNameRecoveryMissing
	}
	if err != nil {
		return err
	}
	if snapshot.scope != ExtensionInstallationScope(installation.row.StorageKey(), generation) ||
		!compatibleMailNameSnapshot(installation.row, snapshot) {
		return ErrMailNameRecoveryChanged
	}
	if !validMailRecoveryName(snapshot.displayName) {
		return ErrMailNameRecoveryChanged
	}
	tag, err := tx.Exec(ctx, `UPDATE mail_accounts_scoped SET data=jsonb_set(data,'{name}',to_jsonb($3::text),true),updated_at=now()
		WHERE installation_scope=$1 AND id=$2`, installation.scope, accountID, snapshot.displayName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrMailNameRecoveryMissing
	}
	tag, err = tx.Exec(ctx, `DELETE FROM mail_name_recovery
		WHERE installation_scope=$1 AND email_normalized=$2 AND mail_provider=$3`,
		snapshot.scope, snapshot.email, snapshot.mailProvider)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrMailNameRecoveryChanged
	}
	return extensionCommitResult(tx.Commit(ctx))
}
