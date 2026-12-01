package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPurposeHealthSlidingWindowThresholds(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := purposeHealthBook{now: func() time.Time { return now }}
	key := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary", Model: "synthetic-a"}

	// Below minSamples (9/9 failures = 100%): circuit stays closed.
	for i := range 9 {
		book.record(key, fmt.Errorf("upstream 500 #%d", i), false, false, nil)
	}
	if got := book.acquire(key); got != purposeRoutePrimary {
		t.Fatalf("below minSamples: acquire = %v, want primary", got)
	}
	if book.isTripped(key) {
		t.Fatal("circuit tripped below minSamples")
	}

	// Reset with a clean key for exact boundary tests: 2/10 = 20% stays closed; 4/20 = 20% stays closed.
	keyBoundary := purposeHealthKey{Purpose: "agent.title", Provider: "launcher.primary", Model: "synthetic-b"}
	for range 8 {
		book.record(keyBoundary, nil, false, false, nil)
	}
	for range 2 {
		book.record(keyBoundary, errors.New("upstream 502"), false, false, nil)
	}
	if book.isTripped(keyBoundary) {
		t.Fatal("circuit tripped at exact 20% (2/10)")
	}
	for range 8 {
		book.record(keyBoundary, nil, false, false, nil)
	}
	for range 2 {
		book.record(keyBoundary, errors.New("upstream 502"), false, false, nil)
	}
	if book.isTripped(keyBoundary) {
		t.Fatal("circuit tripped at exact 20% (4/20)")
	}

	// Sliding window eviction: 16 successes + 4 failures (20%), then 1 more success evicts oldest success,
	// leaving 4/20; then 1 failure evicts oldest success, giving 5/20 = 25% -> TRIPS OPEN.
	book.record(keyBoundary, nil, false, false, nil)
	if book.isTripped(keyBoundary) {
		t.Fatal("circuit tripped at 4/20 after success")
	}
	book.record(keyBoundary, errors.New("upstream 504"), false, false, nil)
	if !book.isTripped(keyBoundary) {
		t.Fatal("circuit did not trip at 5/20 = 25%")
	}
	snap := book.purposeSnapshot(keyBoundary.Purpose, keyBoundary.Provider, keyBoundary.Model)
	if snap == nil || snap.State != assistantwire.PurposeCircuitOpen || snap.WindowCalls != 20 || snap.WindowFailures != 5 {
		t.Fatalf("unexpected snapshot after trip: %+v", snap)
	}
	if snap.FailureRate != 0.25 {
		t.Fatalf("failure rate = %v, want 0.25", snap.FailureRate)
	}
	if got := book.acquire(keyBoundary); got != purposeRouteFallback {
		t.Fatalf("open circuit acquire = %v, want fallback", got)
	}
}

func TestPurposeHealthIgnoresContextCanceled(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := purposeHealthBook{now: func() time.Time { return now }}
	key := purposeHealthKey{Purpose: "info.tag", Provider: "launcher.primary", Model: "synthetic-c"}

	// 15 caller cancellations must never count as calls or failures and never trip the circuit.
	for range 15 {
		book.record(key, fmt.Errorf("aborted: %w", context.Canceled), false, false, nil)
	}
	if book.isTripped(key) {
		t.Fatal("context.Canceled tripped circuit")
	}
	if snaps := book.snapshots(key.Purpose); len(snaps) != 0 {
		t.Fatalf("context.Canceled recorded samples: %+v", snaps)
	}

	// Trip the circuit with 3/10 real failures (30%), advance past cooldown, start half-open probe, cancel probe.
	for range 7 {
		book.record(key, nil, false, false, nil)
	}
	for range 3 {
		book.record(key, errors.New("upstream timeout"), false, false, nil)
	}
	if !book.isTripped(key) {
		t.Fatal("expected circuit open at 3/10")
	}
	now = now.Add(purposeCircuitCooldown)
	if got := book.acquire(key); got != purposeRouteProbe {
		t.Fatalf("after cooldown acquire = %v, want probe", got)
	}
	// While probe is in flight, another caller routes to fallback (never a second probe).
	if got := book.acquire(key); got != purposeRouteFallback {
		t.Fatalf("concurrent acquire during probe = %v, want fallback", got)
	}
	// Canceling the probe must release probing cleanly so the next call can probe immediately.
	book.record(key, context.Canceled, true, false, nil)
	if got := book.acquire(key); got != purposeRouteProbe {
		t.Fatalf("acquire after canceled probe = %v, want probe", got)
	}
}

func TestPurposeCircuitAlertDeduplicationAndHalfOpenRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var emitted []assistantwire.PurposeHealthAlert
	book := purposeHealthBook{
		now:           func() time.Time { return now },
		cooldown:      15 * time.Minute,
		alertCooldown: 30 * time.Minute,
		onAlert: func(a assistantwire.PurposeHealthAlert) {
			emitted = append(emitted, a)
		},
	}
	key := purposeHealthKey{Purpose: "kb.compress", Provider: "launcher.primary", Model: "synthetic-d"}

	// Trip with 7 ok + 3 failed = 30%.
	for range 7 {
		book.record(key, nil, false, false, nil)
	}
	for range 3 {
		book.record(key, errors.New("upstream 500"), false, false, nil)
	}
	if len(emitted) != 1 {
		t.Fatalf("initial trip alerts = %d, want 1", len(emitted))
	}

	// Degraded passthrough failures within alertCooldown must be suppressed, not spammed.
	now = now.Add(5 * time.Minute)
	for range 4 {
		book.record(key, errors.New("still failing"), false, true, nil)
	}
	if len(emitted) != 1 {
		t.Fatalf("alerts within cooldown = %d, want 1", len(emitted))
	}

	// At t+15m, half-open probe fails -> re-opens circuit, still inside 30m alertCooldown (suppressed).
	now = now.Add(10 * time.Minute)
	if got := book.acquire(key); got != purposeRouteProbe {
		t.Fatalf("at +15m acquire = %v, want probe", got)
	}
	book.record(key, errors.New("probe 503"), true, false, nil)
	if len(emitted) != 1 {
		t.Fatalf("alerts at +15m = %d, want 1 (deduplicated)", len(emitted))
	}
	if got := book.acquire(key); got != purposeRouteFallback {
		t.Fatalf("immediately after failed probe acquire = %v, want fallback", got)
	}

	// At t+30m, next half-open probe also fails -> alertCooldown reached, emits 2nd alert with Suppressed == 5.
	now = now.Add(15 * time.Minute)
	if got := book.acquire(key); got != purposeRouteProbe {
		t.Fatalf("at +30m acquire = %v, want probe", got)
	}
	book.record(key, errors.New("probe 503 again"), true, false, nil)
	if len(emitted) != 2 {
		t.Fatalf("alerts at +30m = %d, want 2", len(emitted))
	}
	if emitted[1].Suppressed != 5 {
		t.Fatalf("suppressed count = %d, want 5", emitted[1].Suppressed)
	}

	// At t+45m, half-open probe succeeds -> circuit closes, window resets, traffic returns to primary.
	now = now.Add(15 * time.Minute)
	if got := book.acquire(key); got != purposeRouteProbe {
		t.Fatalf("at +45m acquire = %v, want probe", got)
	}
	book.record(key, nil, true, false, nil)
	if book.isTripped(key) {
		t.Fatal("circuit remained tripped after successful half-open probe")
	}
	if got := book.acquire(key); got != purposeRoutePrimary {
		t.Fatalf("after recovery acquire = %v, want primary", got)
	}
	snap := book.purposeSnapshot(key.Purpose, key.Provider, key.Model)
	if snap == nil || snap.State != assistantwire.PurposeCircuitClosed || snap.WindowCalls != 1 || snap.WindowFailures != 0 || snap.RecoveredAt.IsZero() {
		t.Fatalf("post-recovery snapshot = %+v", snap)
	}
}

func TestPurposeCircuitRoutesToConfiguredHealthyFallbackAndNeverCLI(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &usageStore{downStore: &downStore{memStore: &memStore{}}}
	s := newServiceOn(t, f, st)

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	)
	s.purposeHealth.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var primaryFail atomic.Bool
	var primaryHits, backupHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		if primaryFail.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"synthetic upstream error"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "primary-model", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "from-primary"}},
			"usage":   map[string]int{"input_tokens": 10, "output_tokens": 5},
		})
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "backup-model", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "from-backup"}},
			"usage":   map[string]int{"input_tokens": 12, "output_tokens": 6},
		})
	}))
	defer backupSrv.Close()

	keyPrimary, err := s.sealKey("synthetic-primary-key")
	if err != nil {
		t.Fatal(err)
	}
	keyBackup, err := s.sealKey("synthetic-backup-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s,
		storedLauncher{KeySealed: keyPrimary, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-api", Kind: "api", BaseURL: primarySrv.URL, Model: "primary-model",
		}},
		storedLauncher{KeySealed: keyBackup, ManagedLauncher: proto.ManagedLauncher{
			Name: "backup-api", Kind: "api", BaseURL: backupSrv.URL, Model: "backup-model",
		}},
	)
	// Bind kb category to launcher.primary-api.
	if err := s.saveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.primary-api", Model: "primary-model"}); err != nil {
		t.Fatal(err)
	}
	// Put a CLI launcher ("claude") in assistant.limit_fallbacks: background API purpose MUST NEVER fall back to CLI model.run.
	setSettings(t, s, func(v *Settings) { v.LimitFallbacks = []string{"claude"} })

	// Drive 15 successes + 5 failures (5/20 = 25%) on kb.project -> trips circuit open.
	client := s.purposeModel("kb.project")
	for range 15 {
		got, err := client.Complete(ctx, "", "hello", 32)
		if err != nil || got != "from-primary" {
			t.Fatalf("healthy call = %q, %v", got, err)
		}
	}
	primaryFail.Store(true)
	for range 5 {
		if _, err := client.Complete(ctx, "", "hello", 32); err == nil {
			t.Fatal("expected primary 500 failure")
		}
	}

	// Circuit is now OPEN. With only CLI "claude" in limit_fallbacks (no direct API fallback),
	// a call must NOT call model.run and must NOT route to unconfigured backup-api.
	beforePrimary := primaryHits.Load()
	_, _ = client.Complete(ctx, "", "hello", 32)
	if backupHits.Load() != 0 {
		t.Fatalf("unconfigured backup-api received %d calls before explicit configuration", backupHits.Load())
	}
	if primaryHits.Load() != beforePrimary+1 {
		t.Fatalf("expected degraded passthrough to primary when no fallback configured, hits %d -> %d", beforePrimary, primaryHits.Load())
	}
	f.mu.Lock()
	for _, c := range f.calls {
		if c.Method == proto.MethodModelRun {
			f.mu.Unlock()
			t.Fatalf("background purpose silently fell back to CLI model.run: %+v", c)
		}
	}
	f.mu.Unlock()

	// Now explicitly configure backup-api via PUT /api/v1/model-config/purpose-fallbacks.
	reqBody, _ := json.Marshal(assistantwire.PurposeFallbacksRequest{
		Fallbacks: map[string][]assistantwire.PurposeFallbackBinding{
			"kb": {{Provider: "launcher.backup-api", Model: "backup-model"}},
		},
	})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/v1/model-config/purpose-fallbacks", bytes.NewReader(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT purpose-fallbacks = %d: %s", rec.Code, rec.Body.String())
	}

	// Next call on tripped kb.project must automatically route to backup-api and succeed without hitting primary.
	primaryBeforeFallback := primaryHits.Load()
	got, err := client.Complete(ctx, "", "hello", 32)
	if err != nil || got != "from-backup" {
		t.Fatalf("fallback call = %q, %v, want from-backup", got, err)
	}
	if primaryHits.Load() != primaryBeforeFallback || backupHits.Load() != 1 {
		t.Fatalf("hits after fallback: primary=%d (was %d), backup=%d", primaryHits.Load(), primaryBeforeFallback, backupHits.Load())
	}

	// GET /api/v1/model-config must surface the tripped child circuit status on kb category.
	mcResp := modelRequest(s, "GET", "", "")
	var mcBody struct {
		Purposes []ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(mcResp.Body.Bytes(), &mcBody); err != nil {
		t.Fatal(err)
	}
	foundKB := false
	for _, p := range mcBody.Purposes {
		if p.ID == "kb" {
			foundKB = true
			if p.Circuit == nil || p.Circuit.State != assistantwire.PurposeCircuitOpen || p.Circuit.ActiveFallback != "launcher.backup-api/backup-model" {
				t.Fatalf("kb purpose circuit = %+v", p.Circuit)
			}
			if p.Status == modelUnverified || p.Status == "" {
				t.Fatalf("kb purpose status did not reflect open circuit: %q", p.Status)
			}
		}
	}
	if !foundKB {
		t.Fatal("kb purpose missing from GET /api/v1/model-config")
	}

	// Advance clock past 15m cooldown with primary healthy again -> half-open probe succeeds and restores primary!
	primaryFail.Store(false)
	clockMu.Lock()
	now = now.Add(purposeCircuitCooldown + time.Second)
	clockMu.Unlock()

	got, err = client.Complete(ctx, "", "hello", 32)
	if err != nil || got != "from-primary" {
		t.Fatalf("half-open recovery probe = %q, %v, want from-primary", got, err)
	}
	// Subsequent call runs normally on primary without touching backup.
	got, err = client.Complete(ctx, "", "hello", 32)
	if err != nil || got != "from-primary" {
		t.Fatalf("post-recovery primary call = %q, %v, want from-primary", got, err)
	}
	if backupHits.Load() != 1 {
		t.Fatalf("backup hit again after primary recovered: %d", backupHits.Load())
	}

	// Verify purposeSnapshot scoping: tripping primary-api again does NOT leak onto kb after switching kb to backup-api.
	primaryFail.Store(true)
	for range 10 {
		_, _ = client.Complete(ctx, "", "hello", 32)
	}
	if err := s.saveModelRecord(ctx, "kb", 1, ModelBinding{Provider: "launcher.backup-api", Model: "backup-model"}); err != nil {
		t.Fatal(err)
	}
	mcAfterSwitch := modelRequest(s, "GET", "", "")
	var mcBodyAfter struct {
		Purposes []ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(mcAfterSwitch.Body.Bytes(), &mcBodyAfter); err != nil {
		t.Fatal(err)
	}
	for _, p := range mcBodyAfter.Purposes {
		if p.ID == "kb" && p.Circuit != nil && p.Circuit.State == assistantwire.PurposeCircuitOpen {
			t.Fatalf("switched kb to healthy backup-api, yet stale open circuit leaked: %+v", p.Circuit)
		}
	}
}

func TestPurposeCircuitLimitFallbacksSkipsCLIUsesDirectAPI(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
	}))
	defer primarySrv.Close()
	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "direct-backup", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "via-limit-fallback"}},
		})
	}))
	defer backupSrv.Close()

	kp, _ := s.sealKey("k1")
	kt, _ := s.sealKey("k-tripped")
	kb, _ := s.sealKey("k2")
	putLaunchers(t, s,
		storedLauncher{KeySealed: kp, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-gw", Kind: "api", BaseURL: primarySrv.URL, Model: "m1",
		}},
		storedLauncher{KeySealed: kt, ManagedLauncher: proto.ManagedLauncher{
			Name: "tripped-gw", Kind: "api", BaseURL: primarySrv.URL, Model: "m-bad",
		}},
		storedLauncher{KeySealed: kb, ManagedLauncher: proto.ManagedLauncher{
			Name: "backup-gw", Kind: "api", BaseURL: backupSrv.URL, Model: "direct-backup",
		}},
	)
	if err := s.saveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.primary-gw", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	// Pre-trip tripped-gw on info.tag so it must also be skipped when selecting a healthy fallback.
	trippedKey := purposeHealthKey{Purpose: "info.tag", Provider: "launcher.tripped-gw", Model: "m-bad"}
	for range 10 {
		s.purposeHealth.record(trippedKey, errors.New("upstream 500"), false, false, nil)
	}
	// Put CLI launcher "claude" first, tripped API "tripped-gw" second, healthy direct API "backup-gw" third.
	// Must skip both "claude" (CLI) and "tripped-gw" (open circuit) and pick "backup-gw".
	setSettings(t, s, func(v *Settings) { v.LimitFallbacks = []string{"claude", "tripped-gw", "backup-gw"} })

	client := s.purposeModel("info.tag")
	for range 10 {
		_, _ = client.Complete(ctx, "", "x", 16)
	}
	got, err := client.Complete(ctx, "", "x", 16)
	if err != nil || got != "via-limit-fallback" {
		t.Fatalf("limit_fallbacks direct API route = %q, %v, want via-limit-fallback", got, err)
	}
}

func TestPurposeHealthHTTPRoutesAndValidation(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	// Non-full role gets 403 on both GET health and PUT purpose-fallbacks.
	r := httptest.NewRequest("GET", "/api/v1/model-config/health", nil)
	r.Header.Set(RoleHeader, "guest")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("guest GET health = %d, want 403", w.Code)
	}

	// Reject CLI launcher in PUT purpose-fallbacks.
	badCLI, _ := json.Marshal(assistantwire.PurposeFallbacksRequest{
		Fallbacks: map[string][]assistantwire.PurposeFallbackBinding{"kb": {{Provider: "launcher.claude"}}},
	})
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/model-config/purpose-fallbacks", bytes.NewReader(badCLI)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("CLI launcher fallback PUT = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Reject launcher-kind purpose ("assistant").
	badPurpose, _ := json.Marshal(assistantwire.PurposeFallbacksRequest{
		Fallbacks: map[string][]assistantwire.PurposeFallbackBinding{"assistant": {{Provider: "launcher.claude"}}},
	})
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/model-config/purpose-fallbacks", bytes.NewReader(badPurpose)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("launcher purpose PUT = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Full role GET /api/v1/model-config/health returns valid structured JSON.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/model-config/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET health = %d: %s", w.Code, w.Body.String())
	}
	var resp assistantwire.PurposeHealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode health: %v (%s)", err, w.Body.String())
	}
	if resp.Records == nil || resp.Alerts == nil || resp.Fallbacks == nil {
		t.Fatalf("expected non-nil collections: %+v", resp)
	}
}

func TestPurposeCircuitConcurrentRace(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	)
	book := purposeHealthBook{
		now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	}
	keys := []purposeHealthKey{
		{Purpose: "kb.project", Provider: "launcher.a", Model: "m1"},
		{Purpose: "agent.title", Provider: "launcher.a", Model: "m2"},
		{Purpose: "info.tag", Provider: "launcher.b", Model: "m3"},
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 60 {
				key := keys[(id+i)%len(keys)]
				dec := book.acquire(key)
				switch dec {
				case purposeRouteProbe:
					if i%2 == 0 {
						book.record(key, nil, true, false, nil)
					} else {
						book.record(key, errors.New("probe fail"), true, false, nil)
					}
				case purposeRouteFallback:
					book.noteFallbackRouted(key, "launcher.backup/m-ok", nil)
					_ = book.isTripped(key)
				default:
					if i%3 == 0 {
						book.record(key, errors.New("boom"), false, false, nil)
					} else if i%7 == 0 {
						book.record(key, context.Canceled, false, false, nil)
					} else {
						book.record(key, nil, false, false, nil)
					}
				}
				if i%10 == 0 {
					clockMu.Lock()
					now = now.Add(5 * time.Minute)
					clockMu.Unlock()
					_ = book.snapshots("")
					_ = book.recentAlerts("")
					_ = book.purposeSnapshot(key.Purpose, key.Provider, key.Model)
				}
			}
		}(g)
	}
	wg.Wait()
}
