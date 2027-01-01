// Mail display-name recovery route assembly for the standalone Mail extension (#52383). The
// extmgr Core mounts every route recovery.Provide registers behind its admin authorization;
// this composition-root adapter owns the mail-specific store shape, error codes and URL segment.
package all

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/recovery"
)

const mailRecoveryExtensionID = "mail"
const mailRecoverySegment = "mail-names"

func init() {
	recovery.Provide(recovery.NewRoute(mailRecoveryExtensionID, mailRecoverySegment, newMailNameRecoveryStore))
}

// mailNameRecoveryStore is the db surface the recovery flow uses. It is structural so the
// manager's test doubles satisfy the same contract as *db.DB.
type mailNameRecoveryStore interface {
	DisplayNameRecoveryAccounts(context.Context, extension.Record) (db.MailNameRecoveryView, error)
	RestoreDisplayNameRecovery(context.Context, extension.Record, string, time.Time) error
}

type mailNameRecoveryAdapter struct {
	store mailNameRecoveryStore
}

func newMailNameRecoveryStore(coreStore any) (recovery.Store, bool) {
	store, ok := coreStore.(mailNameRecoveryStore)
	if !ok {
		return nil, false
	}
	return mailNameRecoveryAdapter{store: store}, true
}

func (a mailNameRecoveryAdapter) List(ctx context.Context, record extension.Record) (any, error) {
	return a.store.DisplayNameRecoveryAccounts(ctx, record)
}

func (a mailNameRecoveryAdapter) Restore(ctx context.Context, record extension.Record, accountID string, generation time.Time) error {
	return a.store.RestoreDisplayNameRecovery(ctx, record, accountID, generation)
}

// MapRecoveryError keeps the admin API codes and i18n keys that the Mail page has always used.
func (a mailNameRecoveryAdapter) MapRecoveryError(err error) (recovery.HTTPError, bool) {
	switch {
	case errors.Is(err, db.ErrMailNameRecoveryMissing):
		return recovery.NewHTTPError(
			http.StatusNotFound, "mail_name_recovery_missing",
			"extension-storage.restore_missing"), true
	case errors.Is(err, db.ErrMailNameRecoveryAmbiguous):
		return recovery.NewHTTPError(
			http.StatusConflict, "mail_name_recovery_ambiguous",
			"extension-storage.mail_name_ambiguous"), true
	case errors.Is(err, db.ErrMailNameRecoveryChanged), errors.Is(err, extension.ErrIdentity):
		return recovery.NewHTTPError(
			http.StatusConflict, "restore_changed",
			"extension-storage.restore_changed"), true
	default:
		return recovery.HTTPError{}, false
	}
}
