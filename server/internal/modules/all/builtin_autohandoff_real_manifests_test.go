package all

// builtin_autohandoff_real_manifests_test.go covers the recording opt-in
// backfill end to end against real Postgres and the published marketplace
// manifest: the modules enabled choice proves use when recordings only ever
// reached files, the restored row is the orphan the unattended official
// takeover adopts, and every owner/uninstall guard still blocks it.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

const recordingID = "recording"

// recordingEvidence is the composition root's registered proof list, frozen
// manifest included, exactly as production startup passes it to the store.
func recordingEvidence(t *testing.T) (manifestBytes []byte, proofs []extension.RetiredEvidence) {
	t.Helper()
	manifest, ok := extension.RetiredBuiltinManifest(recordingID)
	if !ok {
		t.Fatal("recording retired manifest is not registered")
	}
	proofs, ok = extension.RetiredBuiltinEvidence(recordingID)
	if !ok || len(proofs) == 0 {
		t.Fatal("recording retired evidence is not registered")
	}
	return manifest, proofs
}

func setRecordingSwitch(t *testing.T, d *db.DB, sw db.ModuleSwitch) {
	t.Helper()
	if err := d.PutSetting(context.Background(), db.ModulesSettingKey, sw); err != nil {
		t.Fatalf("set modules switch: %v", err)
	}
}

// TestRecordingModuleEnabledBackfillReachesAutoHandoff is the positive
// acceptance: an opt-in server whose recordings are files on disk and whose
// assistant_space_recordings table is empty still gets the built-in row, and
// the published market package covers it without new grants, so the normal
// unattended takeover gate accepts it.
func TestRecordingModuleEnabledBackfillReachesAutoHandoff(t *testing.T) {
	ctx := context.Background()
	d := retiredUninstallDB(t)
	manifest, proofs := recordingEvidence(t)
	setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{recordingID}})

	written, err := d.BackfillRetiredBuiltin(ctx, recordingID, manifest, proofs, false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("enabled modules choice with no space recordings must restore the built-in row")
	}

	// The registry Load runs the same backfill and then classifies the row.
	reg := extension.NewRegistry(t.TempDir(), d, nil, 20261228000000)
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("Load: %v", err)
	}
	orphan := reg.Orphan(recordingID)
	if orphan == nil {
		t.Fatal("restored row is not an orphan the takeover lists")
	}
	if !orphan.Record.Enabled || orphan.Record.Source != extension.SourceBuiltin {
		t.Fatalf("restored row shape wrong: %+v", orphan.Record)
	}

	// The real published package, not a test-only copy.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	marketRaw, err := os.ReadFile(filepath.Join(wd, "..", "..", "..", "..", "extensions",
		recordingID, "persona-extension.json"))
	if err != nil {
		t.Fatalf("read published recording manifest: %v", err)
	}
	market, err := extension.Parse(marketRaw)
	if err != nil {
		t.Fatalf("parse published recording manifest: %v", err)
	}
	if market.ID != recordingID {
		t.Fatalf("market manifest id = %q, want %q", market.ID, recordingID)
	}
	if !extension.OffersEvery(orphan.Full.Contributions(), market) {
		t.Fatal("published recording package does not cover every frozen contribution")
	}
	if extension.AutoUpgradeNeedsConsent(orphan, market) {
		t.Fatal("published recording package asks for more than the frozen grant; " +
			"the unattended handoff would pause for consent")
	}
}

// TestRecordingModuleEnabledBackfillGuards pin the fail-closed cases around
// the module-enabled evidence with the real registered proof list.
func TestRecordingModuleEnabledBackfillGuards(t *testing.T) {
	ctx := context.Background()
	manifest, proofs := recordingEvidence(t)

	cases := []struct {
		name      string
		moduleOff bool
		seed      func(t *testing.T, d *db.DB)
	}{
		{
			name: "fresh install without modules row",
			seed: func(*testing.T, *db.DB) {},
		},
		{
			name: "enabled list lacks recording",
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{"health"}})
			},
		},
		{
			name: "explicitly disabled",
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{
					Enabled:  []string{recordingID},
					Disabled: []string{recordingID},
				})
			},
		},
		{
			name:      "registry holds the module off",
			moduleOff: true,
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{recordingID}})
			},
		},
		{
			name: "uninstall stop shell",
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{recordingID}})
				if err := d.PutSetting(ctx, "migrations.builtin_stop_shell."+recordingID, true); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "retained settings from uninstall",
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{recordingID}})
				importSQL(t, d, `INSERT INTO extension_retained_settings
					(storage_id, extension_key, installed_at, provider, version, config)
					VALUES ($1,$2,now(),'fixture-provider','1.0.0','{}'::jsonb)`,
					recordingID, recordingID)
			},
		},
		{
			name: "occupied market slot",
			seed: func(t *testing.T, d *db.DB) {
				setRecordingSwitch(t, d, db.ModuleSwitch{Enabled: []string{recordingID}})
				if err := d.PutExtension(ctx, retiredMarketRow(recordingID, manifest)); err != nil {
					t.Fatalf("seed market row: %v", err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := retiredUninstallDB(t)
			tc.seed(t, d)
			written, err := d.BackfillRetiredBuiltin(ctx, recordingID, manifest, proofs, tc.moduleOff)
			if err != nil {
				t.Fatalf("backfill: %v", err)
			}
			if written {
				t.Fatal("backfill wrote a row despite a blocking guard")
			}
			wantRows := 0
			if tc.name == "occupied market slot" {
				wantRows = 1
			}
			if n := countPlugins(t, d, recordingID); n != wantRows {
				t.Fatalf("plugin rows = %d, want %d", n, wantRows)
			}
		})
	}
}
