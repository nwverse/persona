package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewtest"
)

type fakeReviewHubStore struct {
	Store
	*reviewtest.Memory
}

func newTestReviewHub(t *testing.T) (*Hub, reviewtest.Fixture) {
	t.Helper()
	dir := t.TempDir()
	reviewDir := filepath.Join(dir, "web", "public-review")
	if err := os.MkdirAll(filepath.Join(reviewDir, "review-assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reviewDir, "index.html"), []byte("<!doctype html><html><body>review-app</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reviewDir, "review-assets", "app.js"), []byte("console.log('review');"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Put a distinct main web app index.html to assert /r/ never falls back to it.
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("<!doctype html><html><body>main-app</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	mem := reviewtest.NewMemory()
	cfg := &Config{
		dir:       dir,
		PublicURL: "https://hub.example.test",
		Token:     "master-secret-token",
	}
	h := &Hub{
		cfg:    cfg,
		store:  &fakeReviewHubStore{Memory: mem},
		logger: log.New(io.Discard, "", 0),
	}
	return h, reviewtest.Fixture{
		Handler: h.routes(), Token: h.cfg.Token, Store: mem,
		Flush: func(window time.Duration) (int, error) {
			return h.review.digests.Flush(t.Context(), mem, reviewHost{h}, window)
		},
	}
}

func readOnlyReviewRoutes(hub *Hub) http.Handler {
	return reviewRoutesAs(hub, principal{ID: "dev1", Role: roleReadOnly})
}

func reviewRoutesAs(hub *Hub, caller principal) http.Handler {
	mux := http.NewServeMux()
	hub.reviewOwnerRoutes(mux)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		ctx := context.WithValue(request.Context(), principalKey{}, caller)
		mux.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func TestReviewOwnerRejectsPairedAndExtensionCredentials(t *testing.T) {
	for _, caller := range []principal{{Role: roleFull, PairHash: "paired"}, {Role: roleFull, Extension: "extension"}} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/review-shares", nil)
		reviewRoutesAs(new(Hub), caller).ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "permission_denied") {
			t.Fatalf("expected denial before store access, got %d %s", response.Code, response.Body)
		}
	}
}

func reviewNotifications(t *testing.T, hub *Hub) <-chan []byte {
	hub.push = newPusher(t.TempDir(), nil, t.Logf)
	disablePushGradingForTest(t, hub.push)
	phone := &client{device: "phone", out: make(chan []byte, 8), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	hub.clients = map[*client]struct{}{phone: {}}
	return phone.out
}

func TestReviewRedactionInLogsAndRoutes(t *testing.T) {
	tok := "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	for _, p := range []string{
		"/r/" + tok,
		"/api/public/reviews/" + tok,
		"/api/public/reviews/" + tok + "/comments",
		"/api/public/reviews/" + tok + "/assets/asset12345",
	} {
		if got := loggedPath(p); strings.Contains(got, tok) || strings.Contains(got, "asset12345") {
			t.Fatalf("loggedPath(%q) leaked secret/id: %q", p, got)
		}
		if got := routeOf(httptest.NewRequest(http.MethodGet, p, nil)); strings.Contains(got, tok) {
			t.Fatalf("routeOf(%q) leaked secret: %q", p, got)
		}
	}

	h, _ := newTestReviewHub(t)
	var logBuf bytes.Buffer
	h.logger = log.New(&logBuf, "", 0)
	panicking := recoverPanics(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-panic-token-" + tok)
	}))
	w := httptest.NewRecorder()
	panicking.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/reviews/"+tok, nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d", w.Code)
	}
	reviewtest.AssertHeaders(t, w)
	if strings.Contains(w.Body.String(), tok) || strings.Contains(logBuf.String(), tok) {
		t.Fatal("panic response or log leaked token")
	}
}

func TestReviewLifecyclePasscodeLockRevokeAndIdentityIsolation(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckLifecycle(t, fixture)
}

func TestReviewExpirationSharingOriginAndAuthIsolation(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Sharing = &SharingConfig{PublicOrigin: "https://share.example.test"}
	fixture.Handler = hub.routes()
	reviewtest.CheckExpiration(t, fixture, readOnlyReviewRoutes(hub))
}

func TestReviewQuoteAnchors(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckQuoteAnchors(t, fixture)
}

func TestReviewSignedInvitesLifecycleAndVerification(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckInvites(t, fixture, readOnlyReviewRoutes(hub), func() []byte {
		restarted := &Hub{cfg: &Config{dir: hub.cfg.dir, Token: "different-fallback"}, logger: log.New(io.Discard, "", 0)}
		return restarted.reviewInviteKey()
	})
}

func TestReviewDigestBatchingCoalescingAndManualFlush(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckBatching(t, fixture, reviewNotifications(t, hub))
}

func reviewManagers(t *testing.T) (*Hub, reviewtest.Fixture) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Machines = []MachineConfig{{ID: "m-a"}, {ID: "m-b"}}
	hub.devices.assign = map[string]string{"m-a": assistantwire.AssistantID, "m-b": "mgr-b"}
	return hub, fixture
}

func TestAssistantAppReviewsBridge(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckBridge(t, fixture, hub.assistantAppCall, hub.reviewInviteKey())
}

func TestAssistantAppReviewsSecondaryManagerIsolationAndPreLimitScope(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckManagerScope(t, fixture, hub.assistantAppCall)
}

func TestReviewSectionLabelsSeenAndPersistentEcho(t *testing.T) {
	md := strings.Join([]string{
		"# Title Header",
		"",
		"Only approved **Core ETF** & `Public Fund` assets allowed here.",
		"",
		"- Outer bullet",
		"  - Inner bullet",
		"",
		"| Range | Rule |",
		"| --- | --- |",
		"| a | b |",
	}, "\n")

	labels := reviewSectionLabels(md)
	if labels["sec-1"] != "Title Header" {
		t.Fatalf("sec-1 = %q, want Title Header", labels["sec-1"])
	}
	if strings.Contains(labels["sec-2"], "**") || strings.Contains(labels["sec-2"], "`") || !strings.Contains(labels["sec-2"], "Core ETF") {
		t.Fatalf("sec-2 label leaked markdown or missed text: %q", labels["sec-2"])
	}
	if labels["sec-3"] != "Outer bullet" {
		t.Fatalf("sec-3 = %q, want Outer bullet", labels["sec-3"])
	}
	if labels["sec-4"] != "Range | Rule" {
		t.Fatalf("sec-4 = %q, want Range | Rule", labels["sec-4"])
	}

	h, fixture := newTestReviewHub(t)
	h.store = &fakeReviewHubStore{Store: newPairStore(), Memory: fixture.Store}
	messages := reviewNotifications(t, h)
	mgr, _ := connectInboxManager(t, h)
	var gotQuiet assistantwire.HTTPRequest
	mgr.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		gotQuiet = r
		return assistantwire.HTTPResponse{Status: http.StatusAccepted, Body: json.RawMessage(`{"kept":true}`)}, nil
	}

	h.devices.assign = map[string]string{"m-1": assistantwire.AssistantID}
	reviewtest.CheckEcho(t, fixture, md, messages, func() (assistantwire.InboxRound, assistantwire.HTTPRequest) {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		if len(mgr.rounds) != 1 {
			t.Fatalf("got %d inbox rounds", len(mgr.rounds))
		}
		return mgr.rounds[0], gotQuiet
	})
}

func TestReviewCenterOwnerReplyResolutionAndAnchorRecovery(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckResolution(t, fixture)
}

func TestOwnerReviewAssetEndpoint(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckOwnerAsset(t, fixture)
}

func TestReviewDigestFitsByteBudgetAndDoesNotBlockNextBatch(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckByteBudget(t, fixture, db.ReviewSnapshot{
		Title:    strings.Repeat("架构评审文档", 30),
		Markdown: "# " + strings.Repeat("重要章节标题内容", 20),
	}, db.ReviewComment{
		SectionKey:   "sec-1",
		SectionLabel: strings.Repeat("核心架构章节", 8),
		AuthorName:   "评审者",
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    strings.Repeat("关键条款<&>", 10),
		Body:         strings.Repeat("中文多字节意见<>\"", 40),
		IPHash:       strings.Repeat("a", 64),
	})
}
