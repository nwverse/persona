package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// useOfficialMarket makes spec, signed by key, the official market for one test (TestMain turns it off for the rest).
func useOfficialMarket(t *testing.T, spec, key string) {
	was := extension.Official
	extension.Official = extension.OfficialMarket{Spec: spec, SigningKey: key}
	t.Cleanup(func() { extension.Official = was })
}

// waitMarketsRead waits for the background reads of the markets to end.
func waitMarketsRead(t *testing.T, h *Manager) {
	t.Helper()
	ms := h.marketsState()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		ms.mu.Lock()
		n := len(ms.reading)
		ms.mu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the markets are still being read")
		}
	}
}

// reloadMarkets makes h read its markets from the store again, as a restarted (or upgraded) hub does.
func reloadMarkets(h *Manager) {
	ms := h.marketsState()
	ms.mu.Lock()
	ms.loaded, ms.byID = false, nil
	ms.mu.Unlock()
}

func marketList(t *testing.T, h *Manager, phone string) []map[string]any {
	t.Helper()
	code, out := call(t, h.routes(), "GET", "/api/v1/extensions/-/markets", phone, "")
	if code != 200 {
		t.Fatalf("markets: %d %v", code, out)
	}
	var list []map[string]any
	b, _ := json.Marshal(out["markets"])
	_ = json.Unmarshal(b, &list)
	return list
}

// The official market (#2351): a hub upgraded from before it gets it once, with its pinned key, listed before the
// owner's own markets (which stay); a restart does not add it twice, and one its owner removed does not come back.
func TestOfficialExtensionMarketIsAddedOnceAndFirst(t *testing.T) {
	h, phone, _ := marketHub(t)
	dir := uiPackage(t)
	pkg := tarDir(t, dir)
	gh := &fakeGitHub{release: "v1", files: map[string][]byte{}, assets: map[string][]byte{"example-ui-1.0.0.tar.gz": pkg}}
	srv := httptest.NewTLSServer(gh)
	defer srv.Close()
	h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL
	key := newMarketKey(t)
	// Its index calls itself after its publisher; the apps are shown "Official extensions" all the same (#5017).
	ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Example 扩展", "signing_key": key.text,
		"extensions": []any{marketEntry(t, dir, "release:v1/example-ui-1.0.0.tar.gz", pkg)}})
	gh.files[extension.IndexFile] = key.sign(ix)
	useOfficialMarket(t, "github:example/plugins", key.text)

	// The owner's market, added long before (an internal one): it stays, after the official one.
	st := h.marketStore()
	now := time.Now()
	own := extension.MarketRecord{ID: "0123456789", Spec: "https://plugins.example.com/team/persona-extensions.json", Name: "团队扩展",
		AddedAt: now.Add(-72 * time.Hour), FetchedAt: &now, Warnings: []string{}}
	if err := st.PutExtensionMarket(context.Background(), own); err != nil {
		t.Fatal(err)
	}

	list := marketList(t, h, phone)
	waitMarketsRead(t, h)
	if len(list) != 2 || list[0]["spec"] != "github:example/plugins" || list[0]["official"] != true || list[1]["id"] != own.ID || list[1]["official"] != nil {
		t.Fatalf("the official market is not first, before the owner's: %v", list)
	}
	official := fmt.Sprint(list[0]["id"])
	// Its index was read in the background and verifies with the pinned key.
	list = marketList(t, h, phone)
	if s, _ := list[0]["signature"].(map[string]any); list[0]["name"] != "官方扩展" || s["state"] != extension.SigSigned || s["key_id"] != keyIDText(t, key.text) {
		t.Fatalf("the official market's index is not read with its pinned key: %v", list[0])
	}
	// The catalog lists its extensions first too.
	if code, out := call(t, h.routes(), "GET", "/api/v1/extensions/-/catalog", phone, ""); code != 200 {
		t.Fatalf("catalog: %d %v", code, out)
	} else if items, _ := out["extensions"].([]any); len(items) != 1 || items[0].(map[string]any)["market"] != official || items[0].(map[string]any)["market_name"] != "官方扩展" {
		t.Fatalf("catalog: %v", out["extensions"])
	}
	waitMarketsRead(t, h)

	// Restarted: still one official market.
	reloadMarkets(h)
	if list = marketList(t, h, phone); len(list) != 2 || list[0]["id"] != official {
		t.Fatalf("a restart added the official market again: %v", list)
	}
	// Adding it by hand, however it is written, is adding it twice.
	for _, spec := range []string{"github:example/plugins", "https://github.com/Example/plugins", "github:example/plugins@main"} {
		if code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec": %q}`, spec)); code != 400 {
			t.Fatalf("%s added a second official market: %d %v", spec, code, out)
		}
	}

	// Removed by its owner: it does not come back.
	if code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/-/markets/"+official, phone, ""); code != 200 {
		t.Fatalf("remove: %d %v", code, out)
	}
	reloadMarkets(h)
	if list = marketList(t, h, phone); len(list) != 1 || list[0]["id"] != own.ID {
		t.Fatalf("a removed official market came back: %v", list)
	}
	waitMarketsRead(t, h)
}

// The owner added the official repository by hand before #2351 (another spelling, a branch): that one is the official
// market, first, and no second one is added.
func TestOfficialExtensionMarketAddedByHandIsNotAddedAgain(t *testing.T) {
	h, phone, _ := marketHub(t)
	server := httptest.NewTLSServer(&fakeGitHub{files: map[string][]byte{}, assets: map[string][]byte{}})
	defer server.Close()
	h.extensions.markets.client, h.extensions.markets.githubAPI = server.Client(), server.URL
	useOfficialMarket(t, "github:example/plugins", newMarketKey(t).text)
	now := time.Now()
	st := h.marketStore()
	own := extension.MarketRecord{ID: "aaaaaaaaaa", Spec: "https://plugins.example.com/persona-extensions.json", AddedAt: now.Add(-2 * time.Hour), FetchedAt: &now, Warnings: []string{}}
	byHand := extension.MarketRecord{ID: "bbbbbbbbbb", Spec: "github:Example/plugins@main", AddedAt: now.Add(-time.Hour), FetchedAt: &now, Warnings: []string{}}
	for _, r := range []extension.MarketRecord{own, byHand} {
		if err := st.PutExtensionMarket(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	list := marketList(t, h, phone)
	waitMarketsRead(t, h)
	if len(list) != 2 || list[0]["id"] != byHand.ID || list[0]["official"] != true || list[1]["id"] != own.ID {
		t.Fatalf("the official repository added by hand: %v", list)
	}
}

// The official market's key is pinned, not trusted on first use: an index signed by another key is refused.
func TestOfficialExtensionMarketKeyIsPinned(t *testing.T) {
	h, phone, _ := marketHub(t)
	gh := &fakeGitHub{release: "v1", files: map[string][]byte{}, assets: map[string][]byte{}}
	srv := httptest.NewTLSServer(gh)
	defer srv.Close()
	h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL
	pinned, other := newMarketKey(t), newMarketKey(t)
	ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "冒充的", "signing_key": other.text, "extensions": []any{}})
	gh.files[extension.IndexFile] = other.sign(ix)
	useOfficialMarket(t, "github:example/plugins", pinned.text)

	list := marketList(t, h, phone)
	waitMarketsRead(t, h)
	code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/markets/"+fmt.Sprint(list[0]["id"])+"/refresh", phone, "")
	if s, _ := out["signature"].(map[string]any); code == 200 || out["code"] != "market_signature" {
		t.Fatalf("an index signed by another key was taken: %d %v %v", code, out, s)
	}
	if list = marketList(t, h, phone); list[0]["name"] == "冒充的" {
		t.Fatalf("the official market took an index its pinned key refuses: %v", list[0])
	}
}

// Upgrading a hub whose official market still points at a retired LegacySpecs repository migrates that row in place
// to Official.Spec while keeping its MarketRecord.ID, encrypted GitHub token, AddedAt, verified provenance, and
// installed extension origin/rollback links, without creating a duplicate official market.
func TestOfficialExtensionMarketLegacyMigrationPreservesIDTokenAndProvenance(t *testing.T) {
	h, phone, _ := marketHub(t)
	dir := uiPackage(t)
	pkg := tarDir(t, dir)
	key := newMarketKey(t)
	oldIndex := key.sign(marketIndex(t, "Old Official", marketEntry(t, dir, "release:v1/example-ui-1.0.0.tar.gz", pkg)))
	newIndex := key.sign(marketIndex(t, "New Official", marketEntry(t, dir, "release:v1/example-ui-1.0.0.tar.gz", pkg)))

	var requestedPaths []string
	var requestedQueries []string
	var receivedAuth []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		requestedQueries = append(requestedQueries, r.URL.RawQuery)
		receivedAuth = append(receivedAuth, r.Header.Get("Authorization"))
		if r.URL.Path == "/repos/example/persona/contents/"+extension.IndexFile && r.URL.Query().Get("ref") == "catalog" {
			_, _ = w.Write(newIndex)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL

	was := extension.Official
	extension.Official = extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  key.text,
	}
	t.Cleanup(func() { extension.Official = was })

	legacySpec, err := extension.ParseMarket("github:example/persona-extensions")
	if err != nil {
		t.Fatal(err)
	}
	legacyID := extension.MarketID(legacySpec)
	addedAt := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	fetchedAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	sealedToken, err := (hubSealer{h}).Seal("ghp_legacy_official_token")
	if err != nil {
		t.Fatal(err)
	}
	st := h.marketStore()
	if err := st.PutExtensionMarket(t.Context(), extension.MarketRecord{
		ID:          legacyID,
		Spec:        legacySpec.String(),
		Name:        "Old Official",
		TokenSealed: sealedToken,
		Index:       oldIndex,
		SigningKey:  key.text,
		AddedAt:     addedAt,
		FetchedAt:   &fetchedAt,
		Warnings:    []string{},
		Signature:   extension.MarketSignature{State: extension.SigSigned, KeyID: keyIDText(t, key.text)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutSetting(t.Context(), officialMarketKey, map[string]string{"spec": legacySpec.String()}); err != nil {
		t.Fatal(err)
	}

	// Simulate an extension already installed from the legacy official market ID.
	installedRec := extension.Record{
		ID:        "example-ui",
		Source:    extension.SourceInstalled,
		Origin:    extension.MarketOrigin(legacyID, "example-ui"),
		MarketKey: key.text,
	}

	list := marketList(t, h, phone)
	waitMarketsRead(t, h)
	if len(list) != 1 {
		t.Fatalf("expected exactly 1 official market after migration, got %d: %v", len(list), list)
	}
	if list[0]["id"] != legacyID {
		t.Fatalf("migrated official market ID = %v, want preserved %q", list[0]["id"], legacyID)
	}
	if list[0]["spec"] != "github:example/persona@catalog" {
		t.Fatalf("migrated official market spec = %v, want github:example/persona@catalog", list[0]["spec"])
	}
	if list[0]["official"] != true || list[0]["has_token"] != true {
		t.Fatalf("migrated official market lost official flag or token: %v", list[0])
	}

	// Background refresh must hit the new repository and catalog ref, carrying the preserved GitHub token.
	if len(requestedPaths) == 0 || requestedPaths[0] != "/repos/example/persona/contents/"+extension.IndexFile ||
		requestedQueries[0] != "ref=catalog" || receivedAuth[0] != "Bearer ghp_legacy_official_token" {
		t.Fatalf("refresh request = paths:%v queries:%v auth:%v", requestedPaths, requestedQueries, receivedAuth)
	}

	// Installed extension provenance continues to verify against the migrated official market.
	if prov := h.verifiedProvenance(t.Context(), installedRec); prov != extension.OfficialSigned() {
		t.Fatalf("installed extension provenance after migration = %s, want official_signed", prov)
	}

	// Stored record keeps AddedAt, ID, TokenSealed, and updated Spec.
	rows, err := st.ExtensionMarkets(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("stored markets = %v, err = %v", rows, err)
	}
	if rows[0].ID != legacyID || rows[0].Spec != "github:example/persona@catalog" ||
		rows[0].TokenSealed != sealedToken || !rows[0].AddedAt.Equal(addedAt) {
		t.Fatalf("stored migrated market = %+v", rows[0])
	}

	// Adding either the legacy or new spelling by hand must be refused as a duplicate official market.
	for _, spec := range []string{
		"github:example/persona@catalog",
		"github:example/persona",
		"https://github.com/example/persona/tree/catalog",
		"github:example/persona-extensions",
		"https://github.com/example/persona-extensions",
	} {
		if code, out := call(t, h.routes(), "POST", "/api/v1/extensions/-/markets", phone, fmt.Sprintf(`{"spec": %q}`, spec)); code != 400 {
			t.Fatalf("manual add %s was not rejected as duplicate: %d %v", spec, code, out)
		}
	}

	// Restarting does not create a second official market.
	reloadMarkets(h)
	list = marketList(t, h, phone)
	waitMarketsRead(t, h)
	if len(list) != 1 || list[0]["id"] != legacyID || list[0]["spec"] != "github:example/persona@catalog" {
		t.Fatalf("restart changed migrated official market: %v", list)
	}
}

// If an owner explicitly removed the legacy official market before upgrading to the new Official.Spec,
// startup migration must respect that choice and never re-add the official market.
func TestOfficialExtensionMarketLegacyRemovalIsRespectedOnUpgrade(t *testing.T) {
	h, phone, _ := marketHub(t)
	srv := httptest.NewTLSServer(&fakeGitHub{files: map[string][]byte{}, assets: map[string][]byte{}})
	defer srv.Close()
	h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL

	was := extension.Official
	extension.Official = extension.OfficialMarket{
		Spec:        "github:example/persona@catalog",
		LegacySpecs: []string{"github:example/persona-extensions"},
		SigningKey:  newMarketKey(t).text,
	}
	t.Cleanup(func() { extension.Official = was })

	// Prior hub seeded the legacy official spec, and the owner later deleted the market row.
	if err := h.store.PutSetting(t.Context(), officialMarketKey, map[string]string{"spec": "github:example/persona-extensions"}); err != nil {
		t.Fatal(err)
	}

	list := marketList(t, h, phone)
	waitMarketsRead(t, h)
	if len(list) != 0 {
		t.Fatalf("removed legacy official market was re-added on upgrade: %v", list)
	}
	var marker struct {
		Spec string `json:"spec"`
	}
	if ok, err := h.store.Setting(t.Context(), officialMarketKey, &marker); err != nil || !ok || marker.Spec != "github:example/persona@catalog" {
		t.Fatalf("official market marker = %+v (ok=%v err=%v), want advanced to new spec", marker, ok, err)
	}
}

// A legacy migration write failure leaves loading retryable, and a hub that already has a current
// official market row does not overwrite a second legacy alias with a duplicate spec.
func TestOfficialExtensionMarketLegacyMigrationWriteFailureAndNoDuplicate(t *testing.T) {
	t.Run("write failure is retryable", func(t *testing.T) {
		h, _, _ := marketHub(t)
		key := newMarketKey(t)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()
		h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL

		was := extension.Official
		extension.Official = extension.OfficialMarket{
			Spec:        "github:example/persona@catalog",
			LegacySpecs: []string{"github:example/persona-extensions"},
			SigningKey:  key.text,
		}
		t.Cleanup(func() { extension.Official = was })

		baseStore := h.store.(*marketTestStore)
		legacySpec, _ := extension.ParseMarket("github:example/persona-extensions")
		legacyID := extension.MarketID(legacySpec)
		if err := baseStore.PutExtensionMarket(t.Context(), extension.MarketRecord{
			ID:         legacyID,
			Spec:       legacySpec.String(),
			SigningKey: key.text,
			AddedAt:    time.Now().Add(-time.Hour),
			Warnings:   []string{},
		}); err != nil {
			t.Fatal(err)
		}
		failStore := &specFailMarketStore{marketTestStore: baseStore, failSpec: "github:example/persona@catalog"}
		h.store = failStore

		if err := h.marketsLoad(t.Context()); err == nil {
			t.Fatal("expected marketsLoad to fail when legacy spec persistence fails")
		}
		failStore.failSpec = ""
		if err := h.marketsLoad(t.Context()); err != nil {
			t.Fatalf("retry marketsLoad failed: %v", err)
		}
		waitMarketsRead(t, h)
		rows, err := baseStore.ExtensionMarkets(t.Context())
		if err != nil || len(rows) != 1 || rows[0].ID != legacyID || rows[0].Spec != "github:example/persona@catalog" {
			t.Fatalf("retried migration rows = %+v, err = %v", rows, err)
		}
	})

	t.Run("existing current official row prevents duplicate spec rewrite", func(t *testing.T) {
		h, _, _ := marketHub(t)
		key := newMarketKey(t)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()
		h.extensions.markets.client, h.extensions.markets.githubAPI = srv.Client(), srv.URL

		was := extension.Official
		extension.Official = extension.OfficialMarket{
			Spec:        "github:example/persona@catalog",
			LegacySpecs: []string{"github:example/persona-extensions"},
			SigningKey:  key.text,
		}
		t.Cleanup(func() { extension.Official = was })

		st := h.marketStore()
		for _, rec := range []extension.MarketRecord{
			{ID: "cur-id", Spec: "github:example/persona@catalog", SigningKey: key.text, AddedAt: time.Now().Add(-2 * time.Hour), Warnings: []string{}},
			{ID: "old-id", Spec: "github:example/persona-extensions", SigningKey: key.text, AddedAt: time.Now().Add(-time.Hour), Warnings: []string{}},
		} {
			if err := st.PutExtensionMarket(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.marketsLoad(t.Context()); err != nil {
			t.Fatal(err)
		}
		waitMarketsRead(t, h)
		rows, err := st.ExtensionMarkets(t.Context())
		if err != nil || len(rows) != 2 {
			t.Fatalf("rows = %+v, err = %v", rows, err)
		}
		specs := map[string]string{}
		for _, r := range rows {
			specs[r.ID] = r.Spec
		}
		if specs["cur-id"] != "github:example/persona@catalog" || specs["old-id"] != "github:example/persona-extensions" {
			t.Fatalf("unexpected specs when current official row already exists: %v", specs)
		}
	})
}

type specFailMarketStore struct {
	*marketTestStore
	failSpec string
}

func (s *specFailMarketStore) PutExtensionMarket(ctx context.Context, rec extension.MarketRecord) error {
	if s.failSpec != "" && rec.Spec == s.failSpec {
		return fmt.Errorf("synthetic write failure for %s", rec.Spec)
	}
	return s.marketTestStore.PutExtensionMarket(ctx, rec)
}
