package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

func TestVerifiedOwnerSurvivesAnotherStopShellUninstall(t *testing.T) {
	t.Run("mail", func(t *testing.T) {
		const id = "mail"
		ctx := t.Context()
		d := open(t)
		at := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
		raw := stopShellOwnerManifest(t, id, "9.0.0")
		pkg := stopShellOwnerManifest(t, id, "1.0.0")
		row := extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "9.0.0", Manifest: raw,
			Enabled: false, InstalledAt: at, UpdatedAt: at, Config: json.RawMessage(`{}`)}
		row.NewInstallation = true
		if err := d.PutExtension(ctx, row); err != nil {
			t.Fatal(err)
		}
		market := newOrphanTestMarket(t, true)
		market.upgrade = id
		reg := newStopShellOwnerRegistry(t, d, t.TempDir(), id, raw, true)
		pv, err := market.preview(t, reg, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
			t.Fatal(err)
		}
		if !reg.SnapshotExact(id).Record.VerifiedLegacyDataOwner() {
			t.Fatal("initial genuine built-in handoff did not retain ownership")
		}
		if err := testReplaceMailAccounts(ctx, d, []testMailAccountRow{
			stopShellMailRow("global-login", "same@example.com", "global-secret"),
		}); err != nil {
			t.Fatal(err)
		}

		if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
			t.Fatal(err)
		}
		if !reg.SnapshotExact(id).Record.LegacyDataOwner {
			t.Fatalf("uninstall dropped the existing ownership proof: %+v", reg.SnapshotExact(id).Record)
		}
		reg = newStopShellOwnerRegistry(t, d, t.TempDir(), id, raw, true)
		if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetEnabled(ctx, id, false, "test"); err != nil {
			t.Fatal(err)
		}
		pv, err = market.preview(t, reg, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
			t.Fatal(err)
		}
		got := reg.SnapshotExact(id).Record
		if !got.VerifiedLegacyDataOwner() {
			t.Fatalf("second stop-shell handoff lost verified ownership: %+v", got)
		}
		rows, err := testMailAccounts(ctx, d)
		if err != nil || len(rows) != 1 || rows[0].ID != "global-login" {
			t.Fatalf("global account became unavailable after repeated reinstall: %+v %v", rows, err)
		}
	})
}

func TestDefaultOffVoiceUninstallKeepsRowlessReinstallAndSecretWrite(t *testing.T) {
	for _, action := range []string{"reinstall", "discard_retained", "secret"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			d := open(t)
			const id = "voice"
			raw := voiceOrphanManifest(t, id, "9.0.0", false)
			pkg := voiceOrphanManifest(t, id, "1.0.0", true)
			market := newOrphanTestMarket(t, true)
			market.upgrade = id
			reg := newStopShellOwnerRegistry(t, d, t.TempDir(), id, raw, false)
			pv, err := market.preview(t, reg, pkg, "bin/voice")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
				t.Fatal(err)
			}
			if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
				t.Fatal(err)
			}
			var persisted int
			if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM plugins WHERE id=$1`, id).Scan(&persisted); err != nil || persisted != 0 {
				t.Fatalf("persisted voice rows = %d, want 0: %v", persisted, err)
			}

			if action == "secret" {
				if err := reg.SetSecret(ctx, id, "key", "synthetic-value", "test"); err != nil {
					t.Fatalf("secret on the rowless uninstall shell: %v", err)
				}
				secrets, err := d.ExtensionSecrets(ctx, id)
				if err != nil || secrets["key"] == "" {
					t.Fatalf("secret was not committed with its extension row: %v %v", secrets, err)
				}
				return
			}

			pv, err = market.preview(t, reg, pkg, "bin/voice")
			if err != nil {
				t.Fatal(err)
			}
			if action == "discard_retained" {
				consent := extension.PreviewRef{PreviewID: pv.ID, Digest: pv.Digest, DiscardRetained: true}
				_, err = reg.UpgradePlan(extension.WithInstallConsent(ctx, consent), id, pv.ID, pv.Digest, nil, "test")
			} else {
				_, err = reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test")
			}
			if err != nil {
				t.Fatalf("%s after uninstall: %v", action, err)
			}
			if got := reg.SnapshotExact(id).Record; got.Source != extension.SourceInstalled || got.Version != "1.0.0" {
				t.Fatalf("reinstalled voice = %+v", got)
			}
			if err := reg.SetSecret(ctx, id, "key", "synthetic-value", "test"); err != nil {
				t.Fatalf("secret after reinstall: %v", err)
			}
		})
	}
}

func TestChangedStopShellFailsClosedAndKeepsGlobalMailVisible(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "mail"
	root := t.TempDir()
	raw := stopShellOwnerManifest(t, id, "9.0.0")
	pkg := stopShellOwnerManifest(t, id, "1.0.0")
	market := newOrphanTestMarket(t, true)
	market.upgrade = id

	reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err := market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)
	if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := testReplaceMailAccounts(ctx, d, []testMailAccountRow{
		stopShellMailRow("builtin-relogin", "same@example.com", "global-secret"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	reg = newStopShellOwnerRegistry(t, d, root, id, raw, true)

	pv, err = market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("changed disabled stop-shell handoff error = %v, want ErrIdentity", err)
	}
	got := reg.SnapshotExact(id).Record
	if got.Source != extension.SourceBuiltin || got.Enabled {
		t.Fatalf("failed handoff changed the visible built-in row: %+v", got)
	}
	requireGlobalMailCount(t, d, 1)

	if err := reg.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}

	pv, err = market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("enabled changed stop-shell handoff error = %v, want ErrIdentity", err)
	}
	rows, err := testMailAccounts(ctx, d)
	if err != nil || len(rows) != 1 || rows[0].ID != "builtin-relogin" {
		t.Fatalf("global account became unavailable: %+v %v", rows, err)
	}
}

func TestConfigChangedDisabledStopShellFailsClosed(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	const id = "mail"
	root := t.TempDir()
	raw := stopShellOwnerManifest(t, id, "9.0.0")
	pkg := stopShellOwnerManifest(t, id, "1.0.0")
	market := newOrphanTestMarket(t, true)
	market.upgrade = id

	reg := newStopShellOwnerRegistry(t, d, root, id, raw, true)
	pv, err := market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(ctx, id, []byte(`{"saved":"changed while disabled"}`), "test"); err != nil {
		t.Fatal(err)
	}

	pv, err = market.preview(t, reg, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("config-changed stop-shell handoff error = %v, want ErrIdentity", err)
	}
	if got := reg.SnapshotExact(id).Record; got.Source != extension.SourceBuiltin || got.Enabled {
		t.Fatalf("failed handoff changed the built-in row: %+v", got)
	}
}

func TestSameMicrosecondEnabledAndConfiguredShellsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		config  json.RawMessage
	}{
		{name: "enabled", enabled: true, config: json.RawMessage(`{}`)},
		{name: "configured", config: json.RawMessage(`{"proxy":"proxy.example"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d := open(t)
			const id = "mail"
			at := time.Date(2026, 12, 31, 1, 2, 3, 0, time.UTC)
			raw := stopShellOwnerManifest(t, id, "9.0.0")
			row := extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "9.0.0", Manifest: raw,
				Enabled: tc.enabled, InstalledAt: at, UpdatedAt: at, Config: tc.config}
			row.NewInstallation = true
			if err := d.PutExtension(ctx, row); err != nil {
				t.Fatal(err)
			}
			if err := d.PutSetting(ctx, "migrations.builtin_stop_shell."+id, true); err != nil {
				t.Fatal(err)
			}
			reg := newStopShellOwnerRegistry(t, d, t.TempDir(), id, raw, true)
			market := newOrphanTestMarket(t, true)
			market.upgrade = id
			pkg := stopShellOwnerManifest(t, id, "1.0.0")
			pv, err := market.preview(t, reg, pkg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test"); !errors.Is(err, extension.ErrIdentity) {
				t.Fatalf("handoff error = %v, want ErrIdentity", err)
			}
		})
	}
}
