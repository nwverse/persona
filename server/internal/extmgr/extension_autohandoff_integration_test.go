package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// autoHandoffHub builds a store-backed Manager with the fixture registered for automatic handoff; persist true makes the owner's first switch so it has a finalized row, false keeps it memory-only.
func autoHandoffHub(t *testing.T, auto bool, persist ...bool) (*Manager, string, *extension.Registry, *extensionStore) {
	t.Helper()
	h, phone, _ := marketHub(t)
	initial, err := json.Marshal(storage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	mem := &storageMemory{data: initial}
	store := &standardStore{&marketTestStore{newExtensionStore()}, mem}
	h.store = store
	h.opts.Store = store
	storeBase := store.marketTestStore.extensionStore
	h.SyncModules(moduleswitch.Set{}) // the fixture module is not the harness's default-off set
	desc := standardFixture()
	desc.AutoHandoff = auto
	reg, ctx := restartWithBuiltin(t, h, standardID, desc), t.Context()
	if len(persist) == 0 || persist[0] {
		if err := reg.SetEnabled(ctx, standardID, false, "test"); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetEnabled(ctx, standardID, true, "test"); err != nil {
			t.Fatal(err)
		}
	}
	h.startExtensions(ctx)
	return h, phone, reg, storeBase
}

// settingsForTest reads persisted upgrade settings through the loop's load path.
func (u *extensionUpgrades) settingsForTest(ctx context.Context) (extensionUpgradeSettings, error) {
	if err := u.load(ctx); err != nil {
		return extensionUpgradeSettings{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.settings.clone(), nil
}

// publishFixtureMarket stages dir as the official signed market and returns its id and entry.
func publishFixtureMarket(t *testing.T, h *Manager, phone, dir string) (string, extension.MarketRecord, *extension.MarketEntry) {
	t.Helper()
	mid := stageOfficialVoice(t, h, phone, dir)
	rec, entry, err := h.marketEntry(mid, standardID)
	if err != nil {
		t.Fatal(err)
	}
	return mid, rec, entry
}

// fixtureMarketDir writes an official package of version v whose program re-enters this binary as run-fixture.
func fixtureMarketDir(t *testing.T, v string) string {
	t.Helper()
	dir := t.TempDir()
	manifest := strings.ReplaceAll(string(standardFixture().Manifest), "1.0.0", v)
	manifest = strings.ReplaceAll(manifest, `"on_call"`, `"on_startup"`)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(selfExecutable()) + " run-fixture " + v + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func TestAutoHandoffZeroSilentInstall(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		auto     bool
		persist  bool
		setup    func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore)
		eligible bool
	}{
		{name: "opt out", auto: false, persist: true, eligible: false},
		{name: "disabled row", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				if err := reg.SetEnabled(ctx, standardID, false, "test"); err != nil {
					t.Fatal(err)
				}
			}, eligible: false},
		{name: "uninstalled shell", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				store.mu.Lock()
				row := store.rows[standardID]
				row.UpdatedAt = time.Time{}
				store.rows[standardID] = row
				store.mu.Unlock()
			}, eligible: false},
		{name: "module switch off", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				// HoldModule is keyed by the same id the eligibility predicate reads.
				reg.HoldModule(standardID, true)
			}, eligible: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, phone, reg, store := autoHandoffHub(t, tc.auto, tc.persist)
			if tc.setup != nil {
				tc.setup(t, h, reg, store)
			}
			if tc.name != "module switch off" {
				if p := reg.SnapshotExact(standardID); p != nil {
					if got := h.autoHandoffEligible(p); got != tc.eligible {
						t.Fatalf("eligibility = %v, want %v", got, tc.eligible)
					}
				}
			}
			dir := fixtureMarketDir(t, "9.9.9")
			publishFixtureMarket(t, h, phone, dir)
			u := h.extensionUpgrades()
			u.upgrade(ctx)
			if got := reg.SnapshotExact(standardID); got != nil && got.Record.Source == extension.SourceInstalled {
				t.Fatalf("automatic loop created a market install from an ineligible slot: %+v", got.Record)
			}
			if rows := store.rows[standardID]; rows.Source == extension.SourceInstalled {
				t.Fatalf("persisted row became market-installed: %+v", rows)
			}
		})
	}
}

// An unsaved built-in's package continues the running installation and is saved as it stands; the owner is told once.
func TestAutoHandoffNeverChanged(t *testing.T) {
	ctx := t.Context()
	h, phone, _ := unsavedBuiltinHub(t, true)
	reg := h.extensions.reg
	before := reg.SnapshotExact(standardID).Record
	publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
	h.extensionUpgrades().upgrade(ctx)
	got := reg.SnapshotExact(standardID).Record
	if got.Source != extension.SourceInstalled || !got.Enabled || !got.VerifiedLegacyDataOwner() || !got.InstalledAt.Equal(before.InstalledAt) {
		t.Fatalf("not the same installation: %+v", got)
	}
	waitLong(t, "the upgraded note", func() bool {
		s, err := h.extensionUpgrades().settingsForTest(ctx)
		return err == nil && s.Last[standardID].Kind == "upgraded"
	})
	if _, err := h.rollbackExtension(ctx, standardID, "test"); err != nil {
		t.Fatal(err)
	}
	h.extensionUpgrades().upgrade(ctx)
	if p := reg.SnapshotExact(standardID); p.Record.Source != extension.SourceBuiltin || !p.Record.Enabled {
		t.Fatalf("after the rollback: %+v", p.Record)
	}
}

// Nothing is saved/installed when the package asks for more or auto-upgrades are off.
func TestAutoHandoffNeverChangedStillWaits(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		dir         func(*testing.T) string
		off         bool
	}{
		{"more permissions", upgradeNeedsConsent, moreNetworkDir, false},
		{"automatic upgrades off", upgradeOff, func(t *testing.T) string { return fixtureMarketDir(t, "9.9.9") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, phone, store := unsavedBuiltinHub(t, true)
			u := h.extensionUpgrades()
			if tc.off {
				if err := u.change(t.Context(), func(s *extensionUpgradeSettings) { s.Off = []string{standardID} }); err != nil {
					t.Fatal(err)
				}
			}
			publishFixtureMarket(t, h, phone, tc.dir(t))
			u.upgrade(t.Context())
			if _, list := handoffShown(t, h, phone, standardID); list != tc.state {
				t.Fatalf("handoff = %q, want %q", list, tc.state)
			}
			requireNoRow(t, store)
		})
	}
}

// unreadableRowsStore is a store whose installations cannot be read while broken is set; everything else works.
type unreadableRowsStore struct {
	*standardStore
	broken atomic.Bool
}

func (s *unreadableRowsStore) Extensions(ctx context.Context) ([]extension.Record, error) {
	if s.broken.Load() {
		return nil, errors.New("connection lost")
	}
	return s.standardStore.Extensions(ctx)
}

// An unreadable store fails closed (blocked); nothing is saved and the program keeps running.
func TestAutoHandoffUnreadableStore(t *testing.T) {
	for _, saved := range []bool{false, true} {
		ctx := t.Context()
		h, phone, _, rows := autoHandoffHub(t, true, saved)
		store := &unreadableRowsStore{standardStore: h.store.(*standardStore)}
		h.store = store
		desc := standardFixture()
		desc.AutoHandoff, desc.Manifest = true, bytes.Replace(desc.Manifest, []byte(`"on_call"`), []byte(`"on_startup"`), 1)
		reg := restartWithBuiltin(t, h, standardID, desc)
		h.extensions.apply(ctx, standardID)
		running := func() bool { return h.extensions.view(ctx, reg.SnapshotExact(standardID)).Status == "running" }
		waitLong(t, "the built-in to run", running)
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		before, was := h.extensions.get(standardID), rows.rows[standardID]
		store.broken.Store(true)
		if _, list := handoffShown(t, h, phone, standardID); list != autohandoff.Blocked {
			t.Errorf("saved %v: handoff = %q, want blocked", saved, list)
		}
		h.extensionUpgrades().upgrade(ctx)
		if got := rows.rows[standardID]; !reflect.DeepEqual(got, was) || h.extensions.get(standardID) != before || !running() {
			t.Errorf("saved %v: saved or stopped: %+v", saved, got)
		}
		store.broken.Store(false)
		if _, list := handoffShown(t, h, phone, standardID); list != upgradeAvailable {
			t.Errorf("saved %v: readable again: handoff = %q", saved, list)
		}
	}
}

// An owner switch-off mid-handoff leaves it off and built in; a refused package leaves it on as it stood.
func TestAutoHandoffNeverChangedFailsClosed(t *testing.T) {
	for _, off := range []bool{true, false} {
		h, phone, _ := unsavedBuiltinHub(t, true)
		reg, u := h.extensions.reg, h.extensionUpgrades()
		publishFixtureMarket(t, h, phone, fixtureMarketDir(t, "9.9.9"))
		p := reg.SnapshotExact(standardID)
		up, rec, e, ok := u.candidate(p)
		if !ok || up.State != upgradeAvailable {
			t.Fatalf("candidate = %+v, %v", up, ok)
		}
		if off {
			if err := reg.SetEnabled(t.Context(), standardID, false, "owner"); err != nil {
				t.Fatal(err)
			}
		} else {
			reg.PlanGuard = func(context.Context, []*extension.Preview) (func(), error) { return nil, extension.ErrSettingsMoved }
		}
		u.install(t.Context(), p, rec, e, up)
		got := reg.SnapshotExact(standardID).Record
		if got.Source != extension.SourceBuiltin || got.Enabled == off || got.MemoryOnlyBuiltin() {
			t.Fatalf("owner switched it off %v: %+v", off, got)
		}
		if s, err := u.settingsForTest(t.Context()); err != nil || s.Last[standardID].Kind != upgradeFailed {
			t.Fatalf("the reason was not kept: %+v, %v", s.Last, err)
		}
	}
}

// The official package takes the row over unattended only when it is on and asks for nothing more; otherwise the row stays and the owner is told once.
func TestOrphanAdoptedAutomatically(t *testing.T) {
	ctx := t.Context()
	same := func(t *testing.T) string { return fixtureMarketDir(t, "9.9.9") }
	off := func(r *extension.Registry, _ *extensionUpgrades) error {
		return r.SetEnabled(ctx, standardID, false, "test")
	}
	badPackage := func(t *testing.T) string {
		dir := fixtureMarketDir(t, "9.9.9")
		editManifest(t, dir, func(m map[string]any) {
			ui := m["contributes"].(map[string]any)["ui"].([]any)
			m["contributes"].(map[string]any)["ui"] = []any{ui[1]} // drop the frozen "home" contribution
		})
		return dir
	}
	for _, tc := range []struct {
		name    string
		dir     func(*testing.T) string
		set     func(*extension.Registry, *extensionUpgrades) error
		state   string
		taken   bool
		consent bool
	}{
		{"on", same, nil, upgradeAvailable, true, false},
		{"asks for more", moreNetworkDir, nil, upgradeNeedsConsent, false, false},
		{"off", same, off, "", false, false},
		{"automatic upgrades off", same, func(_ *extension.Registry, u *extensionUpgrades) error {
			return u.change(ctx, func(s *extensionUpgradeSettings) { s.Off = []string{standardID} })
		}, upgradeOff, false, false},
		{"retired entry needs consent", same, nil, upgradeNeedsConsent, false, true},
		{"retired consent switched off", same, off, "", false, true},
		{"retired consent incompatible package", badPackage, nil, upgradeIncompatible, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, phone, reg, store := autoHandoffHub(t, true)
			if tc.set != nil && tc.set(reg, h.extensionUpgrades()) != nil {
				t.Fatal("not set")
			}
			if tc.consent {
				consentRetired(t, standardID)
			}
			reg = restartWithBuiltin(t, h, standardID, builtinext.StandardExtension{})
			before, u := store.rows[standardID], h.extensionUpgrades()
			unchanged := func() bool {
				return reflect.DeepEqual(store.rows[standardID], before) && reg.SnapshotExact(standardID) == nil
			}
			if u.upgrade(ctx); !unchanged() {
				t.Fatal("changed without a market")
			}
			_, rec, entry := publishFixtureMarket(t, h, phone, tc.dir(t))
			if tc.consent {
				if h.builtinAutoMarketUpgrade(rec, entry) {
					t.Fatal("auto upgrade must refuse consent orphan")
				}
				up, _, _, found := u.candidate(reg.Orphan(standardID))
				if (tc.state == "" && found) || (tc.state != "" && (!found || up.State != tc.state)) {
					t.Fatalf("consent orphan %+v found=%v want %q", up, found, tc.state)
				}
				if tc.state == upgradeNeedsConsent {
					d := i18n.T(i18n.ZhHans, "hub-extension_autoupgrade.handoff_individual")
					if !up.individual || up.Detail != d || len(reviewShown(t, h, phone, "").HandoffReview) != 0 {
						t.Fatalf("consent orphan %+v", up)
					}
				}
			}
			if ups := reviewShown(t, h, phone, "").Upgrades; (len(ups) == 0) != (tc.state == "") || len(ups) > 0 && ups[0].State != tc.state {
				t.Fatalf("listed as %+v, want %q", ups, tc.state)
			}
			u.upgrade(ctx)
			u.upgrade(ctx)
			if !tc.taken {
				if s, err := u.settingsForTest(ctx); !unchanged() || err != nil || (s.Notified[standardID] != "") != (tc.state == upgradeNeedsConsent) {
					t.Fatalf("%+v; told: %+v, %v", store.rows[standardID], s.Notified, err)
				}
				return
			}
			waitLong(t, "the package to run and the owner to be told", func() bool {
				s, err := u.settingsForTest(ctx)
				return err == nil && s.Last[standardID].Kind == "upgraded" && h.extensions.view(ctx, reg.SnapshotExact(standardID)).Status == "running"
			})
			if got := reg.SnapshotExact(standardID).Record; !got.VerifiedLegacyDataOwner() || !got.Enabled || !got.InstalledAt.Equal(before.InstalledAt) {
				t.Fatalf("not the same installation: %+v", got)
			}
		})
	}
}

func consentRetired(t *testing.T, id string) {
	t.Helper()
	saved := extension.RetiredBuiltinsSnapshotForTest()
	has := func(x string) bool { _, ok := builtinext.LookupProgram(x); return ok }
	extension.SetRetiredBuiltins(map[string]extension.RetiredBuiltin{id: extension.NewRetiredBuiltin(json.RawMessage(`{"id":"` + id + `"}`)).WithConsentRequired()}, has)
	t.Cleanup(func() { extension.SetRetiredBuiltins(saved, has) })
}

func TestAutoHandoffFirstHandoffSkipsVersionOrdering(t *testing.T) {
	h, phone, reg, _ := autoHandoffHub(t, true)
	dir := fixtureMarketDir(t, "0.9.0")
	mid, _, _ := publishFixtureMarket(t, h, phone, dir)
	u := h.extensionUpgrades()
	p := reg.SnapshotExact(standardID)
	up, _, _, ok := u.candidateIn(p, "en")
	if !ok {
		t.Fatal("lower/equal market release must still be a first-handoff candidate")
	}
	if up.To != "0.9.0" || up.State != upgradeAvailable {
		t.Fatalf("candidate = %+v (mid %s)", up, mid)
	}

	row := p.Record
	row.Source = extension.SourceInstalled
	row.BuiltinPredecessor = true
	row.Origin = "market:" + mid + "/" + standardID
	row.Version = "2.0.0"
	row.MarketKey = "key"
	cut := &extension.Extension{Record: row, Full: p.Full, Manifest: p.Manifest}
	if _, _, _, ok := u.candidateIn(cut, "en"); ok {
		t.Fatal("post-cutover downgrade must not be a candidate")
	}
}

func TestAutoHandoffFullCyclePersistenceAndRetry(t *testing.T) {
	ctx := t.Context()
	h, phone, reg, _ := autoHandoffHub(t, true)
	h.startExtensions(ctx)
	// The on_call fixture is stopped until a call holds it; the market successor is rewritten to on_startup.
	waitLong(t, "builtin fixture runtime created", func() bool {
		hp := h.extensions.get(standardID)
		return hp != nil && hp.proc != nil
	})

	dir := fixtureMarketDir(t, "2.0.0")
	mid, _, _ := publishFixtureMarket(t, h, phone, dir)
	u := h.extensionUpgrades()
	u.upgrade(ctx)

	waitLong(t, "market handoff committed", func() bool {
		p := reg.SnapshotExact(standardID)
		return p != nil && p.Record.Source == extension.SourceInstalled && p.Record.Version == "2.0.0"
	})
	waitLong(t, "market package running and note upgraded", func() bool {
		p := reg.SnapshotExact(standardID)
		return p != nil && h.extensions.view(ctx, p).Status == "running"
	})
	if cur := reg.SnapshotExact(standardID); !cur.Record.BuiltinPredecessor || cur.Record.StorageKey() != standardID ||
		cur.Record.InstalledAt.IsZero() || !cur.Record.Enabled {
		t.Fatalf("handoff identity/state wrong: %+v", cur.Record)
	}
	waitLong(t, "upgraded note persisted", func() bool {
		s, err := u.settingsForTest(ctx)
		return err == nil && s.Last[standardID].Kind == "upgraded"
	})

	// Automatic rollback restores the compiled built-in and records the verdict; the skip survives reload.
	key := reg.SnapshotExact(standardID).Record.StorageKey()
	if _, err := reg.Rollback(ctx, standardID, "hub"); err != nil {
		t.Fatalf("rollback after handoff: %v", err)
	}
	u.watched(ctx, standardID, "2.0.0", "2.0.0", watchRolledBack, "startup failed")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Skipped[key] != "2.0.0" || s.SkippedBy[key] != "" {
		t.Fatalf("skip not persisted: %+v", s.Skipped)
	}
	u2 := h.extensionUpgrades()
	u2.loaded = false
	if err := u2.load(ctx); err != nil {
		t.Fatal(err)
	}
	up, _, _, ok := u2.candidateIn(reg.SnapshotExact(standardID), "en")
	if !ok || up.State != upgradeSkipped || up.To != "2.0.0" {
		t.Fatalf("skipped version must persist across reload: %+v ok=%v", up, ok)
	}

	u.rolledBackByUser(ctx, standardID, "2.0.0")
	u3 := h.extensionUpgrades()
	u3.loaded = false
	_ = u3.load(ctx)
	up, _, _, _ = u3.candidateIn(reg.SnapshotExact(standardID), "en")
	if up.SkippedBy != skippedByUser {
		t.Fatalf("user rollback reason missing: %+v", up)
	}

	u.mu.Lock()
	if u.failed == nil {
		u.failed = map[string]string{}
	}
	u.failed[key] = "2.0.0"
	u.mu.Unlock()
	ms := h.marketsState()
	ms.mu.Lock()
	if st := ms.byID[mid]; st != nil {
		st.rec.FetchedAt = nil
	}
	ms.mu.Unlock()
	u.readMarkets(ctx)
	u.mu.Lock()
	_, stillFailed := u.failed[key]
	u.mu.Unlock()
	if stillFailed {
		t.Fatal("a fresh official market refresh did not clear the builtin slot's failed marker")
	}
}

func TestWatchUpgradeManualNilProcessDoesNotRollBack(t *testing.T) {
	h, _, reg, _ := autoHandoffHub(t, true)
	id := standardID
	p := reg.SnapshotExact(id)
	ps := h.extensions
	hp := &hubExtension{id: id, status: host.StateError, err: errors.New("bwrap unavailable")}
	ps.mu.Lock()
	ps.byID[id] = hp
	ps.mu.Unlock()
	verdict, _ := ps.watchUpgrade(t.Context(), p, hp, nil, false)
	if verdict != watchConfirmed {
		t.Fatalf("manual owner handoff must keep the row, verdict=%v", verdict)
	}
}

// The unattended path never reports a missing/failed instance as success; a failed rollback commit becomes a persistent slot block.
func TestWatchUpgradeAutomaticNilProcessRollbackFailureIsHonest(t *testing.T) {
	h, _, reg, _ := autoHandoffHub(t, true)
	id := standardID
	p := reg.SnapshotExact(id)
	ps := h.extensions
	hp := &hubExtension{id: id, status: host.StateError, err: errors.New("instance failed")}
	ps.mu.Lock()
	ps.byID[id] = hp
	ps.mu.Unlock()
	verdict, why := ps.watchUpgrade(t.Context(), p, hp, nil, true)
	if verdict != watchRollbackFailed {
		t.Fatalf("automatic instance failure verdict = %v, want watchRollbackFailed (why=%q)", verdict, why)
	}
	u := h.extensionUpgrades()
	u.watched(t.Context(), id, "1.0.0", "2.0.0", verdict, why)
	s, err := u.settingsForTest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := reg.SnapshotExact(id).Record.StorageKey()
	if s.Blocked[key] != blockedRollbackFailed {
		t.Fatalf("rollback failure must block the slot, got %+v", s.Blocked)
	}
}

func TestRestoreUpgradeBackupFailureIsRecorded(t *testing.T) {
	h, _, _, _ := autoHandoffHub(t, true)
	ps := h.extensions
	key := ps.reg.StorageKeyOf(standardID)
	held := pendingBackup{from: "1.0.0", to: "2.0.0", backup: filepath.Join(ps.reg.BackupDir(standardID), "missing.tar.gz")}
	if err := ps.restoreUpgradeBackup(standardID, held); err == nil {
		t.Fatal("expected restore failure for a missing archive")
	}
	if err := ps.upgradeBackups.takeRestoreFailure(key, "2.0.0"); err == nil {
		t.Fatal("restore failure was not recorded for watchUpgrade")
	}
}

func TestWatchedBlockPersistsAndPrecedesAvailability(t *testing.T) {
	ctx := t.Context()
	h, phone, reg, _ := autoHandoffHub(t, true)
	u := h.extensionUpgrades()
	key := reg.SnapshotExact(standardID).Record.StorageKey()
	u.watched(ctx, standardID, "1.0.0", "2.0.0", watchRollbackFailed, "commit lost")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked[key] != blockedRollbackFailed {
		t.Fatalf("slot not blocked: %+v", s.Blocked)
	}
	dir := fixtureMarketDir(t, "3.0.0")
	publishFixtureMarket(t, h, phone, dir)
	up, _, _, ok := u.candidateIn(reg.SnapshotExact(standardID), "en")
	if !ok || up.State != upgradeFailed {
		t.Fatalf("blocked slot must not become available: %+v ok=%v", up, ok)
	}
	u.clearBlock(ctx, key)
	s2, _ := u.settingsForTest(ctx)
	if s2.Blocked[key] != "" {
		t.Fatal("manual action must clear the block")
	}
}

// A manual upgrade whose watch confirms success clears an earlier persistent Blocked marker, like the automatic and explicit-rollback paths.
func TestWatchedManualConfirmedClearsBlocked(t *testing.T) {
	ctx := t.Context()
	h, _, reg, _ := autoHandoffHub(t, true)
	u := h.extensionUpgrades()
	id := standardID
	key := reg.SnapshotExact(id).Record.StorageKey()
	to := reg.SnapshotExact(id).Record.Version
	if err := u.change(ctx, func(s *extensionUpgradeSettings) {
		if s.Blocked == nil {
			s.Blocked = map[string]string{}
		}
		s.Blocked[key] = blockedRollbackFailed
	}); err != nil {
		t.Fatal(err)
	}

	u.watched(ctx, id, "1.0.0", to, watchConfirmed, "")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked[key] != "" {
		t.Fatalf("manual confirmed upgrade must clear Blocked, got %+v", s.Blocked)
	}
}
