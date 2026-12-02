package upgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AdmitManagerChanges gates configuration and provisioning commands. Only the bound cutover candidate can
// use a live attempt, and only from the service startup path.
func (s InstallState) AdmitManagerChanges() error {
	status, err := s.Inspect()
	if err != nil {
		return err
	}
	if status.Phase() != NoAttempt() {
		return s.ManagerRecoveryError()
	}
	return nil
}

func (s InstallState) ManagerRecoveryError() error {
	return fmt.Errorf("%w: %s", ErrInstallState, i18n.T(s.lang, "upgrade-recovery.manager_blocked", i18n.Args{"path": s.DiagnosticPath()}))
}

// RequireManagerDatabase checks an existing Manager ledger with a read-only transaction. An absent database can
// still be provisioned on first use. A shared Hub with no Manager data has no Manager ledger to check.
func (s InstallState) RequireManagerDatabase(ctx context.Context, url string, shared bool) error {
	if url == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var err error
	if shared {
		var hasData bool
		hasData, err = db.HasManagerData(ctx, url)
		if err == nil && !hasData {
			return nil
		}
	}
	if err == nil {
		err = db.RequireMigrationCompatibility(ctx, url, db.CurrentCompatibility(db.ManagerMigrationTrack()))
	}
	var missing *pgconn.PgError
	switch {
	case errors.As(err, &missing) && missing.Code == "3D000":
		return nil
	case errors.Is(err, db.ErrUnsupportedGeneration) && s.home != "":
		// This is independent of the install attempt. Correcting the database or using a compatible program
		// permits startup without retiring an unrelated, previously recorded diagnostic.
		path := s.path("compatibility.json")
		diagnostic := struct {
			Reason   string `json:"reason"`
			NextStep string `json:"next_step"`
		}{err.Error(), i18n.T(s.lang, "upgrade-recovery.manager_compatibility_next_step")}
		if mkdirErr := os.MkdirAll(s.home, 0o700); mkdirErr != nil {
			return errors.Join(err, mkdirErr)
		}
		unlock, lockErr := s.lock(true)
		if lockErr != nil {
			return errors.Join(err, lockErr)
		}
		defer unlock()
		return errors.Join(fmt.Errorf("%s: %w", i18n.T(s.lang, "upgrade-recovery.manager_compatibility", i18n.Args{"path": path}), err),
			writeInstallJSON(path, diagnostic))
	default:
		return err
	}
}
