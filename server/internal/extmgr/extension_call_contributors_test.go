package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// contributorManifest is a declarative extension that contributes item to example-search's exported point sources
// when item is not empty (version, configuration: the rest of it).
func contributorManifest(id, version, item, configuration string) string {
	contributes := `"providers":[{"id":"` + id + `-p","name":"P","base_url":"https://p.example.com"}]`
	if item != "" {
		contributes += `,"example-search.sources":[{"id":"` + item + `"}]`
	}
	if configuration != "" {
		configuration = `,"configuration":` + configuration
	}
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":%q,"depends":[{"id":"example-search"}],"contributes":{%s}%s}`,
		id, id, version, contributes, configuration)
}

// An exporter granted extensions.call_contributors calls the own HTTP of exactly the extensions in its
// contributions_to_me, answered on each request from the registry as it is then: one that stops contributing
// (switched off, an item turned off, settings missing, upgraded away, uninstalled) is refused with the same token, and
// one that starts is let in without a new one. Never itself, never the hub's /-/ endpoints, never by a token that was
// not granted it by name. The hub asks the manager on every request (extensions.authorize); the paths are matched on
// the manager's mux (routes sets it).
func TestCallContributors(t *testing.T) {
	h, _ := extensionTestHub(t)
	reg := h.extensions.reg
	ctx := t.Context()
	h.routes()
	install := func(manifest string) {
		t.Helper()
		pv, err := reg.Preview(ctx, "dir:"+declarativePackage(t, manifest), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
			t.Fatal(err)
		}
	}
	install(`{"manifest_version":1,"id":"example-search","name":"Search","version":"1.0.0",
		"exports":{"extension_points":[{"id":"sources","version":1}]},
		"contributes":{"providers":[{"id":"example-search-p","name":"P","base_url":"https://p.example.com"}]}}`)
	install(contributorManifest("example-notes", "1.0.0", "notes", ""))
	install(contributorManifest("example-other", "1.0.0", "", "")) // depends on the exporter, contributes nothing to it
	// The literal ID remains independently grantable.
	install(contributorManifest("contributors", "1.0.0", "", ""))

	tok := h.extTokens.issue("example-search", "Search", []string{extension.ScopeCallContributors})
	authorize := func(tok, path string) extwire.Authorized {
		return h.authorize(extwire.Authorize{Hash: hashToken(tok), Pattern: "/api/v1/extensions/", Method: http.MethodPost, Path: path})
	}
	opens := func(id string) bool {
		t.Helper()
		a := authorize(tok, "/api/v1/extensions/"+id+"/commands")
		if a.Extension != "example-search" || a.Scope != extension.ScopeCallPrefix+id {
			t.Fatalf("%s: %+v", id, a)
		}
		return a.OK
	}
	if !opens("example-notes") {
		t.Fatal("a contributor is refused")
	}
	for _, id := range []string{"example-other", "contributors", "example-search", "example-missing"} {
		if opens(id) {
			t.Fatalf("%s opens without contributing", id)
		}
	}
	// The hub's own endpoints under /-/, however they are spelled, are no contributor's HTTP.
	for _, path := range []string{"/api/v1/extensions/example-notes/-/config", "/api/v1/extensions/example-notes/%2D/config",
		"/api/v1/extensions/example-notes/-/machines/m1/x", "/api/v1/extensions/example-notes/-/enabled"} {
		if a := authorize(tok, path); a.OK {
			t.Fatalf("%s: %+v", path, a)
		}
	}
	// Not by any other token: no grant, an unrelated single-ID grant, or the EveryScope slice.
	for _, other := range []string{
		h.extTokens.issue("example-plain", "Plain", []string{extension.ScopeKBRead}),
		h.extTokens.issue("example-named", "Named", []string{extension.ScopeCallPrefix + "example-other"}),
		h.extTokens.issue("example-every", "Every", extension.EveryScope()),
	} {
		if a := authorize(other, "/api/v1/extensions/example-notes/commands"); a.OK {
			t.Fatalf("a token without the grant: %+v", a)
		}
	}
	literal := h.extTokens.issue("example-literal", "Literal", []string{"extensions.call:contributors"})
	if !authorize(literal, "/api/v1/extensions/contributors/x").OK || authorize(literal, "/api/v1/extensions/example-notes/x").OK {
		t.Fatal("a persisted single-ID grant changed meaning")
	}
	all := h.extTokens.issueAll("example-all", "All")
	for _, id := range []string{"example-notes", "example-other", "contributors"} {
		a := authorize(all, "/api/v1/extensions/"+id+"/x")
		if !a.OK || a.ContributorRevision != "" || slices.Contains(a.Scopes, extension.ScopeCallContributors) {
			t.Fatalf("all-scope token should retain ordinary HTTP access: %+v", a)
		}
	}

	// Each change answers on the next request, with the same token.
	step := func(what string, change func() error, want bool) {
		t.Helper()
		if err := change(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := opens("example-notes"); got != want {
			t.Fatalf("%s: opens %v, want %v", what, got, want)
		}
	}
	step("switched off", func() error { return reg.SetEnabled(ctx, "example-notes", false, "test") }, false)
	step("on again", func() error { return reg.SetEnabled(ctx, "example-notes", true, "test") }, true)
	step("its item off", func() error {
		return reg.SetContribution(ctx, "example-notes", "example-search.sources", "notes", false, "test")
	}, false)
	step("its item on", func() error {
		return reg.SetContribution(ctx, "example-notes", "example-search.sources", "notes", true, "test")
	}, true)
	upgrade := func(manifest string) func() error {
		return func() error {
			pv, err := reg.Preview(ctx, "dir:"+declarativePackage(t, manifest), "example-notes")
			if err != nil {
				return err
			}
			_, err = reg.Upgrade(ctx, "example-notes", pv.ID, pv.Digest, "test")
			return err
		}
	}
	settings := `{"type":"object","properties":{"space":{"type":"string","title":"Space"}},"required":["space"]}`
	step("upgraded to settings it lacks", upgrade(contributorManifest("example-notes", "1.1.0", "notes", settings)), false)
	step("set up", func() error { return reg.SetConfig(ctx, "example-notes", json.RawMessage(`{"space":"main"}`), "test") }, true)
	step("upgraded away", upgrade(contributorManifest("example-notes", "1.2.0", "", settings)), false)
	step("contributing again", upgrade(contributorManifest("example-notes", "1.3.0", "notes", settings)), true)
	step("uninstalled", func() error { return reg.Uninstall(ctx, "example-notes", false, "test") }, false)

	// A new contributor, with the token the exporter already has.
	install(contributorManifest("example-late", "1.0.0", "late", ""))
	if !opens("example-late") {
		t.Fatal("a new contributor is refused")
	}
	// The exporter switched off: its contributions are nobody's.
	if err := reg.SetEnabled(ctx, "example-search", false, "test"); err != nil {
		t.Fatal(err)
	}
	if a := authorize(tok, "/api/v1/extensions/example-late/commands"); a.OK || a.Extension != "" {
		t.Fatalf("disabling the exporter should revoke its token: %+v", a)
	}
	// Isolate readiness from revocation with a recognized credential.
	off := h.extTokens.issue("example-search", "Search", []string{extension.ScopeCallContributors})
	if a := authorize(off, "/api/v1/extensions/example-late/commands"); a.OK || a.Extension != "example-search" || a.Scope != "extensions.call:example-late" {
		t.Fatalf("disabled exporter must fail membership with a recognized token: %+v", a)
	}
}

func exporterPackage(t *testing.T) string {
	dir := scopedPackage(t, `["extensions.call_contributors"]`)
	editManifest(t, dir, func(m map[string]any) {
		m["exports"] = map[string]any{"extension_points": []any{map[string]any{"id": "sources", "version": 1}}}
	})
	return dir
}

func feedContributorPackage(t *testing.T) string {
	dir := apiPackage(t)
	editManifest(t, dir, func(m map[string]any) {
		m["depends"] = []any{map[string]any{"id": "scoped"}}
		m["contributes"].(map[string]any)["scoped.sources"] = []any{map[string]any{"id": "feed"}, map[string]any{"id": "extra"}}
	})
	return dir
}

func TestContributorHTTPDispatch(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	installDir(t, mux, h.cfg.Token, exporterPackage(t))
	installDir(t, mux, h.cfg.Token, feedContributorPackage(t))
	token := scopedWhoami(t, h, mux, h.cfg.Token)["init"].(string)
	waitLong(t, "contributor ready", func() bool {
		hp := h.extensions.get("example-feed")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	const path = "/api/v1/extensions/example-feed/echo"
	check := func(path string) extwire.Authorized {
		return h.authorizeContext(t.Context(), extwire.Authorize{Hash: hashToken(token), Pattern: "/api/v1/extensions/", Method: http.MethodGet, Path: path})
	}
	a := check(path)
	if !a.OK || a.ContributorRevision == "" || check("/api/v1/extensions/Example-feed/echo").OK ||
		check("/api/v1/extensions/example%2Dfeed/echo").ContributorRevision != a.ContributorRevision {
		t.Fatalf("unexpected contributor authorization: %+v", a)
	}
	relay := func(revision string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set(extwire.HeaderRole, roleExtension)
		r.Header.Set(extwire.HeaderExtension, a.Extension)
		r.Header.Set(extwire.HeaderDevice, "extension:"+a.Extension)
		r.Header.Set(extwire.HeaderScopes, strings.Join(a.Scopes, ","))
		r.Header.Set(extwire.HeaderContributorRevision, revision)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || want == http.StatusOK && !strings.Contains(w.Body.String(), `"device":"extension:scoped"`) {
			t.Fatalf("relay got %d %s, want %d", w.Code, w.Body.String(), want)
		}
	}
	relay(a.ContributorRevision, http.StatusOK)
	relay("", http.StatusOK)
	if err := h.extensions.reg.SetContribution(t.Context(), "example-feed", "scoped.sources", "feed", false, "test"); err != nil {
		t.Fatal(err)
	}
	next := check(path)
	if !next.OK || next.ContributorRevision == a.ContributorRevision {
		t.Fatalf("second item should still contribute at a new revision: %+v", next)
	}
	relay(a.ContributorRevision, http.StatusForbidden)
	relay(next.ContributorRevision, http.StatusOK)
	if err := h.extensions.reg.SetContribution(t.Context(), "example-feed", "scoped.sources", "extra", false, "test"); err != nil {
		t.Fatal(err)
	}
	relay("", http.StatusForbidden)
	if err := h.extensions.reg.SetEnabled(t.Context(), "scoped", false, "test"); err != nil {
		t.Fatal(err)
	}
	if a := check(path); a.OK || a.Extension != "" {
		t.Fatalf("disabled exporter's normal token was not revoked: %+v", a)
	}
}

func TestContributorAuthorizationDuringSecretRead(t *testing.T) {
	for _, mode := range []string{"changed", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			h := newTestManager(t)
			store := &blockingInitSecretStore{extensionStore: newExtensionStore(), started: make(chan struct{}), release: make(chan struct{})}
			reg := extension.NewRegistry(t.TempDir(), store, initSettingsSealer{}, 0)
			h.extensions = &extensions{reg: reg, h: h}
			h.routes()
			for _, dir := range []string{exporterPackage(t), feedContributorPackage(t)} {
				pv, err := reg.Preview(t.Context(), "dir:"+dir, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = reg.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
					t.Fatal(err)
				}
			}
			var start startToken
			token := start.renew(h.extensions, reg.SnapshotExact("scoped"), false)
			query := extwire.Authorize{Hash: hashToken(token), Pattern: "/api/v1/extensions/", Method: http.MethodPost, Path: "/api/v1/extensions/example-feed/send"}
			if !h.authorizeContext(t.Context(), query).OK {
				t.Fatal("initial authorization failed")
			}
			expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			defer stop()
			if a := h.authorizeContext(expired, query); a.OK || a.Extension != "scoped" {
				t.Fatalf("expired: %+v", a)
			}
			store.arm()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan extwire.Authorized, 1)
			go func() { done <- h.authorizeContext(ctx, query) }()
			select {
			case <-store.started:
			case <-time.After(2 * time.Second):
				t.Fatal("no readiness read")
			}
			if mode == "changed" {
				if err := reg.SetEnabled(t.Context(), "example-feed", false, "test"); err != nil {
					t.Fatal(err)
				}
				close(store.release)
			} else {
				cancel()
			}
			select {
			case a := <-done:
				if a.OK || a.Extension != "scoped" || a.ContributorRevision != "" {
					t.Fatalf("stale grant: %+v", a)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("parent cancellation did not stop the secret read")
			}
		})
	}
}
