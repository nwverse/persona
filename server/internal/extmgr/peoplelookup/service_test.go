package peoplelookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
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
								if q == "bob" {
									res.Matches = append(res.Matches, wire.PeopleLookupMatch{
										Query:         q,
										ID:            wire.PeopleLookupPersonID("u_bob"),
										Name:          "Bob Li",
										AvatarRef:     "media/avatars/u_bob.png?v=2",
										AvatarAccount: "acct_1",
									})
								}
								if q == "bad_media" {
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
