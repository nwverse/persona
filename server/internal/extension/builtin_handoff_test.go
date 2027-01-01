package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestBuiltinSuccessorMarketVersionPolicy(t *testing.T) {
	official := Official
	t.Cleanup(func() { Official = official })
	Official.PreviousSigningKeys = []string{"retired-fixture-key"}
	for _, id := range []string{"fixture-standard", "mail", "github", "voice", "imessage"} {
		t.Run(id, func(t *testing.T) {
			for _, tc := range []struct {
				name, from, to string
				change         func(*Record, *Record)
				want           bool
			}{
				{"major", "1.0.7", "2.0.1", nil, true},
				{"zero major minor", "0.3.1", "0.4.0", nil, true},
				{"downgrade", "2.0.1", "1.0.7", nil, false},
				{"same version", "1.0.7", "1.0.7", nil, false},
				{"invalid installed version", "invalid", "2.0.1", nil, false},
				{"different market", "1.0.7", "2.0.1", func(_, next *Record) {
					next.Origin = MarketOrigin("other", id)
				}, false},
				{"unsigned predecessor", "1.0.7", "2.0.1", func(old, _ *Record) {
					old.MarketKey = ""
				}, false},
				{"no handoff", "1.0.7", "2.0.1", func(old, _ *Record) {
					old.BuiltinPredecessor = false
				}, false},
				{"different official signing key", "1.0.7", "2.0.1", func(old, _ *Record) {
					old.MarketKey = Official.PreviousSigningKeys[0]
				}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					old := Record{ID: id, Source: SourceInstalled, BuiltinPredecessor: true,
						Origin: MarketOrigin("official", id), MarketKey: Official.SigningKey, Version: tc.from}
					next := old
					next.Version = tc.to
					if tc.change != nil {
						tc.change(&old, &next)
					}
					if got := old.CanUpgradeBuiltinSuccessor(next); got != tc.want {
						t.Fatalf("in-place upgrade allowed = %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

func TestRapidBuiltinSuccessorUpgradeGate(t *testing.T) {
	official := Official
	t.Cleanup(func() { Official = official })
	Official = OfficialMarket{SigningKey: "official-fixture"}
	versions := rapid.SampledFrom([]string{
		"", "bad", "1.0", "v1.2.3", "1.0.0+build", "0.3.1", "0.4.0",
		"1.0.0", "1.0.1", "2.0.0", "2.0.1", "10.2.1", "2.0.0-rc.1",
	})
	rapid.Check(t, func(rt *rapid.T) {
		installedVersion := versions.Draw(rt, "installed_version")
		candidateVersion := versions.Draw(rt, "candidate_version")
		handoff := rapid.Bool().Draw(rt, "handoff")
		signed := rapid.Bool().Draw(rt, "signed")
		marketOrigin := rapid.Bool().Draw(rt, "market_origin")
		attached := rapid.Bool().Draw(rt, "attached")
		sameProvider := rapid.Bool().Draw(rt, "same_provider")
		old := Record{ID: "fixture-standard", Source: SourceInstalled, BuiltinPredecessor: handoff,
			Origin: MarketOrigin("official", "fixture-standard"), PackageDigest: "package", Version: installedVersion}
		if signed {
			old.MarketKey = Official.SigningKey
		}
		if !marketOrigin {
			old.Origin = "dir:fixture"
		}
		if attached {
			old.Remote = &Remote{Package: true}
		}
		next := old
		next.Version = candidateVersion
		if !sameProvider {
			next.MarketKey = "other-key"
		}
		installed, installedErr := ParseVersion(installedVersion)
		candidate, candidateErr := ParseVersion(candidateVersion)
		newer := installedErr == nil && candidateErr == nil && candidate.Compare(installed) > 0
		want := handoff && signed && marketOrigin && !attached && sameProvider && newer
		if got := old.CanUpgradeBuiltinSuccessor(next); got != want {
			rt.Fatalf("upgrade allowed = %v, want %v (installed=%q candidate=%q)", got, want, installedVersion, candidateVersion)
		}
	})
}

// Exercise the same signature-verified, downloaded marketplace package and
// registry preview as the public installation flow. A built-in starts with
// fewer grants than its independently versioned successor.
func builtinHandoffFixture(t *testing.T, signed bool) (*Registry, *identityStore, *Manifest, func() (*Preview, error)) {
	t.Helper()
	r, store, preview := identityFixture(t, false, signed)
	const id = "old-example"
	m := *r.Snapshot(id).Full
	if err := r.Uninstall(t.Context(), id, false, "test"); err != nil {
		t.Fatal(err)
	}
	m.Version = "9.0.0"
	m.Permissions = Permissions{}
	r.AllowBuiltinHandoff(id)
	if err := r.AddBuiltin(&m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	return r, store, &m, func() (*Preview, error) { return preview(id, "", "example-market", id) }
}

func TestBuiltinHandoffPreservesOwnerStateAndRollback(t *testing.T) {
	r, store, builtin, preview := builtinHandoffFixture(t, true)
	id, ctx := builtin.ID, t.Context()
	if err := r.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetContribution(ctx, id, "ui", "identity-page", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetConfig(ctx, id, []byte(`{"folders":["work"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSecret(ctx, id, "api_key", "synthetic test value", "test"); err != nil {
		t.Fatal(err)
	}
	cipher := store.secrets[id]["api_key"]
	data := filepath.Join(r.DataDir(id), "example")
	if err := os.MkdirAll(filepath.Dir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(data, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if !pv.Upgrade || !pv.MorePermissions {
		t.Fatal("expected upgrade with new grants")
	}
	if _, err := r.UpgradePlan(ctx, id, pv.ID, "", nil, "test"); !errors.Is(err, errPlanDigest) {
		t.Fatalf("missing permission digest: %v", err)
	}
	store.fail = true
	if _, err := r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); err == nil || r.Snapshot(id).Record.Source != SourceBuiltin {
		t.Fatalf("failed commit changed the provider: %v", err)
	}
	store.fail = false
	p, err := r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	check := func(r *Registry, p *Extension, source string) {
		t.Helper()
		if len(r.List()) != 1 || p.Record.Source != source || p.Record.StorageKey() != id || p.Record.Enabled ||
			len(p.Manifest.Items("ui")) != 0 || !sameJSON(p.Record.Config, []byte(`{"folders":["work"]}`)) || store.secrets[id]["api_key"] != cipher {
			t.Fatalf("owner state changed: %+v", p.Record)
		}
		raw, err := os.ReadFile(data)
		if err != nil || string(raw) != "kept" {
			t.Fatal("associated data missing", err)
		}
	}
	check(r, p, SourceInstalled)
	if !p.Record.BuiltinPredecessor || !p.Record.VerifiedBuiltinPredecessor() || !p.Record.LegacyDataOwner || !p.Record.VerifiedLegacyDataOwner() || !slices.Equal(p.Record.Granted.Network, []string{"notes.example.com"}) {
		t.Fatalf("missing provider identity or grants: %+v", p.Record)
	}
	if _, err := r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); err == nil {
		t.Fatal("consumed preview reused")
	}
	start := func() *Registry {
		next := NewRegistry(r.dir, store, rot13{}, r.build)
		next.AllowBuiltinHandoff(id)
		if err := next.AddBuiltin(builtin, t.TempDir(), true); err != nil {
			t.Fatal(err)
		}
		if err := next.Load(ctx); err != nil {
			t.Fatal(err)
		}
		return next
	}
	next := start()
	check(next, next.Snapshot(id), SourceInstalled)
	if !next.Snapshot(id).Record.VerifiedLegacyDataOwner() {
		t.Fatal("durable legacy ownership did not survive restart")
	}
	back, err := next.Rollback(ctx, id, "test")
	if err != nil {
		t.Fatal(err)
	}
	check(next, back, SourceBuiltin)
	if back.Record.BuiltinPredecessor || len(back.Record.Granted.Network) > 0 {
		t.Fatal("built-in still has package grants or provenance")
	}
	again := start()
	check(again, again.Snapshot(id), SourceBuiltin)
}

func TestBuiltinHandoffTrustBeforeState(t *testing.T) {
	for _, tc := range []struct {
		name               string
		registered, signed bool
	}{
		{"unregistered", false, true}, {"unsigned", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _, m, preview := builtinHandoffFixture(t, tc.signed)
			if !tc.registered {
				delete(r.handoffs, m.ID)
			}
			if _, err := preview(); err == nil {
				t.Fatal("accepted unrelated package")
			}
			if r.Snapshot(m.ID).Record.Source != SourceBuiltin {
				t.Fatal("lost builtin before consent")
			}
		})
	}
}

func TestBuiltinHandoffIndeterminateFreshInstall(t *testing.T) {
	r, store, m, preview := builtinHandoffFixture(t, true)
	if len(store.rows) != 0 {
		t.Fatalf("fixture retained an old row: %v", store.rows)
	}
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	store.unknown = true
	if _, err := r.UpgradePlan(t.Context(), m.ID, pv.ID, pv.Digest, nil, "test"); err == nil {
		t.Fatal("unknown commit reported success")
	}
	if r.Get(m.ID).Record.Source != SourceBuiltin {
		t.Fatal("activated before confirmation")
	}
	store.unknown = false
	if err := r.SetEnabled(t.Context(), m.ID, false, "test"); err == nil {
		t.Fatal("indeterminate registry allowed a stale write")
	}
	next := NewRegistry(r.dir, store, rot13{}, r.build)
	next.AllowBuiltinHandoff(m.ID)
	if err := next.AddBuiltin(m, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	if err := next.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := next.Snapshot(m.ID).Record
	if !row.BuiltinPredecessor || !row.Enabled || row.Source != SourceInstalled || !slices.Equal(row.DisabledContributions, m.StartsOff(nil, nil)) {
		t.Fatalf("unexpected restart state: %+v", row)
	}
	// There was no persisted built-in row to inherit from. The predecessor marker still supports rollback, but it
	// is not proof of ownership of the old global data after restart.
	if row.LegacyDataOwner || row.VerifiedLegacyDataOwner() {
		t.Fatalf("memory-shell handoff inherited legacy data: %+v", row)
	}
	if _, err := next.Rollback(t.Context(), m.ID, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltinHandoffConflictStaysIsolated(t *testing.T) {
	r, store, builtin, preview := builtinHandoffFixture(t, true)
	ctx, id := t.Context(), builtin.ID
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); err != nil {
		t.Fatal(err)
	}
	row := store.rows[id]
	row.BuiltinPredecessor = false
	store.rows[id] = row
	next := NewRegistry(r.dir, store, rot13{}, r.build)
	next.AllowBuiltinHandoff(id)
	if err := next.AddBuiltin(builtin, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	other := *builtin
	other.ID = "unrelated"
	if err := next.AddBuiltin(&other, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	if err := next.Load(ctx); err != nil {
		t.Fatal(err)
	}
	conflict := next.Snapshot(id)
	if conflict.Record.Enabled || conflict.Problem == "" || !conflict.ReadOnly() || !next.Snapshot(other.ID).Record.Enabled {
		t.Fatal("conflict was active, editable, or disrupted another installation")
	}
	if err := next.Uninstall(ctx, id, true, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatal("unrelated data exposed by uninstall", err)
	}
	if err := next.Uninstall(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	back := next.Snapshot(id)
	if !back.Record.Enabled || back.Record.Source != SourceBuiltin || back.Problem != "" || len(back.Record.Config) != 0 {
		t.Fatal("compiled defaults were not restored")
	}
}

func TestBuiltinHandoffRejectsStaleOwnerSnapshot(t *testing.T) {
	r, store, builtin, preview := builtinHandoffFixture(t, true)
	ctx, id := t.Context(), builtin.ID
	if err := r.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	row := store.rows[id]
	row.Enabled = true
	store.rows[id] = row
	if _, err = r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); !errors.Is(err, ErrSettingsMoved) {
		t.Fatalf("overwrote changed owner switch: %v", err)
	}
	delete(store.rows, id)
	if _, err = r.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("resurrected removed ownership row: %v", err)
	}
}

type handoffShellStore struct{ *identityStore }

var errStopShellLookup = errors.New("synthetic stop-shell lookup failure")

type stopShellFaultStore struct{ *identityStore }

func (s *stopShellFaultStore) HasUninstallStopShell(context.Context, string) (bool, error) {
	return false, errStopShellLookup
}

func TestBuiltinHandoffStopShellLookupFailureAborts(t *testing.T) {
	id := "old-example"
	at := time.Date(2026, 12, 31, 1, 2, 3, 0, time.UTC)
	saved := Record{ID: id, Source: SourceBuiltin, Enabled: false, InstalledAt: at, UpdatedAt: at}
	store := &identityStore{memStore: newMemStore()}
	store.rows[id] = saved
	r := NewRegistry(t.TempDir(), &stopShellFaultStore{store}, rot13{}, 202611100000)
	old := &Extension{Record: saved}
	row := Record{}
	if err := r.guardHandoff(t.Context(), old, &row); !errors.Is(err, errStopShellLookup) {
		t.Fatalf("stop-shell lookup failure did not abort handoff: %v", err)
	}
}

func TestUntouchedStopShellRevision(t *testing.T) {
	at := time.Date(2026, 12, 31, 1, 2, 3, 0, time.UTC)
	base := Record{Enabled: false, InstalledAt: at, UpdatedAt: at, Config: json.RawMessage(`{}`)}
	for _, tc := range []struct {
		name   string
		change func(*Record)
		want   bool
	}{
		{name: "untouched", want: true},
		{name: "enabled", change: func(row *Record) { row.Enabled = true }},
		{name: "configured", change: func(row *Record) { row.Config = json.RawMessage(`{"proxy":"proxy.example"}`) }},
		{name: "missing installation", change: func(row *Record) { row.InstalledAt = time.Time{} }},
		{name: "newer revision", change: func(row *Record) { row.UpdatedAt = at.Add(time.Microsecond) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			if tc.change != nil {
				tc.change(&row)
			}
			if got := untouchedStopShellRevision(row); got != tc.want {
				t.Fatalf("untouchedStopShellRevision = %v, want %v", got, tc.want)
			}
		})
	}
}

func (s *handoffShellStore) ReplaceExtensionWithBuiltin(_ context.Context, old Record, keep bool, shell Record) error {
	if keep || old.ID != shell.ID || shell.Source != SourceBuiltin || shell.Enabled {
		return errors.New("expected purge and stopped built-in replacement")
	}
	s.rows[old.ID] = shell
	return nil
}

func loadStandardConflict(t *testing.T, edit func(*Record)) (*Registry, *identityStore, string, string) {
	t.Helper()
	r, store, builtin, preview := builtinHandoffFixture(t, true)
	pv, err := preview()
	if err != nil {
		t.Fatal(err)
	}
	id := builtin.ID
	if _, err := r.UpgradePlan(t.Context(), id, pv.ID, pv.Digest, nil, "test"); err != nil {
		t.Fatal(err)
	}
	row := store.rows[id]
	row.BuiltinPredecessor = false
	if edit != nil {
		edit(&row)
	}
	store.rows[id] = row
	next := NewRegistry(r.dir, &handoffShellStore{store}, rot13{}, r.build)
	var logs strings.Builder
	next.Logf = func(format string, args ...any) { fmt.Fprintf(&logs, format, args...) }
	next.AllowBuiltinHandoff(id)
	if err := next.AddStandardBuiltin(builtin, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := next.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return next, store, id, logs.String()
}

func TestLoadHandoffIdentityConflictErrorNotManagerJSON(t *testing.T) {
	r, _, id, logs := loadStandardConflict(t, nil)
	command := "personad extension uninstall " + id + " --purge"
	if !strings.Contains(logs, "source=legacy_official_market") || !strings.Contains(logs, command) {
		t.Fatal(logs)
	}
	for _, err := range []error{
		r.SetEnabled(t.Context(), id, true, "test"),
		r.SetConfig(t.Context(), id, []byte(`{}`), "test"),
		r.CheckEnable(t.Context(), id, true),
	} {
		if !errors.Is(err, ErrIdentity) || strings.Contains(err.Error(), "manager.json") || !strings.Contains(err.Error(), command) {
			t.Fatalf("unexpected conflict: %v", err)
		}
	}
	if err := r.AddHubJSON(&Manifest{ID: "configured"}, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnabled(t.Context(), "configured", false, "test"); err == nil || !strings.Contains(err.Error(), "manager.json") {
		t.Fatalf("file-managed edit: %v", err)
	}
	p := r.Snapshot("configured")
	p.bootstrapFailed = true
	if code, err := p.ReadOnlyError(); code != "bootstrap_failed" || err == nil || strings.Contains(err.Error(), "manager.json") {
		t.Fatalf("bootstrap failure: %s %v", code, err)
	}
}

func TestStandardBuiltinConflictPurgeRestoresStoppedShellAndEnables(t *testing.T) {
	r, store, id, _ := loadStandardConflict(t, nil)
	if err := r.Uninstall(t.Context(), id, true, "test"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("retention should be refused: %v", err)
	}
	if err := r.Uninstall(t.Context(), id, false, "test"); err != nil {
		t.Fatal(err)
	}
	p := r.Snapshot(id)
	if p.Record.Source != SourceBuiltin || p.Record.Enabled || p.ReadOnly() || store.rows[id].Source != SourceBuiltin || store.rows[id].Enabled {
		t.Fatal("purge did not restore a stopped built-in")
	}
	if err := r.SetEnabled(t.Context(), id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if !r.Snapshot(id).Record.Enabled || !store.rows[id].Enabled {
		t.Fatal("built-in did not stay enabled")
	}
}

func TestLoadHandoffSpoofedAndPrivateMarketRemainFailClosed(t *testing.T) {
	for name, edit := range map[string]func(*Record){
		"private": func(row *Record) {
			row.Origin, row.MarketKey, row.BuiltinPredecessor = "market:private/"+row.ID, "private-key", true
		},
		"local":    func(row *Record) { row.Origin, row.BuiltinPredecessor = "file:sample", true },
		"tampered": func(row *Record) { row.MarketKey, row.BuiltinPredecessor = "wrong-key", true },
		"unsigned with extra grants": func(row *Record) {
			row.MarketKey = ""
			row.Granted.Network = append(row.Granted.Network, "extra.example.com")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, id, logs := loadStandardConflict(t, edit)
			p := r.Snapshot(id)
			if p.Record.Enabled || p.Record.VerifiedBuiltinPredecessor() || p.Record.TrustedBuiltin() || r.ContributionProvider(t.Context(), p) ||
				!p.ReadOnly() || !errors.Is(p.problemErr, ErrIdentity) ||
				!strings.Contains(logs, "source=unofficial_or_unsigned") {
				t.Fatalf("expected isolation: %s %s", p.Problem, logs)
			}
		})
	}
}

func TestStandardBuiltinSupersedesDormantPackage(t *testing.T) {
	ctx := t.Context()
	const id = "old-example"
	before, store, preview := identityFixture(t, true, true)
	pv, err := preview(id, "", "example-market")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := before.UpgradePlan(ctx, id, pv.ID, pv.Digest, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := before.SetEnabled(ctx, id, false, "test"); err != nil {
		t.Fatal(err)
	}
	old := store.rows[id]
	r := NewRegistry(before.dir, store, rot13{}, before.build)
	m := *installed.Full
	m.Version = "3.0.0"
	if err := r.AddStandardBuiltin(&m, true, nil); err != nil {
		t.Fatal(err)
	}
	r.AllowBuiltinHandoff(id)
	r.HoldModule(id, true)
	r.CheckPreexisting = func(p *Extension) (bool, error) {
		if p.Record.MarketKey != Official.SigningKey || p.Record.Origin != MarketOrigin("example-market", id) {
			return false, ErrIdentity
		}
		return true, nil
	}
	if err := r.Load(ctx); err != nil || r.SnapshotExact(id) != nil {
		t.Fatalf("dormant load: %v", err)
	}
	r.HoldModule(id, false)
	p := r.SnapshotExact(id)
	if p == nil || p.Record.Source != SourceBuiltin || p.Record.Enabled || p.Record.Version != m.Version ||
		!p.Record.SupersedesPackage() || p.Problem != "" || !store.rows[id].UpdatedAt.Equal(old.UpdatedAt) {
		t.Fatal("live enable did not preserve the owner's disabled installation")
	}
	if err := r.SetEnabled(ctx, id, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.Load(ctx); err != nil {
		t.Fatal(err)
	}
	saved := store.rows[id]
	if !saved.Enabled || saved.Source != SourceInstalled || saved.Version != old.Version || saved.MarketKey != old.MarketKey ||
		saved.BuiltinPredecessor || !saved.ExpectedUpdatedAt.Equal(old.UpdatedAt) || !r.SnapshotExact(id).Record.SupersedesPackage() {
		t.Fatal("reload changed the rollback package or lost the switch")
	}
}
