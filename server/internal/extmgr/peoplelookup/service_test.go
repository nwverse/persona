package peoplelookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestServiceStateResolveCacheCoalesceAndCard(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var alphaCalls, betaCalls, cardCalls atomic.Int32
	entered := make(chan struct{})
	gate := make(chan struct{})
	var gateOnce sync.Once

	svc := New(
		func() []Provider {
			return []Provider{
				NewProvider(
					"beta",
					wire.PeopleLookupContributionID("github"),
					"GitHub",
					[]string{"github", "gh"},
					"github",
					"",
					func(ctx context.Context, method string, params, out any) error {
						if method == methodResolve {
							betaCalls.Add(1)
							p := params.(wire.PeopleLookupResolveParams)
							res := out.(*wire.PeopleLookupResolveResult)
							for _, q := range p.Queries {
								if q == "octocat" || q == "@octocat" {
									res.Matches = append(res.Matches, wire.PeopleLookupMatch{
										Query:     q,
										ID:        wire.PeopleLookupPersonID("octocat"),
										Name:      "The Octocat",
										Handle:    "@octocat",
										Subtitle:  "GitHub",
										AvatarRef: "avatar:octocat:4",
										URL:       "https://github.com/octocat",
										HasCard:   true,
									})
								}
							}
							return nil
						}
						if method == methodCard {
							cardCalls.Add(1)
							p := params.(wire.PeopleLookupCardParams)
							res := out.(*wire.PeopleLookupCardResult)
							if p.ID == "octocat" {
								*res = wire.PeopleLookupCardResult{
									Found:       true,
									ID:          wire.PeopleLookupPersonID("octocat"),
									Name:        "The Octocat",
									Handle:      "@octocat",
									Subtitle:    "GitHub · San Francisco",
									AvatarRef:   "avatar:octocat:4",
									URL:         "https://github.com/octocat",
									SourceLabel: "GitHub",
									CardFields:  []wire.PeopleLookupField{{Label: "Bio", Value: "Mascot"}},
									Actions: []wire.PeopleLookupAction{
										{Kind: wire.PeopleLookupActionKindOpenURL, Label: "GitHub", URL: "https://github.com/octocat"},
										{Kind: wire.PeopleLookupActionKindOpenURL, Label: "Bad", URL: "javascript:alert(1)"},
										{Kind: wire.PeopleLookupActionKindCopyID, Label: "Copy handle", Value: "@octocat"},
									},
								}
							}
							return nil
						}
						return errors.New("unexpected method")
					},
				),
				NewProvider(
					"alpha",
					wire.PeopleLookupContributionID("lark"),
					"Lark",
					[]string{"lark"},
					"larkx",
					"larkx",
					func(ctx context.Context, method string, params, out any) error {
						if method == methodResolve {
							n := alphaCalls.Add(1)
							if n == 1 {
								close(entered)
								<-gate
							}
							p := params.(wire.PeopleLookupResolveParams)
							res := out.(*wire.PeopleLookupResolveResult)
							for _, q := range p.Queries {
								if q == "alice" {
									res.Matches = append(res.Matches, wire.PeopleLookupMatch{
										Query:     q,
										ID:        wire.PeopleLookupPersonID("u_alice"),
										Name:      "Alice Chen",
										Handle:    "alice",
										Subtitle:  "Product",
										AvatarRef: "https://avatars.example.com/alice.png",
										URL:       "http://insecure.example.com/alice",
									})
								}
								if q == "bob" || q == "persona://person/lark/bob" {
									res.Matches = append(res.Matches, wire.PeopleLookupMatch{
										Query:         q,
										ID:            wire.PeopleLookupPersonID("u_bob"),
										Name:          "Bob Li",
										AvatarRef:     "media/avatars/u_bob.png?v=2",
										AvatarAccount: "acct_1",
									})
								}
								if q == "bad_media" || q == "persona://person/lark/bad_media" {
									res.Matches = append(res.Matches, wire.PeopleLookupMatch{
										Query:     q,
										ID:        wire.PeopleLookupPersonID("u_bad"),
										Name:      "Bad Media",
										AvatarRef: "media/../secret.png",
									})
								}
							}
							return nil
						}
						return nil
					},
				),
			}
		},
		func(r *http.Request) string { return "zh-Hans" },
		func(r *http.Request) bool { return r.Header.Get("X-Test-Role") != "limited" },
		nil,
	)
	svc.now = clock
	svc.positiveTTL = 5 * time.Minute
	svc.negativeTTL = 30 * time.Second

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	do := func(method, path, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if role != "" {
			req.Header.Set("X-Test-Role", role)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	if w := do("GET", "/api/v1/people-lookup/state", "", "limited"); w.Code != http.StatusForbidden {
		t.Fatalf("limited state = %d", w.Code)
	}

	w := do("GET", "/api/v1/people-lookup/state", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state = %d %s", w.Code, w.Body.String())
	}
	var st stateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Available || len(st.Providers) != 2 || st.Providers[0].Extension != "alpha" || st.Providers[1].Extension != "beta" {
		t.Fatalf("state = %+v", st)
	}

	var wg sync.WaitGroup
	results := make([]resolveResponse, 3)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rw := do("POST", "/api/v1/people-lookup/resolve", `{"queries":["alice","octocat","nobody"]}`, "")
			if rw.Code != http.StatusOK {
				t.Errorf("resolve[%d] = %d %s", idx, rw.Code, rw.Body.String())
				return
			}
			_ = json.Unmarshal(rw.Body.Bytes(), &results[idx])
		}(i)
	}
	<-entered
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		svc.mu.Lock()
		n := len(svc.inflight)
		svc.mu.Unlock()
		if n > 0 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for inflight entry")
		default:
		}
	}
	gateOnce.Do(func() { close(gate) })
	wg.Wait()

	if got := alphaCalls.Load(); got != 1 {
		t.Fatalf("alphaCalls = %d, want 1 (coalesced)", got)
	}
	if got := betaCalls.Load(); got != 1 {
		t.Fatalf("betaCalls = %d, want 1 (coalesced)", got)
	}
	if len(results[0].Matches) != 2 {
		t.Fatalf("matches = %+v", results[0].Matches)
	}
	alice := results[0].Matches[0]
	if alice.Name != "Alice Chen" || !strings.HasPrefix(alice.AvatarURL, "/api/v1/avatars/larkx/") || alice.URL != "" {
		t.Fatalf("alice sanitized = %+v", alice)
	}
	octo := results[0].Matches[1]
	if octo.Name != "The Octocat" || !strings.HasPrefix(octo.AvatarURL, "/api/v1/avatars/github/") || octo.URL != "https://github.com/octocat" {
		t.Fatalf("octo sanitized = %+v", octo)
	}

	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["alice","nobody"]}`, "")
	if w.Code != http.StatusOK || alphaCalls.Load() != 1 || betaCalls.Load() != 1 {
		t.Fatalf("expected cache hit: code=%d alpha=%d beta=%d", w.Code, alphaCalls.Load(), betaCalls.Load())
	}

	advance(35 * time.Second)
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["alice","nobody"]}`, "")
	if w.Code != http.StatusOK || alphaCalls.Load() != 2 || betaCalls.Load() != 2 {
		t.Fatalf("expected negative TTL expiry only: alpha=%d beta=%d", alphaCalls.Load(), betaCalls.Load())
	}

	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["@octocat"],"source":"gh"}`, "")
	if w.Code != http.StatusOK || alphaCalls.Load() != 2 || betaCalls.Load() != 3 {
		t.Fatalf("source filter failed: code=%d alpha=%d beta=%d", w.Code, alphaCalls.Load(), betaCalls.Load())
	}

	cardBody := `{"extension":"beta","contribution":"github","id":"octocat"}`
	w = do("POST", "/api/v1/people-lookup/card", cardBody, "")
	if w.Code != http.StatusOK {
		t.Fatalf("card = %d %s", w.Code, w.Body.String())
	}
	var card cardResponse
	if err := json.Unmarshal(w.Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if !card.Found || card.Name != "The Octocat" || len(card.Actions) != 2 || cardCalls.Load() != 1 {
		t.Fatalf("card = %+v calls=%d", card, cardCalls.Load())
	}

	w = do("POST", "/api/v1/people-lookup/card", cardBody, "")
	if w.Code != http.StatusOK || cardCalls.Load() != 1 {
		t.Fatalf("expected card cache hit: code=%d calls=%d", w.Code, cardCalls.Load())
	}

	svc.Invalidate()
	w = do("POST", "/api/v1/people-lookup/card", cardBody, "")
	if w.Code != http.StatusOK || cardCalls.Load() != 2 {
		t.Fatalf("expected card re-fetch after invalidate: code=%d calls=%d", w.Code, cardCalls.Load())
	}

	// Messaging media/... avatar refs route through ?messaging=1&account=... even when the extension also declares a connector.
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["bob","bad_media"],"source":"lark"}`, "")
	if w.Code != http.StatusOK {
		t.Fatalf("messaging avatar resolve = %d %s", w.Code, w.Body.String())
	}
	var msgRes resolveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &msgRes); err != nil {
		t.Fatal(err)
	}
	if len(msgRes.Matches) != 2 {
		t.Fatalf("msgRes = %+v", msgRes)
	}
	if !strings.HasPrefix(msgRes.Matches[0].AvatarURL, "/api/v1/avatars/larkx/") ||
		!strings.Contains(msgRes.Matches[0].AvatarURL, "?messaging=1&account=acct_1") {
		t.Fatalf("bob avatar URL = %q, want messaging proxy with account", msgRes.Matches[0].AvatarURL)
	}
	if msgRes.Matches[1].AvatarURL != "" {
		t.Fatalf("traversal media ref should be dropped, got %q", msgRes.Matches[1].AvatarURL)
	}

	tooMany := make([]string, 31)
	for i := range tooMany {
		tooMany[i] = "u" + string(rune('a'+i%26)) + string(rune('0'+i/26))
	}
	raw, _ := json.Marshal(resolveRequest{Queries: tooMany})
	w = do("POST", "/api/v1/people-lookup/resolve", string(bytes.TrimSpace(raw)), "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("over-limit batch = %d, want 400", w.Code)
	}
}

func TestServicePrioritizesMessagingDirectoryProvidersOverNonMessaging(t *testing.T) {
	var callOrder []string
	var mu sync.Mutex
	record := func(name string) {
		mu.Lock()
		callOrder = append(callOrder, name)
		mu.Unlock()
	}

	svc := New(
		func() []Provider {
			return []Provider{
				// Alphabetically first ("github" < "larkx"), but no messagingSource.
				NewProvider(
					"github",
					wire.PeopleLookupContributionID("github"),
					"GitHub",
					[]string{"github", "gh"},
					"github",
					"",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						record("github")
						p := params.(wire.PeopleLookupResolveParams)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							if q == "alice" || q == "github:octocat" || q == "@octocat" {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID("gh_" + q),
									Name:        "GitHub " + q,
									SourceLabel: "GitHub",
								})
							}
						}
						return nil
					},
				),
				// Alphabetically after "github", but owns a messagingSource (org directory).
				NewProvider(
					"larkx",
					wire.PeopleLookupContributionID("larkx"),
					"Lark",
					[]string{"lark", "feishu", "larkx"},
					"larkx",
					"larkx",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						record("larkx")
						p := params.(wire.PeopleLookupResolveParams)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							if q == "alice" {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID("ou_alice"),
									Name:        "Alice (Org)",
									SourceLabel: "Lark",
								})
							}
						}
						return nil
					},
				),
			}
		},
		func(r *http.Request) string { return "en" },
		func(r *http.Request) bool { return true },
		nil,
	)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// State endpoint reflects priority order: messaging directory ("larkx") before non-messaging ("github").
	w := do("GET", "/api/v1/people-lookup/state", "")
	if w.Code != http.StatusOK {
		t.Fatalf("state = %d %s", w.Code, w.Body.String())
	}
	var st stateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Providers) != 2 || st.Providers[0].Extension != "larkx" || st.Providers[1].Extension != "github" {
		t.Fatalf("provider order = %+v, want [larkx, github]", st.Providers)
	}

	// When "alice" is matched by the messaging directory, github is never queried for "alice".
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["alice"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("resolve alice = %d %s", w.Code, w.Body.String())
	}
	var res resolveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Extension != "larkx" || res.Matches[0].Name != "Alice (Org)" {
		t.Fatalf("alice match = %+v, want larkx org match", res.Matches)
	}
	if len(callOrder) != 1 || callOrder[0] != "larkx" {
		t.Fatalf("callOrder for alice = %v, want [larkx] only", callOrder)
	}

	// Unmatched queries fall through from larkx to github in priority order.
	callOrder = nil
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["@octocat"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("resolve @octocat = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Extension != "github" {
		t.Fatalf("@octocat match = %+v, want github fallback match", res.Matches)
	}
	if len(callOrder) != 2 || callOrder[0] != "larkx" || callOrder[1] != "github" {
		t.Fatalf("callOrder for @octocat = %v, want [larkx github]", callOrder)
	}

	// Explicit source filter still targets only the requested provider, and forwards bare handles
	// with explicit source-prefix context while preserving the caller's original query in matches.
	callOrder = nil
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["github:octocat"],"source":"gh"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("resolve source=gh = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Extension != "github" {
		t.Fatalf("source=gh match = %+v, want github", res.Matches)
	}
	if len(callOrder) != 1 || callOrder[0] != "github" {
		t.Fatalf("callOrder for source=gh = %v, want [github]", callOrder)
	}
}

func TestServiceSourceScopedBareQueryPreservesExplicitContext(t *testing.T) {
	var ghSeen, noPrefixSeen []string
	svc := New(
		func() []Provider {
			return []Provider{
				NewProvider(
					"github",
					wire.PeopleLookupContributionID("github"),
					"GitHub",
					[]string{"github", "gh"},
					"github",
					"",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						p := params.(wire.PeopleLookupResolveParams)
						ghSeen = append(ghSeen, p.Queries...)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							// Strict/pre-upgrade provider: only accepts explicit persona://person/<prefix>/<id>, rejects bare "octocat" and source-less URI.
							if q == "persona://person/gh/octocat" || q == "persona://person/github/octocat" {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID("octocat"),
									Name:        "The Octocat",
									SourceLabel: "GitHub",
								})
							}
						}
						return nil
					},
				),
				// Third-party provider that omits optional `prefixes` and only accepts bare IDs.
				NewProvider(
					"custom-dir",
					wire.PeopleLookupContributionID("corp"),
					"Corp",
					nil,
					"",
					"custom-dir",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						p := params.(wire.PeopleLookupResolveParams)
						noPrefixSeen = append(noPrefixSeen, p.Queries...)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							if q == "alice" {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID("u_alice"),
									Name:        "Alice Corp",
									SourceLabel: "Corp",
								})
							}
						}
						return nil
					},
				),
			}
		},
		func(r *http.Request) string { return "en" },
		func(r *http.Request) bool { return true },
		nil,
	)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// State advertises supports_sourceless_uri for new-client -> old-hub compatibility negotiation.
	sw := do("GET", "/api/v1/people-lookup/state", "")
	var st stateResponse
	if err := json.Unmarshal(sw.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.SupportsSourcelessURI {
		t.Fatalf("expected supports_sourceless_uri=true in state response, got %+v", st)
	}

	// Unscoped bare query stays bare and is rejected by the strict GitHub provider.
	w := do("POST", "/api/v1/people-lookup/resolve", `{"queries":["octocat"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("unscoped bare = %d %s", w.Code, w.Body.String())
	}
	var res resolveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 0 {
		t.Fatalf("unscoped bare should not match strict provider, got %+v", res.Matches)
	}
	if len(ghSeen) != 1 || ghSeen[0] != "octocat" {
		t.Fatalf("unscoped ghSeen = %v, want [octocat]", ghSeen)
	}

	// Source-less explicit persona://person/octocat is rewritten to persona://person/<prefix>/octocat
	// for providers with declared prefixes (compatible with pre-upgrade extensions) and stripped to bare
	// "alice" for providers without declared prefixes, while returning the caller's original query key.
	svc.Invalidate()
	ghSeen, noPrefixSeen = nil, nil
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["persona://person/alice","persona://person/octocat"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("sourceless URI = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 2 ||
		res.Matches[0].Query != "persona://person/alice" || res.Matches[0].Extension != "custom-dir" ||
		res.Matches[1].Query != "persona://person/octocat" || res.Matches[1].Extension != "github" {
		t.Fatalf("sourceless URI matches = %+v", res.Matches)
	}
	if len(noPrefixSeen) != 2 || noPrefixSeen[0] != "alice" || noPrefixSeen[1] != "octocat" {
		t.Fatalf("noPrefixSeen for sourceless URIs = %v, want [alice octocat]", noPrefixSeen)
	}
	if len(ghSeen) != 1 || ghSeen[0] != "persona://person/github/octocat" {
		t.Fatalf("ghSeen for sourceless URI = %v, want [persona://person/github/octocat]", ghSeen)
	}

	// Source-scoped bare query wraps with persona://person/<matching-prefix>/<id> for providers with prefixes.
	ghSeen = nil
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["octocat"],"source":"gh"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("source=gh bare = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Query != "octocat" || res.Matches[0].ID != "octocat" {
		t.Fatalf("source=gh bare match = %+v, want query=octocat id=octocat", res.Matches)
	}
	if len(ghSeen) != 1 || ghSeen[0] != "persona://person/gh/octocat" {
		t.Fatalf("source=gh ghSeen = %v, want [persona://person/gh/octocat]", ghSeen)
	}

	// Source-scoped bare query for a provider WITHOUT declared prefixes must NOT fabricate a prefix.
	svc.Invalidate()
	noPrefixSeen = nil
	w = do("POST", "/api/v1/people-lookup/resolve", `{"queries":["alice"],"source":"custom-dir"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("source=custom-dir bare = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Query != "alice" || res.Matches[0].Extension != "custom-dir" {
		t.Fatalf("source=custom-dir bare match = %+v, want query=alice from custom-dir", res.Matches)
	}
	if len(noPrefixSeen) != 1 || noPrefixSeen[0] != "alice" {
		t.Fatalf("noPrefixSeen for source=custom-dir = %v, want bare [alice] (no fabricated prefix)", noPrefixSeen)
	}
}

func TestServiceSkipsOverlongRewrittenWireQueryWithoutFailingSiblingBatch(t *testing.T) {
	// A 110-rune ID inside a source-less URI is 127 runes (accepted by cleanQueries <= 128),
	// but expanding it to "persona://person/github/<110 runes>" produces 134 runes (> 128).
	// A 120-rune bare ID in a source-scoped request is 120 runes (<= 128),
	// but expanding it to "persona://person/github/<120 runes>" produces 144 runes (> 128).
	// Hub must skip only the overlong wire query for that provider and still resolve valid siblings
	// and allow a prefix-less fallback provider (which receives bare <= 128) to resolve the 110-rune ID.
	longSourcelessID := strings.Repeat("u", 110)
	longSourcelessURI := "persona://person/" + longSourcelessID // 17 + 110 = 127 runes
	longBareID120 := strings.Repeat("v", 120)                   // 120 runes

	var ghSeen, fallbackSeen []string
	svc := New(
		func() []Provider {
			return []Provider{
				NewProvider(
					"alpha-dir",
					wire.PeopleLookupContributionID("dir"),
					"Dir",
					[]string{"github", "gh"},
					"dir",
					"alpha-dir",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						p := params.(wire.PeopleLookupResolveParams)
						for _, q := range p.Queries {
							if utf8.RuneCountInString(q) > maxQueryRunes {
								return errors.New("schema violation: query exceeds 128 runes")
							}
						}
						ghSeen = append(ghSeen, p.Queries...)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							if q == "persona://person/github/octocat" || q == "persona://person/gh/octocat" {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID("octocat"),
									Name:        "The Octocat",
									SourceLabel: "Dir",
								})
							}
						}
						return nil
					},
				),
				// Prefix-less provider: receives bare 110-rune ID (<= 128), so it can still resolve it.
				NewProvider(
					"beta-fallback",
					wire.PeopleLookupContributionID("fallback"),
					"Fallback",
					nil,
					"",
					"",
					func(ctx context.Context, method string, params, out any) error {
						if method != methodResolve {
							return nil
						}
						p := params.(wire.PeopleLookupResolveParams)
						for _, q := range p.Queries {
							if utf8.RuneCountInString(q) > maxQueryRunes {
								return errors.New("schema violation: query exceeds 128 runes")
							}
						}
						fallbackSeen = append(fallbackSeen, p.Queries...)
						res := out.(*wire.PeopleLookupResolveResult)
						for _, q := range p.Queries {
							if q == longSourcelessID {
								res.Matches = append(res.Matches, wire.PeopleLookupMatch{
									Query:       q,
									ID:          wire.PeopleLookupPersonID(longSourcelessID),
									Name:        "Long ID User",
									SourceLabel: "Fallback",
								})
							}
						}
						return nil
					},
				),
			}
		},
		func(r *http.Request) string { return "en" },
		func(r *http.Request) bool { return true },
		nil,
	)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	do := func(body resolveRequest) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/v1/people-lookup/resolve", bytes.NewReader(raw))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// 1. Unscoped batch mixing an expandable-over-128 source-less URI and a normal sibling.
	w := do(resolveRequest{Queries: []string{longSourcelessURI, "persona://person/octocat"}})
	if w.Code != http.StatusOK {
		t.Fatalf("resolve sourceless overlong batch = %d %s", w.Code, w.Body.String())
	}
	var res resolveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(ghSeen) != 1 || ghSeen[0] != "persona://person/github/octocat" {
		t.Fatalf("ghSeen = %v, want only [persona://person/github/octocat]", ghSeen)
	}
	if len(fallbackSeen) != 1 || fallbackSeen[0] != longSourcelessID {
		t.Fatalf("fallbackSeen = %v, want [%s]", fallbackSeen, longSourcelessID)
	}
	if len(res.Matches) != 2 ||
		res.Matches[0].Query != longSourcelessURI || res.Matches[0].Extension != "beta-fallback" ||
		res.Matches[1].Query != "persona://person/octocat" || res.Matches[1].Extension != "alpha-dir" {
		t.Fatalf("matches = %+v", res.Matches)
	}

	// 2. Source-scoped batch mixing a 120-rune bare query (expands to 140 runes with "gh") and a valid sibling.
	ghSeen = nil
	svc.Invalidate()
	w = do(resolveRequest{Queries: []string{longBareID120, "octocat"}, Source: "gh"})
	if w.Code != http.StatusOK {
		t.Fatalf("resolve source-scoped overlong batch = %d %s", w.Code, w.Body.String())
	}
	res = resolveResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(ghSeen) != 1 || ghSeen[0] != "persona://person/gh/octocat" {
		t.Fatalf("source=gh ghSeen = %v, want only [persona://person/gh/octocat]", ghSeen)
	}
	if len(res.Matches) != 1 || res.Matches[0].Query != "octocat" || res.Matches[0].ID != "octocat" {
		t.Fatalf("source=gh matches = %+v, want only octocat", res.Matches)
	}

	// 3. Direct unit check on exact 128-rune boundary vs 129-rune overflow for providerWireQuery.
	pWithPrefix := NewProvider("ext", wire.PeopleLookupContributionID("c"), "Ext", []string{"gh"}, "", "", nil)
	// "persona://person/gh/" is 20 runes -> 108-rune ID fits (128 runes), 109-rune ID overflows (129 runes).
	fitID := strings.Repeat("x", 108)
	if wq, ok := providerWireQuery(pWithPrefix, "persona://person/"+fitID, ""); !ok || wq != "persona://person/gh/"+fitID || utf8.RuneCountInString(wq) != maxQueryRunes {
		t.Fatalf("exact 128-rune sourceless rewrite = (%q, %v), want ok with 128 runes", wq, ok)
	}
	overID := strings.Repeat("x", 109)
	if wq, ok := providerWireQuery(pWithPrefix, "persona://person/"+overID, ""); ok || wq != "" {
		t.Fatalf("129-rune sourceless rewrite = (%q, %v), want (\"\", false)", wq, ok)
	}
	if wq, ok := providerWireQuery(pWithPrefix, fitID, "gh"); !ok || wq != "persona://person/gh/"+fitID || utf8.RuneCountInString(wq) != maxQueryRunes {
		t.Fatalf("exact 128-rune source-scoped rewrite = (%q, %v), want ok with 128 runes", wq, ok)
	}
	if wq, ok := providerWireQuery(pWithPrefix, overID, "gh"); ok || wq != "" {
		t.Fatalf("129-rune source-scoped rewrite = (%q, %v), want (\"\", false)", wq, ok)
	}
}

func TestParseSourcelessPersonaURIAndProviderWireQueryProperties(t *testing.T) {
	prefixGen := rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,15}`)
	idSegmentGen := rapid.StringMatching(`[A-Za-z0-9._-]{1,120}`)
	schemeGen := rapid.SampledFrom([]string{"persona://person/", "PERSONA://PERSON/", "Persona://Person/"})

	// Property 1: parseSourcelessPersonaURI accepts single-segment persona://person/<id>
	// regardless of scheme case, trims surrounding whitespace on <id>, and rejects source-scoped
	// URIs, empty segments, or unrelated strings.
	rapid.Check(t, func(t *rapid.T) {
		scheme := schemeGen.Draw(t, "scheme")
		id := idSegmentGen.Draw(t, "id")
		source := prefixGen.Draw(t, "source")

		// Source-less URI parses back to id.
		gotID, ok := parseSourcelessPersonaURI(scheme + id)
		if !ok || gotID != id {
			t.Fatalf("parseSourcelessPersonaURI(%q) = (%q, %v), want (%q, true)", scheme+id, gotID, ok, id)
		}

		// Source-scoped URI must never be treated as source-less.
		scoped := scheme + source + "/" + id
		if got, scopedOK := parseSourcelessPersonaURI(scoped); scopedOK || got != "" {
			t.Fatalf("parseSourcelessPersonaURI(%q) = (%q, %v), want (\"\", false)", scoped, got, scopedOK)
		}

		// Trailing slash or empty ID must fail.
		if _, emptyOK := parseSourcelessPersonaURI(scheme); emptyOK {
			t.Fatalf("parseSourcelessPersonaURI(%q) should fail", scheme)
		}
		if _, slashOK := parseSourcelessPersonaURI(scheme + id + "/"); slashOK {
			t.Fatalf("parseSourcelessPersonaURI(%q) should fail", scheme+id+"/")
		}

		// Arbitrary non-persona strings never match.
		nonPersona := rapid.OneOf(
			rapid.StringMatching(`[A-Za-z0-9._@-]{0,40}`),
			rapid.Just("https://example.com/person/"+id),
			rapid.Just(source+":"+id),
		).Draw(t, "nonPersona")
		if strings.HasPrefix(strings.ToLower(nonPersona), "persona://person/") {
			return
		}
		if _, otherOK := parseSourcelessPersonaURI(nonPersona); otherOK {
			t.Fatalf("parseSourcelessPersonaURI(%q) should fail", nonPersona)
		}
	})

	// Property 2: providerWireQuery invariants across arbitrary prefixes, targetSource, and queries:
	//   - when len(p.prefixes) == 0, never fabricates a prefix
	//   - whenever ok == true, wireQuery is non-empty, <= maxQueryRunes, and free of \r\n\x00
	//   - prefix selection prefers case-insensitive targetSource match, else first valid prefix
	//   - already-scoped persona://person/<source>/<id>, @handle, and <prefix>:<id> are never double-wrapped
	//   - providerWireQuery is idempotent on already-rewritten outputs (when p has prefixes)
	rapid.Check(t, func(t *rapid.T) {
		prefixes := rapid.SliceOfN(prefixGen, 0, 4).Draw(t, "prefixes")
		var targetSource string
		switch rapid.IntRange(0, 2).Draw(t, "targetSourceKind") {
		case 0:
			targetSource = ""
		case 1:
			targetSource = prefixGen.Draw(t, "targetSource")
		default:
			if len(prefixes) > 0 {
				pf := prefixes[rapid.IntRange(0, len(prefixes)-1).Draw(t, "pfIdx")]
				if rapid.Bool().Draw(t, "upper") {
					targetSource = strings.ToUpper(pf)
				} else {
					targetSource = pf
				}
			}
		}

		queryKind := rapid.IntRange(0, 5).Draw(t, "queryKind")
		var q string
		switch queryKind {
		case 0: // source-less persona URI (including near/over 128 runes)
			q = schemeGen.Draw(t, "scheme") + idSegmentGen.Draw(t, "id")
		case 1: // already source-scoped persona URI
			q = schemeGen.Draw(t, "scheme") + prefixGen.Draw(t, "src") + "/" + idSegmentGen.Draw(t, "id")
		case 2: // bare handle/id (including near/over 128 runes)
			q = idSegmentGen.Draw(t, "bare")
		case 3: // @mention
			q = "@" + idSegmentGen.Draw(t, "mention")
		case 4: // prefix:id shorthand
			q = prefixGen.Draw(t, "shorthandPrefix") + ":" + idSegmentGen.Draw(t, "shorthandID")
		default: // arbitrary string possibly with control chars or > 128 runes
			q = rapid.StringN(0, 150, -1).Draw(t, "raw")
		}

		p := NewProvider("ext-a", wire.PeopleLookupContributionID("contrib-a"), "Ext A", prefixes, "", "", nil)
		wq, ok := providerWireQuery(p, q, targetSource)

		if ok {
			if wq == "" {
				t.Fatalf("providerWireQuery returned ok=true with empty wireQuery for q=%q", q)
			}
			if utf8.RuneCountInString(wq) > maxQueryRunes {
				t.Fatalf("wireQuery exceeds maxQueryRunes (%d > %d): %q", utf8.RuneCountInString(wq), maxQueryRunes, wq)
			}
			if strings.ContainsAny(wq, "\r\n\x00") {
				t.Fatalf("wireQuery contains disallowed control chars: %q", wq)
			}
		}

		// Invariant: len(p.prefixes) == 0 never fabricates a prefix.
		if len(prefixes) == 0 {
			if id, isSourceless := parseSourcelessPersonaURI(q); isSourceless {
				if ok && wq != id {
					t.Fatalf("prefix-less provider must strip sourceless URI to %q, got %q", id, wq)
				}
			} else if ok && wq != q {
				t.Fatalf("prefix-less provider must forward query untouched: q=%q wq=%q", q, wq)
			}
			if ok && strings.HasPrefix(strings.ToLower(wq), "persona://person/") && !strings.HasPrefix(strings.ToLower(q), "persona://person/") {
				t.Fatalf("prefix-less provider fabricated persona URI %q from %q", wq, q)
			}
		}

		// Invariant: already source-scoped persona://person/<src>/<id> is never double-wrapped.
		if queryKind == 1 && ok {
			if wq != q {
				t.Fatalf("already-scoped URI was rewritten: q=%q wq=%q", q, wq)
			}
			if strings.Count(wq[len("persona://person/"):], "/") != 1 {
				t.Fatalf("scoped URI segment count corrupted: %q", wq)
			}
		}

		// Invariant: @mention and prefix:id shorthands are never wrapped into persona://person/...
		if (queryKind == 3 || queryKind == 4) && ok && wq != q {
			t.Fatalf("explicit shorthand %q was unexpectedly rewritten to %q", q, wq)
		}

		// Invariant: prefix selection and idempotency when p declares prefixes.
		if len(prefixes) > 0 && ok {
			wantPrefix := prefixes[0]
			if targetSource != "" {
				for _, pf := range prefixes {
					if strings.EqualFold(pf, targetSource) {
						wantPrefix = pf
						break
					}
				}
			}
			if id, isSourceless := parseSourcelessPersonaURI(q); isSourceless {
				want := "persona://person/" + wantPrefix + "/" + id
				if wq != want {
					t.Fatalf("sourceless rewrite mismatch: got %q, want %q", wq, want)
				}
			} else if queryKind == 2 && targetSource != "" {
				want := "persona://person/" + wantPrefix + "/" + q
				if wq != want {
					t.Fatalf("source-scoped bare rewrite mismatch: got %q, want %q", wq, want)
				}
			}
			// Re-running providerWireQuery on an already-accepted wireQuery must be idempotent.
			wq2, ok2 := providerWireQuery(p, wq, targetSource)
			if !ok2 || wq2 != wq {
				t.Fatalf("providerWireQuery not idempotent: first=%q, second=(%q, %v)", wq, wq2, ok2)
			}
		}
	})

	// Property 3: end-to-end resolveWithProvider always maps response keys back to the caller's
	// original queries and never sends any wire query exceeding maxQueryRunes to a provider.
	rapid.Check(t, func(t *rapid.T) {
		prefixes := rapid.SliceOfN(prefixGen, 0, 3).Draw(t, "prefixes")
		useSource := rapid.Bool().Draw(t, "useSource")
		targetSource := ""
		if useSource {
			if len(prefixes) > 0 {
				targetSource = prefixes[rapid.IntRange(0, len(prefixes)-1).Draw(t, "srcIdx")]
			} else {
				targetSource = "ext-prop"
			}
		}

		// Build 1..5 clean caller queries (<= 128 runes, deduplicated, no control chars).
		rawCount := rapid.IntRange(1, 5).Draw(t, "count")
		seen := make(map[string]bool, rawCount)
		queries := make([]string, 0, rawCount)
		for range rawCount {
			var q string
			switch rapid.IntRange(0, 3).Draw(t, "kind") {
			case 0: // source-less URI (18..128 runes)
				id := rapid.StringMatching(`[A-Za-z0-9_-]{1,111}`).Draw(t, "slID")
				q = "persona://person/" + id
			case 1: // source-scoped URI (<= 128 runes)
				src := prefixGen.Draw(t, "scopedSrc")
				maxID := maxQueryRunes - len("persona://person/") - len(src) - 1
				if maxID < 1 {
					continue
				}
				id := rapid.StringMatching(`[A-Za-z0-9_-]{1,40}`).Draw(t, "scopedID")
				if len(id) > maxID {
					id = id[:maxID]
				}
				q = "persona://person/" + src + "/" + id
			case 2: // bare id (1..128 runes)
				q = rapid.StringMatching(`[A-Za-z0-9_-]{1,128}`).Draw(t, "bareID")
			default: // @mention
				q = "@" + rapid.StringMatching(`[A-Za-z0-9_-]{1,40}`).Draw(t, "atID")
			}
			if !seen[q] && utf8.RuneCountInString(q) <= maxQueryRunes {
				seen[q] = true
				queries = append(queries, q)
			}
		}
		if len(queries) == 0 {
			return
		}

		p := NewProvider(
			"ext-prop",
			wire.PeopleLookupContributionID("contrib-prop"),
			"Prop",
			prefixes,
			"",
			"",
			func(ctx context.Context, method string, params, out any) error {
				if method != methodResolve {
					return nil
				}
				rp := params.(wire.PeopleLookupResolveParams)
				res := out.(*wire.PeopleLookupResolveResult)
				for _, wq := range rp.Queries {
					if utf8.RuneCountInString(wq) > maxQueryRunes || strings.ContainsAny(wq, "\r\n\x00") {
						t.Fatalf("provider received invalid wire query (%d runes): %q", utf8.RuneCountInString(wq), wq)
					}
					res.Matches = append(res.Matches, wire.PeopleLookupMatch{
						Query: wq,
						ID:    wire.PeopleLookupPersonID("id_" + trimRunes(wq, 32)),
						Name:  "User",
					})
				}
				return nil
			},
		)

		svc := New(func() []Provider { return []Provider{p} }, nil, nil, nil)
		hits := svc.resolveWithProvider(context.Background(), p, queries, targetSource, "en")

		for _, q := range queries {
			_, shouldForward := providerWireQuery(p, q, targetSource)
			hit, gotHit := hits[q]
			if shouldForward {
				if !gotHit {
					t.Fatalf("expected hit for forwardable query %q (targetSource=%q prefixes=%v)", q, targetSource, prefixes)
				}
				if hit.Query != q {
					t.Fatalf("response key mismatch: got %q, want original caller query %q", hit.Query, q)
				}
			} else if gotHit {
				t.Fatalf("unexpected hit for non-forwardable overlong query %q: %+v", q, hit)
			}
		}
		for k := range hits {
			if !seen[k] {
				t.Fatalf("hits contains unknown query key %q not in caller queries %v", k, queries)
			}
		}
	})
}

type peopleLookupFixtureString struct {
	raw string
}

func (s *peopleLookupFixtureString) UnmarshalJSON(data []byte) error {
	var plain string
	if err := json.Unmarshal(data, &plain); err == nil {
		s.raw = plain
		return nil
	}
	var spec struct {
		Prefix string `json:"prefix"`
		Repeat string `json:"repeat"`
		Count  int    `json:"count"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return err
	}
	s.raw = spec.Prefix + strings.Repeat(spec.Repeat, spec.Count)
	return nil
}

func TestPeopleLookupQueryBoundsFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "spec", "fixtures", "people-lookup-bounds", "cases.json"))
	if err != nil {
		t.Fatalf("read shared people-lookup-bounds fixture: %v", err)
	}
	var doc struct {
		Version           int `json:"version"`
		ProviderWireCases []struct {
			Name  string `json:"name"`
			Input struct {
				Prefixes     []string                  `json:"prefixes"`
				TargetSource string                    `json:"target_source"`
				Query        peopleLookupFixtureString `json:"query"`
			} `json:"input"`
			Expected struct {
				OK        bool                      `json:"ok"`
				WireQuery peopleLookupFixtureString `json:"wire_query"`
			} `json:"expected"`
		} `json:"provider_wire_cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode shared people-lookup-bounds fixture: %v", err)
	}
	if doc.Version != 1 || len(doc.ProviderWireCases) == 0 {
		t.Fatalf("unexpected fixture doc: version=%d cases=%d", doc.Version, len(doc.ProviderWireCases))
	}
	for _, tc := range doc.ProviderWireCases {
		t.Run(tc.Name, func(t *testing.T) {
			p := NewProvider("ext", wire.PeopleLookupContributionID("c"), "Ext", tc.Input.Prefixes, "", "", nil)
			got, ok := providerWireQuery(p, tc.Input.Query.raw, tc.Input.TargetSource)
			if ok != tc.Expected.OK || got != tc.Expected.WireQuery.raw {
				t.Fatalf("providerWireQuery(prefixes=%v, targetSource=%q, query=%q) = (%q, %v), want (%q, %v)",
					tc.Input.Prefixes, tc.Input.TargetSource, tc.Input.Query.raw, got, ok, tc.Expected.WireQuery.raw, tc.Expected.OK)
			}
		})
	}
}
