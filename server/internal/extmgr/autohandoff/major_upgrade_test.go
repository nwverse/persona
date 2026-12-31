package autohandoff_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	upgradeFixtureID = "fixture-builtin-upgrade"
	legacyRelease    = "1.0.7"
	nextRelease      = "2.0.1"
	upgradePath      = "/api/v1/extensions/" + upgradeFixtureID + "/-/"
	marketPreview    = "/api/v1/extensions/-/catalog/preview"
	marketInstall    = "/api/v1/extensions/-/install"
)

func TestMain(m *testing.M) {
	if version := os.Getenv("PERSONA_TEST_UPGRADE_VERSION"); version != "" {
		if err := ext.Serve(context.Background(), os.Stdin, os.Stdout, ext.Program{ID: upgradeFixtureID, Version: version}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Capture the scope opened by the real process so the test can compare stored
// entries after rollback, upgrade and reconnect.
type upgradeDatabase struct {
	*db.DB
	active atomic.Pointer[extension.StorageScope]
}

func (d *upgradeDatabase) ExtensionStorage(ctx context.Context, scope extension.StorageScope, initial json.RawMessage, update db.StorageUpdate) (any, error) {
	result, err := d.DB.ExtensionStorage(ctx, scope, initial, update)
	if err == nil && scope.Start && scope.PublicID == upgradeFixtureID {
		scope.Start = false
		d.active.Store(&scope)
	}
	return result, err
}

func TestBuiltinSuccessorMajorUpgradePostgres(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture program uses a shell")
	}
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	assets := t.TempDir()
	market := httptest.NewTLSServer(http.FileServer(http.Dir(assets)))
	t.Cleanup(market.Close)
	ca := filepath.Join(assets, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: market.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	official := extension.Official
	t.Cleanup(func() { extension.Official = official })
	extension.Official.Spec = "github:example/upgrade-fixtures"
	extension.Official.SigningKey = extension.FormatSigningKey(pub)
	spec, err := extension.ParseMarket(extension.Official.Spec)
	if err != nil {
		t.Fatal(err)
	}
	marketID := extension.MarketID(spec)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"rollback-retry", "automatic-recovery", "retained-reinstall"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			setup, cancel := context.WithTimeout(ctx, time.Minute)
			address, drop, err := dbtest.Own(setup, base)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(drop)
			database, err := db.Open(ctx, address, db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(database.Close)
			store := &upgradeDatabase{DB: database}
			profile, err := os.MkdirTemp("/tmp", "upg")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(profile) })
			publish := func(version, fault string) *extension.MarketEntry {
				t.Helper()
				entry := publishUpgradeFixture(t, assets, market.URL, scenario, version, binary, fault)
				payload, err := json.Marshal(extension.MarketIndex{MarketVersion: 1, Name: "Test market", Extensions: []extension.MarketEntry{entry}})
				if err != nil {
					t.Fatal(err)
				}
				index, err := extension.SignCatalog(payload, key)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				if err := store.PutExtensionMarket(ctx, extension.MarketRecord{ID: marketID, Spec: extension.Official.Spec,
					SigningKey: extension.Official.SigningKey, Index: index, FetchedAt: &now}); err != nil {
					t.Fatal(err)
				}
				fetched, err := extension.ParseCatalog(index, extension.Official.SigningKey)
				if err != nil {
					t.Fatalf("signed catalog: %v", err)
				}
				if len(fetched.Index.Extensions) != 1 {
					t.Fatalf("signed catalog did not accept its fixture: %v", fetched.Warnings)
				}
				return &fetched.Index.Extensions[0]
			}
			entry := publish(legacyRelease, "")
			reg := extension.NewRegistry(filepath.Join(profile, "extensions"), store, nil, 0)
			reg.AllowBuiltinHandoff(upgradeFixtureID)
			if err := reg.AddBuiltin(entry.Parsed, "", true); err != nil {
				t.Fatal(err)
			}
			mk := &extension.Market{Spec: spec, TrustedKey: extension.Official.SigningKey, Client: market.Client()}
			pv, err := reg.PreviewMarket(ctx, mk, marketID, entry, upgradeFixtureID)
			if err != nil {
				t.Fatal(err)
			}
			installed, err := reg.UpgradePlan(ctx, upgradeFixtureID, pv.ID, pv.Digest, nil, "test")
			if err != nil || !installed.Record.VerifiedBuiltinPredecessor() {
				t.Fatalf("initial signed handoff: %v", err)
			}
			initial := installed.Record
			entries := map[string]storage.Entry{
				"checkpoint": {Revision: "1", Data: base64.StdEncoding.EncodeToString([]byte("page-2"))},
				"entry":      {Revision: "1", Data: base64.StdEncoding.EncodeToString([]byte("already imported"))},
			}
			initialState := storage.NewState()
			initialState.Entries = entries
			document, err := json.Marshal(initialState)
			if err != nil {
				t.Fatal(err)
			}
			seed := extension.StorageScope{Plugin: initial.StorageKey(), PublicID: initial.ID, InstalledAt: initial.InstalledAt,
				UpdatedAt: initial.UpdatedAt, Granted: initial.Granted.Storage, Run: "fixture-old-runtime", Start: true}
			if _, err := store.DB.ExtensionStorage(ctx, seed, document, func(raw json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
				return raw, nil, false, nil
			}); err != nil {
				t.Fatal(err)
			}
			space, ok, err := store.ExtensionStorageSpaceID(ctx, initial.StorageKey(), initial.InstalledAt)
			if err != nil || !ok {
				t.Fatalf("initial storage space: %v", err)
			}
			data := reg.DataDir(upgradeFixtureID)
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			checkpoint := filepath.Join(data, "checkpoint.txt")
			if err := os.WriteFile(checkpoint, []byte("page-2"), 0o600); err != nil {
				t.Fatal(err)
			}
			assertCheckpoint := func() {
				t.Helper()
				raw, err := os.ReadFile(checkpoint)
				if err != nil || string(raw) != "page-2" {
					t.Fatalf("checkpoint = %q, error = %v", raw, err)
				}
			}
			assertSpace := func(row extension.Record) {
				t.Helper()
				got, ok, err := store.ExtensionStorageSpaceID(ctx, row.StorageKey(), row.InstalledAt)
				if err != nil || !ok || got != space {
					t.Fatalf("storage space = %q, want %q, error = %v", got, space, err)
				}
				scope := store.active.Load()
				if scope == nil {
					t.Fatal("runtime did not open storage")
				}
				_, err = store.ExtensionStorageRead(ctx, *scope, func(raw json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
					saved, err := storage.Load(raw)
					if err == nil && !maps.Equal(saved.Entries, entries) {
						err = fmt.Errorf("saved entries = %v, want %v", saved.Entries, entries)
					}
					return raw, nil, false, err
				})
				if err != nil {
					t.Fatal(err)
				}
				assertCheckpoint()
			}
			start := func() upgradeHub {
				t.Helper()
				return startUpgradeFixtureHub(t, profile, ca, store)
			}
			if scenario == "retained-reinstall" {
				old := start()
				old.waitRunning(t, legacyRelease)
				old.ok(t, http.MethodDelete, upgradePath+"?keep_data=1", "")
				old.stop()
			}
			if scenario == "automatic-recovery" {
				note := extmgr.ExtensionUpgradeNote{Kind: "failed", From: legacyRelease, To: nextRelease,
					Detail: extension.ErrIdentity.Error(), At: time.Now()}
				if err := store.PutSetting(ctx, "plugin_upgrades", map[string]any{"last": map[string]extmgr.ExtensionUpgradeNote{upgradeFixtureID: note}}); err != nil {
					t.Fatal(err)
				}
			}
			var fault string
			if scenario == "rollback-retry" {
				if err := os.WriteFile(filepath.Join(data, "fail-start"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				fault = "if [ -f \"$PERSONA_PLUGIN_DATA/fail-start\" ]; then\n" +
					"  printf uncommitted > \"$PERSONA_PLUGIN_DATA/checkpoint.txt\"\n  exit 3\nfi\n"
			}
			publish(nextRelease, fault)
			hub := start()
			if scenario == "retained-reinstall" {
				incompatible := hub.preview(t, marketID, false)
				if incompatible["reconnect"] != nil {
					t.Fatal("preview offered cross-major reconnect")
				}
				code, refusal := hub.call(http.MethodPost, marketInstall, upgradePayload(incompatible))
				if code != http.StatusBadRequest || refusal["code"] != "install_failed" ||
					!strings.Contains(fmt.Sprint(refusal["error"]), "请重装兼容版本") {
					t.Fatalf("incompatible reinstall: %d %v", code, refusal)
				}
				t.Logf("incompatible reinstall: %d %v", code, refusal)
				detached, err := store.RetainedExtensionStorage(ctx, extension.StorageScope{Owner: true, PublicID: upgradeFixtureID})
				if err != nil || len(detached) != 1 || detached[0].ID != space {
					t.Fatalf("retained storage changed: %v, %v", detached, err)
				}
				assertCheckpoint()
				hub.stop()
				publish(legacyRelease, "")
				compatible := start()
				offer := compatible.preview(t, marketID, false)
				reconnect, _ := offer["reconnect"].(map[string]any)
				items, _ := reconnect["items"].([]any)
				if len(items) != 1 || items[0].(map[string]any)["source"] != space {
					t.Fatalf("compatible preview does not offer the original space: %v", reconnect)
				}
				consent := fmt.Sprintf(`{"permissions_digest":%q,"storage_confirmation":{"preview_id":%q,"choices":{%q:%q}}}`,
					offer["permissions_digest"], offer["preview_id"], offer["preview_id"], items[0].(map[string]any)["request_id"])
				compatible.ok(t, http.MethodPost, marketInstall, consent)
				compatible.ok(t, http.MethodPut, upgradePath+"enabled", `{"enabled":true}`)
				compatible.waitRunning(t, legacyRelease)
				assertSpace(fixtureInstallation(t, store))
				return
			}
			if scenario == "rollback-retry" {
				hub.waitUpgrade(t, "rolled_back", legacyRelease)
				hub.waitRunning(t, legacyRelease)
				assertSpace(fixtureInstallation(t, store))
				if err := os.Remove(filepath.Join(data, "fail-start")); err != nil {
					t.Fatal(err)
				}
				retry := hub.preview(t, marketID, true)
				hub.ok(t, http.MethodPost, upgradePath+"upgrade", upgradePayload(retry))
			} else {
				hub.waitUpgrade(t, "upgraded", nextRelease)
			}
			hub.waitRunning(t, nextRelease)
			updated := fixtureInstallation(t, store)
			if updated.InstalledAt.UnixMicro() != initial.InstalledAt.UnixMicro() || updated.StorageKey() != initial.StorageKey() ||
				updated.DataProvider() != initial.DataProvider() || !updated.VerifiedBuiltinPredecessor() {
				t.Fatalf("upgrade changed the installation: %+v", updated)
			}
			assertSpace(updated)
		})
	}
}

func fixtureInstallation(t *testing.T, store *upgradeDatabase) extension.Record {
	t.Helper()
	rows, err := store.Extensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID == upgradeFixtureID {
			return row
		}
	}
	t.Fatal("fixture installation missing")
	return extension.Record{}
}

func publishUpgradeFixture(t *testing.T, assets, marketURL, scenario, version, binary, fault string) extension.MarketEntry {
	t.Helper()
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Upgrade fixture","version":%q,
		"engines":{"plugin_protocol":1},"runtime":{"command":{%q:"run"}},
		"activation_events":["on_startup"],"permissions":{"storage":{"keys":["checkpoint","entry"]}},
		"contributes":{"ui":[{"id":"fixture","title":"Fixture","placement":"extension_page"}]}}`,
		upgradeFixtureID, version, runtime.GOOS+"-"+runtime.GOARCH)
	run := fmt.Sprintf("#!/bin/sh\n%sPERSONA_TEST_UPGRADE_VERSION=%s exec %q \"$@\"\n", fault, version, binary)
	var payload bytes.Buffer
	gz := gzip.NewWriter(&payload)
	tw := tar.NewWriter(gz)
	for _, file := range []struct{ name, content string }{{extension.ManifestFile, manifest}, {"run", run}} {
		if err := tw.WriteHeader(&tar.Header{Name: file.name, Size: int64(len(file.content)), Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(file.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	name := scenario + "-" + version + ".tar.gz"
	if err := os.WriteFile(filepath.Join(assets, name), payload.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return extension.MarketEntry{Manifest: json.RawMessage(manifest), Packages: []extension.MarketPackage{
		{URL: marketURL + "/" + name, SHA256: fmt.Sprintf("%x", sha256.Sum256(payload.Bytes())), Size: int64(payload.Len())},
	}}
}

type upgradeHub struct {
	manager *extmgr.Manager
	stop    func()
}

func startUpgradeFixtureHub(t *testing.T, profile, ca string, store *upgradeDatabase) upgradeHub {
	t.Helper()
	// The local test binary is outside the fixture package. Each test instance
	// opts it out, including after uninstall clears the saved choice.
	if err := store.PutSetting(t.Context(), "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"fixture-builtin-upgrade":false}}`)); err != nil {
		t.Fatal(err)
	}
	cfg := &extmgr.Config{Listen: ":0", Token: "test"}
	cfg.ExtensionMarket.CAFile = ca
	manager := extmgr.New(extmgr.Options{Dir: profile, Store: store, Config: cfg, Logf: t.Logf})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Error("manager did not stop")
		}
	})
	t.Cleanup(stop)
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager did not start")
	}
	return upgradeHub{manager, stop}
}

func (h upgradeHub) call(method, path, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(extwire.HeaderRole, "full")
	req.Header.Set(extwire.HeaderOwner, "1")
	req.Header.Set("Accept-Language", "zh-Hans")
	w := httptest.NewRecorder()
	h.manager.ServeHTTP(w, req)
	var result map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	return w.Code, result
}

func (h upgradeHub) ok(t *testing.T, method, path, body string) map[string]any {
	t.Helper()
	code, result := h.call(method, path, body)
	if code != http.StatusOK {
		t.Fatalf("%s %s: %d %v", method, path, code, result)
	}
	return result
}

func (h upgradeHub) preview(t *testing.T, market string, upgrade bool) map[string]any {
	t.Helper()
	pv := h.ok(t, http.MethodPost, marketPreview, fmt.Sprintf(`{"market":%q,"extension":%q}`, market, upgradeFixtureID))
	if (pv["upgrade"] == true) != upgrade {
		t.Fatalf("market preview = %v, upgrade want %v", pv, upgrade)
	}
	return pv
}

func upgradePayload(pv map[string]any) string {
	return fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"])
}

func (h upgradeHub) waitRunning(t *testing.T, version string) {
	t.Helper()
	h.waitDetail(t, 30*time.Second, func(detail map[string]any) bool {
		return detail["version"] == version && detail["status"] == "running"
	})
}

func (h upgradeHub) waitUpgrade(t *testing.T, noteKind, version string) {
	t.Helper()
	h.waitDetail(t, 4*time.Minute, func(detail map[string]any) bool {
		note, _ := detail["upgrade_note"].(map[string]any)
		return detail["version"] == version && note["to"] == nextRelease && note["kind"] == noteKind
	})
}

func (h upgradeHub) waitDetail(t *testing.T, timeout time.Duration, ready func(map[string]any) bool) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		_, detail := h.call(http.MethodGet, upgradePath, "")
		if ready(detail) {
			return
		}
		select {
		case <-tick.C:
		case <-timer.C:
			t.Fatalf("timed out waiting for extension detail: %v", detail)
		}
	}
}
