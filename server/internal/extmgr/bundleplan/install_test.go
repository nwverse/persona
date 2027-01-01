package bundleplan_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// memoryStore is the part of the host's store that markets and installing a bundle need.
type memoryStore struct {
	mu         sync.Mutex
	settings   map[string]json.RawMessage
	extensions map[string]extension.Record
	markets    map[string]extension.MarketRecord
	failPlan   error // the next plan commit fails with it
}

func (s *memoryStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.extensions)), nil
}

func (s *memoryStore) PutExtension(ctx context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extensions[r.ID] = r
	return nil
}

func (s *memoryStore) PutExtensionPlan(_ context.Context, records []extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failPlan; err != nil {
		s.failPlan = nil
		return err
	}
	for _, r := range records {
		s.extensions[r.ID] = r
	}
	return nil
}

func (s *memoryStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.extensions, id)
	return nil
}

func (*memoryStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (*memoryStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (*memoryStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (*memoryStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (s *memoryStore) ExtensionMarkets(context.Context) ([]extension.MarketRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.markets)), nil
}

func (s *memoryStore) PutExtensionMarket(_ context.Context, r extension.MarketRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markets[r.ID] = r
	return nil
}

func (s *memoryStore) DeleteExtensionMarket(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.markets, id)
	return nil
}

func (s *memoryStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *memoryStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = raw
	return nil
}

func (s *memoryStore) version(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.extensions[id].Version
}

// The manifests of the test packages. A source extension (runtime.mode "deno") can't run on the test manager: it needs
// Linux, and there a pinned source runtime that is not configured.
func sourceExtension(id, version string) string {
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Source","version":%q,"engines":{"extension_protocol":1},
		"contributes":{"connectors":[{"id":"examplesource","name":"Source","capabilities":["status","tools"]}]},
		"runtime":{"mode":"deno","source":{"entry":"src/main.ts","bundle":"bundle/main.mjs","sha256":"%s"}}}`, id, version, strings.Repeat("0", 64))
}

func plainExtension(id, version string, deps ...string) string {
	depends := make([]string, len(deps))
	for i, dep := range deps {
		depends[i] = fmt.Sprintf(`{"id":%q}`, dep)
	}
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":%q,"depends":[%s],
		"contributes":{"providers":[{"id":"%s-provider","name":%q,"base_url":"https://provider.example.com"}]}}`, id, id, version, strings.Join(depends, ","), id, id)
}

// pack is a pack; a member is an id, or an id and its version range after a space.
func pack(id, version string, members ...string) string {
	list := make([]string, len(members))
	for i, member := range members {
		id, version, _ := strings.Cut(member, " ")
		list[i] = fmt.Sprintf(`{"id":%q,"version":%q}`, id, version)
	}
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Pack","version":%q,"extension_pack":[%s]}`, id, version, strings.Join(list, ","))
}

// hub is an extension manager reading one market, driven through the routes the apps use.
type hub struct {
	t       *testing.T
	store   *memoryStore
	manager *extmgr.Manager
	market  string

	mu     sync.Mutex
	offers map[string][]byte // what the market serves, by path
}

func newHub(t *testing.T, manifests ...string) *hub {
	t.Helper()
	dir, err := os.MkdirTemp("", "bundle-") // sockets need a short path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &hub{t: t, store: &memoryStore{settings: map[string]json.RawMessage{}, extensions: map[string]extension.Record{}, markets: map[string]extension.MarketRecord{}}}
	h.publish(manifests...)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if b := h.offers[strings.TrimPrefix(r.URL.Path, "/market/")]; b != nil {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(dir, "market-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	h.manager = extmgr.New(extmgr.Options{Dir: dir, Store: h.store, Lang: func() i18n.Lang { return i18n.En }, Logf: func(string, ...any) {},
		Config: &extmgr.Config{Listen: ":18660", Token: "test", ExtensionMarket: extmgr.ExtensionMarketConfig{CAFile: ca}}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.manager.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-h.manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	h.market = h.ok("POST", "-/markets", map[string]any{"spec": srv.URL + "/market/"})["id"].(string)
	return h
}

// publish makes manifests all the market offers.
func (h *hub) publish(manifests ...string) {
	h.t.Helper()
	offers, entries := map[string][]byte{}, []any{}
	for _, manifest := range manifests {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		err := tw.WriteHeader(&tar.Header{Name: extension.ManifestFile, Mode: 0o644, Size: int64(len(manifest))})
		_, writeErr := tw.Write([]byte(manifest))
		if err = errors.Join(err, writeErr, tw.Close(), gz.Close()); err != nil {
			h.t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		name := "pkg/" + hex.EncodeToString(sum[:]) + ".tar.gz"
		offers[name] = buf.Bytes()
		entries = append(entries, map[string]any{"manifest": json.RawMessage(manifest),
			"packages": []any{map[string]any{"url": name, "sha256": hex.EncodeToString(sum[:]), "size": buf.Len()}}})
	}
	index, err := json.Marshal(map[string]any{"market_version": 1, "name": "Example", "plugins": entries})
	if err != nil {
		h.t.Fatal(err)
	}
	offers[extension.IndexFile] = index
	h.mu.Lock()
	h.offers = offers
	h.mu.Unlock()
	if h.market != "" {
		h.ok("POST", "-/markets/"+h.market+"/refresh", nil)
	}
}

func (h *hub) call(method, path string, in any) (int, map[string]any) {
	h.t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		h.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "/api/v1/extensions/"+path, bytes.NewReader(body))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1")
	w := httptest.NewRecorder()
	h.manager.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		h.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w.Code, out
}

func (h *hub) ok(method, path string, in any) map[string]any {
	h.t.Helper()
	code, out := h.call(method, path, in)
	if code != http.StatusOK {
		h.t.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

// preview is a package's preview as the apps get it.
type preview struct {
	consent                      map[string]any // what installing it sends back
	operation                    string
	bundle, unresolved, warnings []string
}

func (h *hub) preview(id string) preview {
	h.t.Helper()
	out := h.ok("POST", "-/catalog/preview", map[string]any{"market": h.market, "extension": id})
	pv := preview{operation: out["operation_id"].(string), unresolved: texts(out["unresolved"]), warnings: texts(out["warnings"])}
	refs := []any{}
	members, _ := out["bundle"].([]any)
	for _, m := range members {
		member := m.(map[string]any)
		pv.bundle = append(pv.bundle, member["manifest"].(map[string]any)["id"].(string))
		refs = append(refs, map[string]any{"preview_id": member["preview_id"], "permissions_digest": member["permissions_digest"]})
	}
	slices.Sort(pv.bundle)
	pv.consent = map[string]any{"preview_id": out["preview_id"], "permissions_digest": out["permissions_digest"], "bundle": refs}
	return pv
}

func texts(v any) (out []string) {
	list, _ := v.([]any)
	for _, x := range list {
		out = append(out, x.(string))
	}
	return out
}

// leavesOut reports whether the preview tells the owner that id is left out, and why: only the reason it can't run.
func (pv preview) leavesOut(id string) bool {
	key := "hub-extension_market.source_needs_runtime"
	if runtime.GOOS != "linux" {
		key = "hub-extension_market.source_needs_linux"
	}
	return slices.Contains(pv.warnings, i18n.T(i18n.En, "hub-extension_model.skipped_member", i18n.Args{"id": id, "why": i18n.T(i18n.En, key)}))
}

func (h *hub) installLocal(manifest string) {
	h.t.Helper()
	dir := h.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o600); err != nil {
		h.t.Fatal(err)
	}
	out := h.ok("POST", "-/preview", map[string]any{"source": "dir:" + dir})
	h.ok("POST", "-/install", map[string]any{"preview_id": out["preview_id"], "permissions_digest": out["permissions_digest"]})
}

func (h *hub) wantInstalled(versions map[string]string) {
	h.t.Helper()
	for id, want := range versions {
		if got := h.store.version(id); got != want {
			h.t.Errorf("%s installed at %q, want %q", id, got, want)
		}
	}
}

// Members this manager can't run, a nested pack's included, are left out with their reason and the rest install (#52245).
func TestPackInstallsWithoutMembersThisHubCantRun(t *testing.T) {
	h := newHub(t, pack("pack", "1.0.0", "source", "plain", "inner"), pack("inner", "1.0.0", "nested-source", "other"),
		sourceExtension("source", "1.0.0"), sourceExtension("nested-source", "1.0.0"), plainExtension("plain", "1.0.0"), plainExtension("other", "1.0.0"))
	pv := h.preview("pack")
	if len(pv.unresolved) > 0 || !slices.Equal(pv.bundle, []string{"inner", "other", "plain"}) {
		t.Fatalf("unresolved %q, bundle %v", pv.unresolved, pv.bundle)
	}
	if !pv.leavesOut("source") || !pv.leavesOut("nested-source") {
		t.Fatalf("no clean notice: %q", pv.warnings)
	}
	h.ok("POST", "-/install", pv.consent)
	h.wantInstalled(map[string]string{"pack": "1.0.0", "inner": "1.0.0", "plain": "1.0.0", "other": "1.0.0", "source": "", "nested-source": ""})
}

// A nested pack none of whose members can run here is left out like them, and the rest of the outer pack installs.
func TestPackLeavesOutNestedPackWithNoCompatibleMember(t *testing.T) {
	h := newHub(t, pack("pack", "1.0.0", "plain", "middle"), pack("middle", "1.0.0", "inner"), pack("inner", "1.0.0", "source"),
		sourceExtension("source", "1.0.0"), plainExtension("plain", "1.0.0"))
	pv := h.preview("pack")
	if len(pv.unresolved) > 0 || !slices.Equal(pv.bundle, []string{"plain"}) || !pv.leavesOut("source") || len(pv.warnings) != 3 {
		t.Fatalf("unresolved %q, bundle %v, warnings %q", pv.unresolved, pv.bundle, pv.warnings)
	}
	h.ok("POST", "-/install", pv.consent)
	h.wantInstalled(map[string]string{"pack": "1.0.0", "plain": "1.0.0", "middle": "", "inner": "", "source": ""})
}

// What an extension depends on is never left out, a pack with nothing in it included, and a pack none of whose members,
// nested packs' too, can run here does not install.
func TestPackBlockedByHardDependencyOrNoCompatibleMember(t *testing.T) {
	h := newHub(t, sourceExtension("source", "1.0.0"), plainExtension("plain", "1.0.0"), plainExtension("needs-source", "1.0.0", "source"),
		pack("inner", "1.0.0", "source"), pack("middle", "1.0.0", "inner"), plainExtension("needs-inner", "1.0.0", "inner"),
		pack("hard", "1.0.0", "source", "plain", "needs-source"), pack("hard-pack", "1.0.0", "plain", "inner", "needs-inner"),
		pack("nested", "1.0.0", "inner"), pack("nested-twice", "1.0.0", "source", "inner", "middle"))
	for id, blocker := range map[string]string{
		"inner": "source", "hard": "source", "needs-inner": "inner", "hard-pack": "inner", "nested": "inner", "nested-twice": "middle",
	} {
		t.Run(id, func(t *testing.T) {
			pv := h.preview(id)
			prefix, _, _ := strings.Cut(i18n.T(i18n.En, "hub-extension_model.unresolved", i18n.Args{"id": blocker, "why": "\x00"}), "\x00")
			if !slices.ContainsFunc(pv.unresolved, func(why string) bool { return strings.HasPrefix(why, prefix) }) {
				t.Fatalf("%s is not what blocks: %q", blocker, pv.unresolved)
			}
			if code, out := h.call("POST", "-/install", pv.consent); code == http.StatusOK || h.store.version(id) != "" {
				t.Fatalf("installed: %d %v", code, out)
			}
		})
	}
}

// Only a member that is not installed can be left out: an installed version out of the pack's range blocks it, whether it
// was there at the preview or came between the preview and the commit.
func TestPackBlockedByInstalledMemberOutOfRange(t *testing.T) {
	for _, when := range []string{"before preview", "after preview"} {
		t.Run(when, func(t *testing.T) {
			h := newHub(t, pack("pack", "1.0.0", "plain", "source >=2.0.0"), sourceExtension("source", "2.0.0"), plainExtension("plain", "1.0.0"))
			if when == "before preview" {
				h.installLocal(plainExtension("source", "1.0.0"))
			}
			pv := h.preview("pack")
			if blocked := len(pv.unresolved) > 0; blocked != (when == "before preview") || blocked == pv.leavesOut("source") {
				t.Fatalf("unresolved %q, warnings %q", pv.unresolved, pv.warnings)
			}
			if when == "after preview" {
				h.installLocal(plainExtension("source", "1.0.0"))
			}
			if code, out := h.call("POST", "-/install", pv.consent); code == http.StatusOK {
				t.Fatalf("installed over a member out of range: %v", out)
			}
			h.wantInstalled(map[string]string{"pack": "", "plain": "", "source": "1.0.0"})
		})
	}
}

// A retry goes on by itself only when it leaves out what the owner agreed to: a member that stopped being installable
// since then asks again.
func TestPackRetryAsksAgainWhenSkippedMembersChange(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			thePack, plain := pack("pack", "1.0.0", "plain", "source"), plainExtension("plain", "1.0.0")
			source := sourceExtension("source", "1.0.0")
			if changed {
				source = plainExtension("source", "1.0.0")
			}
			h := newHub(t, thePack, plain, source)
			pv := h.preview("pack")
			if len(pv.unresolved) > 0 || pv.leavesOut("source") == changed {
				t.Fatalf("unresolved %q, warnings %q", pv.unresolved, pv.warnings)
			}
			h.store.mu.Lock()
			h.store.failPlan = errors.New("commit failed")
			h.store.mu.Unlock()
			if code, out := h.call("POST", "-/install", pv.consent); code == http.StatusOK {
				t.Fatalf("the failed commit installed: %v", out)
			}
			h.publish(thePack, plain, sourceExtension("source", "1.0.1"))
			code, out := h.call("POST", "-/operations/"+pv.operation+"/retry", nil)
			if code != http.StatusAccepted {
				t.Fatalf("retry: %d %v", code, out)
			}
			next := out["operation"].(map[string]any)["id"].(string)
			want, installed := "succeeded", "1.0.0"
			if changed {
				want, installed = "needs_consent", ""
			}
			var op map[string]any
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for deadline := time.After(30 * time.Second); ; {
				if op = h.ok("GET", "-/operations/"+next, nil); op["state"] != "running" {
					break
				}
				select {
				case <-tick.C:
				case <-deadline:
					t.Fatalf("the retry did not finish: %v", op)
				}
			}
			if op["state"] != want {
				t.Fatalf("retry %v, want %s: %v", op["state"], want, op)
			}
			h.wantInstalled(map[string]string{"pack": installed, "plain": installed, "source": ""})
		})
	}
}

// A pack version that adds a member this manager can't run waits for the owner, who sees the notice, and then upgrades.
func TestPackUpgradeWithIncompatibleMemberWaitsForConsent(t *testing.T) {
	plain, source := plainExtension("plain", "1.0.0"), sourceExtension("source", "1.0.0")
	h := newHub(t, pack("pack", "1.0.0", "plain"), plain, source)
	h.ok("POST", "-/install", h.preview("pack").consent)
	h.publish(pack("pack", "2.0.0", "plain", "source"), plain, source)
	var state any
	for _, x := range h.ok("GET", "-/upgrades", nil)["upgrades"].([]any) {
		if up := x.(map[string]any); up["id"] == "pack" {
			state = up["state"]
		}
	}
	if state != "needs_permission" {
		t.Fatalf("the upgrade does not wait for the owner: %v", state)
	}
	h.wantInstalled(map[string]string{"pack": "1.0.0"})
	pv := h.preview("pack")
	if !pv.leavesOut("source") {
		t.Fatalf("no notice: %q", pv.warnings)
	}
	h.ok("POST", "pack/-/upgrade", pv.consent)
	h.wantInstalled(map[string]string{"pack": "2.0.0", "source": ""})
}
