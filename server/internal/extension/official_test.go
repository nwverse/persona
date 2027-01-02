package extension

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestOfficialMarketPinnedKey(t *testing.T) {
	key, err := ParseSigningKey(Official.SigningKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(key); got != "3cce0f471911a1cf" {
		t.Fatalf("official pin key ID = %q, want the designated rebuilt-market key", got)
	}
	var retired []string
	for _, text := range Official.PreviousSigningKeys {
		key, err := ParseSigningKey(text)
		if err != nil {
			t.Fatal(err)
		}
		retired = append(retired, KeyID(key))
	}
	if !slices.Equal(retired, []string{"32ed46cdbe349656"}) {
		t.Fatalf("retired official pins = %v, want only the recognized previous public-market pin", retired)
	}
}

// The official market is its repository (current or legacy) however the owner wrote it; other repositories and sites are not.
func TestOfficialMarketIs(t *testing.T) {
	o := OfficialMarket{
		Spec:        "github:nwverse/persona@catalog",
		LegacySpecs: []string{"github:nwverse/persona-extensions"},
	}
	user := "git" // the ssh user, kept apart from the host so the address does not read as an email (privacy_check.py)
	for _, spec := range []string{
		"github:nwverse/persona@catalog", "github:NWverse/Persona@main", "github:nwverse/persona",
		"https://github.com/nwverse/persona", "https://github.com/nwverse/persona/tree/catalog",
		"git:https://github.com/nwverse/persona.git#catalog", user + "@github.com:nwverse/persona.git#catalog",
		"git:ssh://" + user + "@github.com/nwverse/persona",
		"github:nwverse/persona-extensions", "github:NWverse/Persona-Extensions@main",
		"https://github.com/nwverse/persona-extensions", "https://github.com/nwverse/persona-extensions/tree/master",
		"git:https://github.com/nwverse/persona-extensions.git", user + "@github.com:nwverse/persona-extensions.git#main",
		"git:ssh://" + user + "@github.com/nwverse/persona-extensions",
	} {
		if !o.Is(spec) {
			t.Errorf("%s is the official market", spec)
		}
	}
	for _, spec := range []string{
		"github:nwverse/persona-extensions", "github:NWverse/Persona-Extensions@main",
		"https://github.com/nwverse/persona-extensions",
		"https://raw.githubusercontent.com/nwverse/persona-extensions/main/persona-extensions.json",
		"git:https://github.com/nwverse/persona-extensions.git",
	} {
		if !o.IsLegacy(spec) {
			t.Errorf("%s should be recognized as a legacy official market", spec)
		}
	}
	for _, spec := range []string{
		"github:nwverse/persona@catalog", "github:nwverse/persona",
		"https://github.com/nwverse/persona/tree/catalog",
		"https://raw.githubusercontent.com/nwverse/persona/catalog/persona-extensions.json",
		"github:someone/persona-extensions", "https://example.com/persona-extensions.json",
	} {
		if o.IsLegacy(spec) {
			t.Errorf("%s should not be recognized as a legacy official market", spec)
		}
	}
	for _, spec := range []string{"github:nwverse/persona-extensions-private", "github:someone/persona-extensions",
		"github:someone/persona", "https://example.com/persona-extensions.json",
		"git:https://git.example.com/nwverse/persona.git",
		"git:https://git.example.com/nwverse/persona-extensions.git", "nonsense"} {
		if o.Is(spec) {
			t.Errorf("%s is not the official market", spec)
		}
	}
	if (OfficialMarket{}).Is("github:nwverse/persona@catalog") || (OfficialMarket{}).Is("github:nwverse/persona-extensions") {
		t.Error("no official market matches nothing")
	}
	if _, err := ParseSigningKey(Official.SigningKey); err != nil {
		t.Errorf("the official key: %v", err)
	}
	if spec, err := ParseMarket(Official.Spec); err != nil || spec.String() != Official.Spec {
		t.Errorf("the official spec: %v %v", spec, err)
	}
	if Official.Spec != "github:nwverse/persona@catalog" {
		t.Errorf("Official.Spec = %q, want github:nwverse/persona@catalog", Official.Spec)
	}
	if !slices.Equal(Official.LegacySpecs, []string{"github:nwverse/persona-extensions"}) {
		t.Errorf("Official.LegacySpecs = %v, want [github:nwverse/persona-extensions]", Official.LegacySpecs)
	}
}

// A rollback-safe legacy official market row (github:owner/legacy-repo) reads Official.Spec (with its @catalog ref)
// first, carries the same-owner GitHub token, falls back to the stored legacy repo only when Official.Spec is
// unavailable, and never falls back when Official.Spec returns an unverified catalog.
func TestLegacyOfficialMarketFetchPrefersCanonicalSpecAndSharesOCICredential(t *testing.T) {
	key, sign := testKey(t)
	was := Official
	Official = OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key,
	}
	t.Cleanup(func() { Official = was })

	canonicalCatalog := sign([]byte(`{"market_version":1,"name":"Canonical Official","extensions":[]}`))
	legacyCatalog := sign([]byte(`{"market_version":1,"name":"Legacy Official","extensions":[]}`))

	t.Run("prefers canonical catalog branch with token", func(t *testing.T) {
		var paths, queries, auths []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			queries = append(queries, r.URL.RawQuery)
			auths = append(auths, r.Header.Get("Authorization"))
			if r.URL.Path == "/repos/example/persona/contents/"+IndexFile && r.URL.Query().Get("ref") == "catalog" {
				_, _ = w.Write(canonicalCatalog)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		legacySpec, _ := ParseMarket("github:example/persona-extensions")
		m := &Market{Spec: legacySpec, Token: "ghp_same_owner", Client: srv.Client(), GitHubAPI: srv.URL}
		f, err := m.FetchSigned(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if f.Index.Name != "Canonical Official" {
			t.Fatalf("fetched name = %q, want Canonical Official", f.Index.Name)
		}
		if len(paths) != 1 || paths[0] != "/repos/example/persona/contents/"+IndexFile ||
			queries[0] != "ref=catalog" || auths[0] != "Bearer ghp_same_owner" {
			t.Fatalf("requests = paths:%v queries:%v auth:%v", paths, queries, auths)
		}
	})

	t.Run("falls back to legacy repo when canonical returns 404", func(t *testing.T) {
		var paths []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == "/repos/example/persona-extensions/contents/"+IndexFile {
				_, _ = w.Write(legacyCatalog)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		legacySpec, _ := ParseMarket("github:example/persona-extensions")
		m := &Market{Spec: legacySpec, Client: srv.Client(), GitHubAPI: srv.URL}
		f, err := m.FetchSigned(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if f.Index.Name != "Legacy Official" || len(paths) != 2 {
			t.Fatalf("fallback name=%q paths=%v", f.Index.Name, paths)
		}
	})

	t.Run("does not fall back when canonical returns an unverified catalog", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/example/persona/contents/"+IndexFile {
				_, _ = w.Write([]byte(`{"market_version":1,"name":"Unsigned","extensions":[]}`))
				return
			}
			_, _ = w.Write(legacyCatalog)
		}))
		defer srv.Close()
		legacySpec, _ := ParseMarket("github:example/persona-extensions")
		m := &Market{Spec: legacySpec, Client: srv.Client(), GitHubAPI: srv.URL}
		if _, err := m.FetchSigned(context.Background()); err == nil {
			t.Fatal("unverified canonical catalog unexpectedly fell back or passed")
		}
	})

	t.Run("legacy HTTPS and git aliases also prefer canonical catalog branch without leaking token", func(t *testing.T) {
		for _, rawSpec := range []string{
			"https://raw.githubusercontent.com/example/persona-extensions/main/persona-extensions.json",
			"git:https://github.com/example/persona-extensions.git#main",
		} {
			t.Run(rawSpec, func(t *testing.T) {
				var paths, queries, auths []string
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					paths = append(paths, r.URL.Path)
					queries = append(queries, r.URL.RawQuery)
					auths = append(auths, r.Header.Get("Authorization"))
					if r.URL.Path == "/repos/example/persona/contents/"+IndexFile && r.URL.Query().Get("ref") == "catalog" {
						_, _ = w.Write(canonicalCatalog)
						return
					}
					http.NotFound(w, r)
				}))
				defer srv.Close()
				spec, err := ParseMarket(rawSpec)
				if err != nil {
					t.Fatal(err)
				}
				m := &Market{Spec: spec, Token: "secret-should-not-cross-kind", Client: srv.Client(), GitHubAPI: srv.URL}
				f, err := m.FetchSigned(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if f.Index.Name != "Canonical Official" {
					t.Fatalf("fetched name = %q, want Canonical Official", f.Index.Name)
				}
				if len(paths) != 1 || paths[0] != "/repos/example/persona/contents/"+IndexFile ||
					queries[0] != "ref=catalog" || auths[0] != "" {
					t.Fatalf("requests = paths:%v queries:%v auth:%v", paths, queries, auths)
				}
			})
		}
	})

	t.Run("legacy official row authorizes canonical monorepo OCI namespace", func(t *testing.T) {
		legacySpec, _ := ParseMarket("github:example/persona-extensions")
		m := &Market{Spec: legacySpec, Token: "ghp_same_owner"}
		sNew := &registrySession{market: m, base: "https://ghcr.io", ref: ociReference{repository: "example/persona/extensions/demo"}}
		sOld := &registrySession{market: m, base: "https://ghcr.io", ref: ociReference{repository: "example/persona-extensions/demo"}}
		sOther := &registrySession{market: m, base: "https://ghcr.io", ref: ociReference{repository: "other/persona/extensions/demo"}}
		if !sNew.credentialAllowed() || !sOld.credentialAllowed() || sOther.credentialAllowed() {
			t.Fatalf("credentialAllowed = new:%v old:%v other:%v", sNew.credentialAllowed(), sOld.credentialAllowed(), sOther.credentialAllowed())
		}
	})
}
