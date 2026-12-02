package upgrade_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestCutoverAllowsOnlyOneCandidateToCommit(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("controlled backup space checks require Linux or macOS")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " is required")
	}
	if err := backup.CheckControlledClients(); err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if url == base {
		t.Skip("controlled migration requires an isolated database")
	}
	d, err := db.Open(ctx, url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	track := db.HubMigrationTrack()
	var plan upgrade.CutoverPlan
	err = plan.Select(ctx, d, track, db.BaselineGeneration)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	var transforms atomic.Int32
	var registry upgrade.Registry
	if err := registry.RegisterMigration(upgrade.NewMigrationUnit(db.ControlledMigration{
		Track: track, ID: "single-commit", FromGeneration: db.BaselineGeneration,
		Transform: func(ctx context.Context, sql db.MigrationSQL) error {
			transforms.Add(1)
			_, err := sql.Exec(ctx, "CREATE TABLE upgrade_drill_receipt (id int PRIMARY KEY)")
			return err
		},
		Assert: func(context.Context, db.MigrationSQL) error { return nil },
	}, true)); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	state := upgrade.InstallStateAt(home)
	candidate := upgrade.NewCandidateID()
	intent, err := upgrade.NewSwitchIntent(candidate, state.BackupPath(candidate, time.Now()), plan.Parts(), []string{filepath.Join(home, "previous")})
	if err != nil {
		t.Fatal(err)
	}
	id, err := state.Begin(intent.WithCutover(plan, 2))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkMayCommit(id); !errors.Is(err, upgrade.ErrInstallTransition) {
		t.Fatalf("issued commit permission before backup: %v", err)
	}
	if err := state.MarkQuiesced(id); err != nil {
		t.Fatal(err)
	}
	if !state.DrainBuiltin() || state.AdmitBuiltin(1) == nil || state.AdmitBuiltin(2) == nil {
		t.Fatal("a built-in Manager could start while the cutover still needs stopped writers")
	}
	target := func(part string) (backup.Target, error) { return backup.ControlledTarget(part, url) }
	archive := backup.NewControlledBackup(home, "v1", "v2", nil, i18n.En)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- state.ExecuteCutover(ctx, id, registry, target, archive, nil, nil, t.Logf) }()
	}
	first, second := <-errs, <-errs
	if second == nil {
		first, second = second, first
	}
	if first != nil && strings.Contains(first.Error(), "aborting because of server version mismatch") {
		t.Skip("pg_dump must support the disposable PostgreSQL version")
	}
	if first != nil || !errors.Is(second, upgrade.ErrInstallTransition) || transforms.Load() != 1 {
		t.Fatalf("concurrent attempts: %v, %v, %d transforms", first, second, transforms.Load())
	}
	status, err := state.Inspect()
	if err != nil || status.Phase() != upgrade.Committed() {
		t.Fatalf("cutover did not record one commit: %v, %v", status.Phase(), err)
	}
	if state.DrainBuiltin() || state.AdmitBuiltin(1) == nil || state.AdmitBuiltin(2) != nil {
		t.Fatal("only the committed built-in Manager build should be admitted during confirmation")
	}
}
