//go:build !assistant_shard || assistant_models

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPurposeHealthSlidingWindowThresholds(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := models.PurposeHealthBook{Now: func() time.Time { return now }}
	key := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary", Model: "synthetic-a"}

	// Below minSamples (9/9 failures = 100%): circuit stays closed.
	for i := range 9 {
		book.Record(key, fmt.Errorf("upstream 500 #%d", i), false, 0, false, nil)
	}
	if got, _ := book.Acquire(key); got != models.PurposeRoutePrimary {
		t.Fatalf("below minSamples: acquire = %v, want primary", got)
	}
	if book.IsTripped(key) {
		t.Fatal("circuit tripped below minSamples")
	}

	// Reset with a clean key for exact boundary tests: 2/10 = 20% stays closed; 4/20 = 20% stays closed.
	keyBoundary := models.PurposeHealthKey{Purpose: "agent.title", Provider: "launcher.primary", Model: "synthetic-b"}
	for range 8 {
		book.Record(keyBoundary, nil, false, 0, false, nil)
	}
	for range 2 {
		book.Record(keyBoundary, errors.New("upstream 502"), false, 0, false, nil)
	}
	if book.IsTripped(keyBoundary) {
		t.Fatal("circuit tripped at exact 20% (2/10)")
	}
	for range 8 {
		book.Record(keyBoundary, nil, false, 0, false, nil)
	}
	for range 2 {
		book.Record(keyBoundary, errors.New("upstream 502"), false, 0, false, nil)
	}
	if book.IsTripped(keyBoundary) {
		t.Fatal("circuit tripped at exact 20% (4/20)")
	}

	// Sliding window eviction: 16 successes + 4 failures (20%), then 1 more success evicts oldest success,
	// leaving 4/20; then 1 failure evicts oldest success, giving 5/20 = 25% -> TRIPS OPEN.
	book.Record(keyBoundary, nil, false, 0, false, nil)
	if book.IsTripped(keyBoundary) {
		t.Fatal("circuit tripped at 4/20 after success")
	}
	book.Record(keyBoundary, errors.New("upstream 504"), false, 0, false, nil)
	if !book.IsTripped(keyBoundary) {
		t.Fatal("circuit did not trip at 5/20 = 25%")
	}
	snap := book.PurposeSnapshot(keyBoundary.Purpose, keyBoundary.Provider, keyBoundary.Model)
	if snap == nil || snap.State != assistantwire.PurposeCircuitOpen || snap.WindowCalls != 20 || snap.WindowFailures != 5 {
		t.Fatalf("unexpected snapshot after trip: %+v", snap)
	}
	if snap.FailureRate != 0.25 {
		t.Fatalf("failure rate = %v, want 0.25", snap.FailureRate)
	}
	if got, _ := book.Acquire(keyBoundary); got != models.PurposeRouteFallback {
		t.Fatalf("open circuit acquire = %v, want fallback", got)
	}
}

func TestPurposeHealthIgnoresContextCanceled(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := models.PurposeHealthBook{Now: func() time.Time { return now }}
	key := models.PurposeHealthKey{Purpose: "info.tag", Provider: "launcher.primary", Model: "synthetic-c"}

	// 15 caller cancellations must never count as calls or failures and never trip the circuit.
	for range 15 {
		book.Record(key, fmt.Errorf("aborted: %w", context.Canceled), false, 0, false, nil)
	}
	if book.IsTripped(key) {
		t.Fatal("context.Canceled tripped circuit")
	}
	if snaps := book.Snapshots(key.Purpose); len(snaps) != 0 {
		t.Fatalf("context.Canceled recorded samples: %+v", snaps)
	}

	// Trip the circuit with 3/10 real failures (30%), advance past cooldown, start half-open probe, cancel probe.
	for range 7 {
		book.Record(key, nil, false, 0, false, nil)
	}
	for range 3 {
		book.Record(key, errors.New("upstream timeout"), false, 0, false, nil)
	}
	if !book.IsTripped(key) {
		t.Fatal("expected circuit open at 3/10")
	}
	now = now.Add(models.PurposeCircuitCooldown)
	got, tok := book.Acquire(key)
	if got != models.PurposeRouteProbe || tok == 0 {
		t.Fatalf("after cooldown acquire = (%v, %d), want (probe, >0)", got, tok)
	}
	// While probe is in flight, another caller routes to fallback (never a second probe).
	if got, _ := book.Acquire(key); got != models.PurposeRouteFallback {
		t.Fatalf("concurrent acquire during probe = %v, want fallback", got)
	}
	// Canceling the probe with matching token releases probing cleanly so the next call can probe immediately.
	book.Record(key, context.Canceled, true, tok, false, nil)
	if got, tok2 := book.Acquire(key); got != models.PurposeRouteProbe || tok2 <= tok {
		t.Fatalf("acquire after canceled probe = (%v, %d), want (probe, >%d)", got, tok2, tok)
	}
}

func TestPurposeCircuitAlertDeduplicationAndHalfOpenRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var emitted []assistantwire.PurposeHealthAlert
	book := models.PurposeHealthBook{
		Now:           func() time.Time { return now },
		Cooldown:      15 * time.Minute,
		AlertCooldown: 30 * time.Minute,
		OnAlert: func(a assistantwire.PurposeHealthAlert) {
			emitted = append(emitted, a)
		},
	}
	key := models.PurposeHealthKey{Purpose: "kb.compress", Provider: "launcher.primary", Model: "synthetic-d"}

	// Trip with 7 ok + 3 failed = 30%.
	for range 7 {
		book.Record(key, nil, false, 0, false, nil)
	}
	for range 3 {
		book.Record(key, errors.New("upstream 500"), false, 0, false, nil)
	}
	if len(emitted) != 1 {
		t.Fatalf("initial trip alerts = %d, want 1", len(emitted))
	}

	// Degraded passthrough failures within alertCooldown must be suppressed, not spammed.
	now = now.Add(5 * time.Minute)
	for range 4 {
		book.Record(key, errors.New("still failing"), false, 0, true, nil)
	}
	if len(emitted) != 1 {
		t.Fatalf("alerts within cooldown = %d, want 1", len(emitted))
	}

	// At t+15m, half-open probe fails -> re-opens circuit, still inside 30m alertCooldown (suppressed).
	now = now.Add(10 * time.Minute)
	got, tok := book.Acquire(key)
	if got != models.PurposeRouteProbe {
		t.Fatalf("at +15m acquire = %v, want probe", got)
	}
	book.Record(key, errors.New("probe 503"), true, tok, false, nil)
	if len(emitted) != 1 {
		t.Fatalf("alerts at +15m = %d, want 1 (deduplicated)", len(emitted))
	}
	if got, _ := book.Acquire(key); got != models.PurposeRouteFallback {
		t.Fatalf("immediately after failed probe acquire = %v, want fallback", got)
	}

	// At t+30m, next half-open probe also fails -> alertCooldown reached, emits 2nd alert with Suppressed == 5.
	now = now.Add(15 * time.Minute)
	got, tok = book.Acquire(key)
	if got != models.PurposeRouteProbe {
		t.Fatalf("at +30m acquire = %v, want probe", got)
	}
	book.Record(key, errors.New("probe 503 again"), true, tok, false, nil)
	if len(emitted) != 2 {
		t.Fatalf("alerts at +30m = %d, want 2", len(emitted))
	}
	if emitted[1].Suppressed != 5 {
		t.Fatalf("suppressed count = %d, want 5", emitted[1].Suppressed)
	}

	// At t+45m, half-open probe succeeds -> circuit closes, window resets, traffic returns to primary.
	now = now.Add(15 * time.Minute)
	got, tok = book.Acquire(key)
	if got != models.PurposeRouteProbe {
		t.Fatalf("at +45m acquire = %v, want probe", got)
	}
	book.Record(key, nil, true, tok, false, nil)
	if book.IsTripped(key) {
		t.Fatal("circuit remained tripped after successful half-open probe")
	}
	if got, _ := book.Acquire(key); got != models.PurposeRoutePrimary {
		t.Fatalf("after recovery acquire = %v, want primary", got)
	}
	snap := book.PurposeSnapshot(key.Purpose, key.Provider, key.Model)
	if snap == nil || snap.State != assistantwire.PurposeCircuitClosed || snap.WindowCalls != 1 || snap.WindowFailures != 0 || snap.RecoveredAt.IsZero() {
		t.Fatalf("post-recovery snapshot = %+v", snap)
	}
}

func TestPurposeCircuitProbeGenerationTokenAndPanicRelease(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := models.PurposeHealthBook{
		Now:          func() time.Time { return now },
		Cooldown:     15 * time.Minute,
		ProbeTimeout: 5 * time.Minute,
	}
	key := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary", Model: "m-token"}

	// Trip open.
	for range 10 {
		book.Record(key, errors.New("500"), false, 0, false, nil)
	}
	// Advance past cooldown -> Probe A gets token1.
	now = now.Add(15 * time.Minute)
	dec1, tok1 := book.Acquire(key)
	if dec1 != models.PurposeRouteProbe || tok1 == 0 {
		t.Fatalf("probe A acquire = (%v, %d)", dec1, tok1)
	}

	// Probe A hangs past probeTimeout -> Probe B gets token2.
	now = now.Add(5 * time.Minute)
	dec2, tok2 := book.Acquire(key)
	if dec2 != models.PurposeRouteProbe || tok2 <= tok1 {
		t.Fatalf("probe B acquire = (%v, %d), want token > %d", dec2, tok2, tok1)
	}

	// Late cancellation of Probe A (tok1) MUST NOT release Probe B's active probe slot!
	book.Record(key, context.Canceled, true, tok1, false, nil)
	if dec3, _ := book.Acquire(key); dec3 != models.PurposeRouteFallback {
		t.Fatalf("stale probe A cancel unlocked probe B slot: acquire = %v, want fallback", dec3)
	}

	// Probe B succeeds and closes circuit; then stale Probe A returns failure -> MUST NOT re-open circuit!
	book.Record(key, nil, true, tok2, false, nil)
	if book.IsTripped(key) {
		t.Fatal("circuit not closed after probe B succeeded")
	}
	book.Record(key, errors.New("late probe A 504"), true, tok1, false, nil)
	if book.IsTripped(key) {
		t.Fatal("late failed probe A re-opened circuit already closed by probe B")
	}

	// Panic cleanup test: if underlying ai.Client.Chat panics mid-probe, WithPanicCleanup releases probe immediately!
	for range 10 {
		book.Record(key, errors.New("500"), false, 0, false, nil)
	}
	now = now.Add(15 * time.Minute)
	decP, tokP := book.Acquire(key)
	if decP != models.PurposeRouteProbe {
		t.Fatalf("expected probe before panic, got %v", decP)
	}
	panicClient := ai.NewRun(ai.Config{Model: "m-token"}, func(context.Context, ai.Request) (ai.Reply, error) {
		panic("synthetic transport panic")
	}).WithPanicCleanup(func() {
		book.ReleaseProbe(key, tokP)
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		_, _ = panicClient.Complete(context.Background(), "", "hi", 8)
	}()
	// Probe slot MUST be released immediately (next acquire gets a fresh probe without waiting 5m!).
	if decAfter, tokAfter := book.Acquire(key); decAfter != models.PurposeRouteProbe || tokAfter <= tokP {
		t.Fatalf("after panic acquire = (%v, %d), want immediate probe > %d", decAfter, tokAfter, tokP)
	}
}

func TestPurposeCircuitTrippedFallbackRecoversAndStaleFallbackClears(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	)
	s.models().PurposeHealthState().Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var backupFail atomic.Bool
	var backupHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"primary down"}}`))
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		if backupFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"backup down"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "backup-m", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "from-recovered-backup"}},
		})
	}))
	defer backupSrv.Close()

	kp, _ := s.models().SealKey("kp")
	kb, _ := s.models().SealKey("kb")
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: kp, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-a", Kind: "api", BaseURL: primarySrv.URL, Model: "primary-m",
		}},
		models.StoredLauncher{KeySealed: kb, ManagedLauncher: proto.ManagedLauncher{
			Name: "backup-b", Kind: "api", BaseURL: backupSrv.URL, Model: "backup-m",
		}},
	)
	if err := s.models().SaveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.primary-a", Model: "primary-m"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, models.PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
		"kb": {{Provider: "launcher.backup-b", Model: "backup-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	client := s.models().PurposeModel("kb.project")
	// 1. Trip primary-a (10 failures).
	for range 10 {
		_, _ = client.Complete(ctx, "", "x", 16)
	}
	// 2. Route to backup-b (healthy) -> sets activeFallback.
	if got, err := client.Complete(ctx, "", "x", 16); err != nil || got != "from-recovered-backup" {
		t.Fatalf("initial fallback = %q, %v", got, err)
	}
	primaryKey := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary-a", Model: "primary-m"}
	if snap := s.models().PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model); snap == nil || snap.ActiveFallback != "launcher.backup-b/backup-m" {
		t.Fatalf("expected activeFallback set, got %+v", snap)
	}

	// 3. Break backup-b and trip it too (10 failures -> backup-b circuit opens at T+1m).
	clockMu.Lock()
	now = now.Add(time.Minute)
	clockMu.Unlock()
	backupFail.Store(true)
	for range 10 {
		_, _ = client.Complete(ctx, "", "x", 16)
	}
	backupKey := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.backup-b", Model: "backup-m"}
	if !s.models().PurposeHealthState().IsTripped(backupKey) {
		t.Fatal("expected backup-b circuit to trip open")
	}

	// 4. Next call has NO healthy fallback -> degraded passthrough to primary AND clears stale activeFallback!
	backupBefore := backupHits.Load()
	_, _ = client.Complete(ctx, "", "x", 16)
	if backupHits.Load() != backupBefore {
		t.Fatalf("tripped backup-b called while cooling down: %d -> %d", backupBefore, backupHits.Load())
	}
	if snap := s.models().PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model); snap == nil || snap.ActiveFallback != "" {
		t.Fatalf("stale activeFallback was not cleared on degradedPassthrough: %+v", snap)
	}

	// 5. Advance to T+15m (primary-a probe fails -> re-opens until T+30m), then T+16m (backup-b cooldown expired!)
	// with backup-b healthy again -> backup-b MUST half-open probe, recover, and serve traffic!
	backupFail.Store(false)
	clockMu.Lock()
	now = now.Add(14 * time.Minute) // T+15m: primary-a probes and fails (re-opens until T+30m)
	clockMu.Unlock()
	if _, err := client.Complete(ctx, "", "x", 16); err == nil {
		t.Fatal("expected primary-a probe at T+15m to fail")
	}
	clockMu.Lock()
	now = now.Add(2 * time.Minute) // T+17m: primary-a still open until T+30m, backup-b cooldown (T+16m) expired!
	clockMu.Unlock()

	got, err := client.Complete(ctx, "", "x", 16)
	if err != nil || got != "from-recovered-backup" {
		t.Fatalf("backup-b half-open recovery failed: got %q, %v", got, err)
	}
	if s.models().PurposeHealthState().IsTripped(backupKey) {
		t.Fatal("backup-b stayed tripped after successful half-open recovery probe")
	}
	if snap := s.models().PurposeHealthState().PurposeSnapshot(primaryKey.Purpose, primaryKey.Provider, primaryKey.Model); snap == nil || snap.ActiveFallback != "launcher.backup-b/backup-m" {
		t.Fatalf("expected activeFallback restored after backup-b recovery: %+v", snap)
	}
}

func TestPurposeCircuitDefersProbeWhenPrimaryIsAIHeld(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	var (
		clockMu sync.Mutex
		now     = time.Now().UTC()
	)
	s.models().PurposeHealthState().Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var sendQuota atomic.Bool
	var primaryHits, backupHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if sendQuota.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"account_quota_exhausted","message":"quota exhausted"}}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"synthetic 500"}}`))
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "backup-model", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "from-backup-while-held"}},
		})
	}))
	defer backupSrv.Close()

	kp, _ := s.models().SealKey("held-primary-key-" + t.Name())
	kb, _ := s.models().SealKey("held-backup-key-" + t.Name())
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: kp, ManagedLauncher: proto.ManagedLauncher{
			Name: "held-primary", Kind: "api", BaseURL: primarySrv.URL, Model: "m-held",
		}},
		models.StoredLauncher{KeySealed: kb, ManagedLauncher: proto.ManagedLauncher{
			Name: "held-backup", Kind: "api", BaseURL: backupSrv.URL, Model: "backup-model",
		}},
	)
	if err := s.models().SaveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.held-primary", Model: "m-held"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, models.PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
		"kb": {{Provider: "launcher.held-backup", Model: "backup-model"}},
	}); err != nil {
		t.Fatal(err)
	}

	client := s.models().PurposeModel("kb.project")
	// 1. 10 HTTP 500s on kb.project -> trips kb.project circuit open (openUntil = T+15m).
	for range 10 {
		_, _ = client.Complete(ctx, "", "x", 16)
	}
	// 2. Primary gateway ALSO receives an HTTP 429 account_quota_exhausted (e.g. via another purpose on the same
	// connection) -> places held-primary under a 30m ai.Held pause!
	sendQuota.Store(true)
	if err := s.models().SaveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.held-primary", Model: "m-held"}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.models().PurposeModel("agent.title").Complete(ctx, "", "x", 16)

	cfg, err := s.models().ApiConfig(ctx, ModelBinding{Provider: "launcher.held-primary", Model: "m-held"})
	if err != nil || ai.Held(cfg) == nil {
		t.Fatalf("expected primary to be ai.Held after quota 429, err=%v held=%v", err, ai.Held(cfg))
	}

	// Advance circuit clock past 15m cooldown while primary is STILL ai.Held (30m pause).
	// Every call in T+15m..T+25m MUST defer the probe and route directly to held-backup!
	primaryBefore := primaryHits.Load()
	clockMu.Lock()
	now = now.Add(16 * time.Minute)
	clockMu.Unlock()
	for i := range 5 {
		got, err := client.Complete(ctx, "", "x", 16)
		if err != nil || got != "from-backup-while-held" {
			t.Fatalf("call #%d during ai.Held = %q, %v, want from-backup-while-held", i, got, err)
		}
	}
	if primaryHits.Load() != primaryBefore {
		t.Fatalf("primary was hit while ai.Held: %d -> %d", primaryBefore, primaryHits.Load())
	}
	if backupHits.Load() != 5 {
		t.Fatalf("backup hits = %d, want 5", backupHits.Load())
	}
}

func TestPurposeCircuitModelRPCExtensionAndTodoTitleAndDefaultRecovery(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	)
	s.models().PurposeHealthState().Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var primaryFail atomic.Bool
	primaryFail.Store(true)
	var primaryHits, backupHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		if primaryFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"primary down"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "m-primary", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "primary-ok"}},
		})
	}))
	defer primarySrv.Close()

	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "m-backup", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "backup-ok"}},
		})
	}))
	defer backupSrv.Close()

	kp, _ := s.models().SealKey("kp")
	kb, _ := s.models().SealKey("kb")
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: kp, ManagedLauncher: proto.ManagedLauncher{
			Name: "p-main", Kind: "api", BaseURL: primarySrv.URL, Model: "m-primary",
		}},
		models.StoredLauncher{KeySealed: kb, ManagedLauncher: proto.ManagedLauncher{
			Name: "p-bak", Kind: "api", BaseURL: backupSrv.URL, Model: "m-backup",
		}},
	)
	if err := s.models().SaveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.p-main", Model: "m-primary"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store().PutSetting(ctx, models.PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
		"*": {{Provider: "launcher.p-bak", Model: "m-backup"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Subtest A: laterTodoTitleModel routes through resolvePurposeClient and uses configured fallback once tripped!
	for range 10 {
		cl, _, err := s.laterTodoTitleModel(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = cl.Complete(ctx, "", "title this", 16)
	}
	cl, _, err := s.laterTodoTitleModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := cl.Complete(ctx, "", "title this", 16)
	if err != nil || got != "backup-ok" {
		t.Fatalf("laterTodoTitleModel fallback = %q, %v, want backup-ok", got, err)
	}

	// Subtest A2: runModelCall non-candidate-chain path routes through resolvePurposeClient once tripped!
	if err := s.models().SaveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.p-main", Model: "m-primary"}); err != nil {
		t.Fatal(err)
	}
	nonChainCall := models.CheckedCall{
		P:       assistantwire.ModelCompleteParams{MaxTokens: 16},
		Turns:   []ai.Message{{Role: ai.RoleUser, Content: "summarize"}},
		Timeout: 5 * time.Second,
	}
	for range 10 {
		_, _ = s.models().RunModelCall(ctx, "kb.project", "synthetic", "kb", nonChainCall)
	}
	if res, err := s.models().RunModelCall(ctx, "kb.project", "synthetic", "kb", nonChainCall); err != nil || res.Text != "backup-ok" {
		t.Fatalf("runModelCall non-chain fallback = %q, %v, want backup-ok", res.Text, err)
	}

	// Subtest B: runModelCall on extension.<id> with Candidates.Custom skips tripped candidate #0 and recovers after cooldown!
	extPurpose := "extension.synthetic_ext"
	if err := s.store().PutSetting(ctx, models.ModelRecordKey(extPurpose), models.ModelRecord{
		Revision: 1,
		Binding:  ModelBinding{Provider: "launcher.p-main", Model: "m-primary"},
		Candidates: &models.CandidateSetting{
			Mode: models.CandidatesCustom,
			Custom: []ModelBinding{
				{Provider: "launcher.p-main", Model: "m-primary"},
				{Provider: "launcher.p-bak", Model: "m-backup"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	call := models.CheckedCall{
		P:       assistantwire.ModelCompleteParams{MaxTokens: 16},
		Turns:   []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
		Timeout: 5 * time.Second,
	}
	// First 10 calls try candidate #0 (fails) then succeed on #1 -> trips candidate #0!
	for i := range 10 {
		res, err := s.models().RunModelCall(ctx, extPurpose, "synthetic", "synthetic", call)
		if err != nil || res.Text != "backup-ok" {
			t.Fatalf("ext call #%d = %q, %v", i, res.Text, err)
		}
	}
	// Call #11 MUST skip tripped candidate #0 completely (0 hits on primarySrv) and go straight to #1!
	pHitsBefore := primaryHits.Load()
	res, err := s.models().RunModelCall(ctx, extPurpose, "synthetic", "synthetic", call)
	if err != nil || res.Text != "backup-ok" {
		t.Fatalf("ext call #11 = %q, %v", res.Text, err)
	}
	if primaryHits.Load() != pHitsBefore {
		t.Fatalf("runCandidates did not skip tripped candidate #0: primaryHits %d -> %d", pHitsBefore, primaryHits.Load())
	}
	// Advance past cooldown with primary healthy -> half-open probe succeeds and restores candidate #0!
	primaryFail.Store(false)
	clockMu.Lock()
	now = now.Add(models.PurposeCircuitCooldown + time.Second)
	clockMu.Unlock()
	res, err = s.models().RunModelCall(ctx, extPurpose, "synthetic", "synthetic", call)
	if err != nil || res.Text != "primary-ok" {
		t.Fatalf("ext recovery call = %q, %v, want primary-ok", res.Text, err)
	}

	// Subtest C: default branch defensive recovery closes expired open circuit on direct success.
	defKey := models.PurposeHealthKey{Purpose: "agent.title", Provider: "launcher.p-main", Model: "m-primary"}
	for range 10 {
		s.models().PurposeHealthState().Record(defKey, errors.New("500"), false, 0, false, nil)
	}
	if !s.models().PurposeHealthState().IsTripped(defKey) {
		t.Fatal("expected defKey open")
	}
	clockMu.Lock()
	now = now.Add(models.PurposeCircuitCooldown + time.Second)
	clockMu.Unlock()
	s.models().PurposeHealthState().Record(defKey, nil, false, 0, false, nil)
	if s.models().PurposeHealthState().IsTripped(defKey) {
		t.Fatal("default record branch failed to close expired open circuit on success")
	}
}

func TestPurposeHealthMapCapAndFallbackValidationAndViaMachine(t *testing.T) {
	// Subtest A: bounded entries map evicts oldest Closed entries first while preserving Open entries.
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	book := models.PurposeHealthBook{
		Now:        func() time.Time { return now },
		MaxEntries: 4,
	}
	openKey := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.open", Model: "m0"}
	for range 10 {
		book.Record(openKey, errors.New("500"), false, 0, false, nil)
	}
	for i := 1; i <= 5; i++ {
		now = now.Add(time.Minute)
		k := models.PurposeHealthKey{Purpose: fmt.Sprintf("p.%d", i), Provider: "launcher.ok", Model: "m"}
		book.Record(k, nil, false, 0, false, nil)
	}
	if len(book.Entries) != 4 {
		t.Fatalf("entries len = %d, want 4 (capped)", len(book.Entries))
	}
	if !book.IsTripped(openKey) {
		t.Fatal("eviction dropped active open circuit instead of oldest closed entry")
	}
	if _, exists := book.Entries[models.PurposeHealthKey{Purpose: "p.1", Provider: "launcher.ok", Model: "m"}]; exists {
		t.Fatal("oldest closed entry p.1 was not evicted")
	}

	// Subtest B: validatePurposeFallbacks strict checks (untrimmed key, hidden launcher, bad effort, key cap, valid effort).
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, &memStore{})

	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "m-ok", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": "ok-direct"}},
		})
	}))
	defer goodSrv.Close()
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer badSrv.Close()

	k1, _ := s.models().SealKey("k1")
	k2, _ := s.models().SealKey("k2")
	k3, _ := s.models().SealKey("k3")
	k4, _ := s.models().SealKey("k4")
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: k1, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-api", Kind: "api", BaseURL: badSrv.URL, Model: "m-bad",
		}},
		models.StoredLauncher{KeySealed: k2, ManagedLauncher: proto.ManagedLauncher{
			Name: "hidden-api", Kind: "api", BaseURL: goodSrv.URL, Model: "m-hid",
		}},
		models.StoredLauncher{KeySealed: k3, ViaMachine: "ghost-machine", ManagedLauncher: proto.ManagedLauncher{
			Name: "via-ghost-api", Kind: "api", BaseURL: goodSrv.URL, Model: "m-ghost",
		}},
		models.StoredLauncher{KeySealed: k4, ManagedLauncher: proto.ManagedLauncher{
			Name: "good-api", Kind: "api", BaseURL: goodSrv.URL, Model: "m-ok",
		}},
	)
	if err := s.store().PutSetting(ctx, models.LaunchersHiddenKey, []string{"hidden-api"}); err != nil {
		t.Fatal(err)
	}

	putFallbacks := func(payload map[string][]assistantwire.PurposeFallbackBinding) int {
		raw, _ := json.Marshal(assistantwire.PurposeFallbacksRequest{Fallbacks: payload})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/model-config/purpose-fallbacks", bytes.NewReader(raw)))
		return w.Code
	}
	if code := putFallbacks(map[string][]assistantwire.PurposeFallbackBinding{
		" kb ": {{Provider: "launcher.good-api"}},
	}); code != http.StatusBadRequest {
		t.Fatalf("untrimmed key PUT = %d, want 400", code)
	}
	if code := putFallbacks(map[string][]assistantwire.PurposeFallbackBinding{
		"kb": {{Provider: "launcher.hidden-api"}},
	}); code != http.StatusBadRequest {
		t.Fatalf("hidden launcher PUT = %d, want 400", code)
	}
	if code := putFallbacks(map[string][]assistantwire.PurposeFallbackBinding{
		"kb": {{Provider: "launcher.good-api", Effort: "bogus\ninvalid"}},
	}); code != http.StatusBadRequest {
		t.Fatalf("invalid effort PUT = %d, want 400", code)
	}
	tooMany := map[string][]assistantwire.PurposeFallbackBinding{}
	for i := range models.MaxPurposeFallbackKeys + 1 {
		tooMany[fmt.Sprintf("k%d", i)] = nil
	}
	if code := putFallbacks(tooMany); code != http.StatusBadRequest {
		t.Fatalf("too many keys PUT = %d, want 400", code)
	}
	// Valid effort + unknown ViaMachine candidate ahead of good-api succeeds PUT,
	// and at runtime unknown ViaMachine MUST be skipped in favor of good-api!
	if code := putFallbacks(map[string][]assistantwire.PurposeFallbackBinding{
		"kb": {
			{Provider: "launcher.via-ghost-api", Model: "m-ghost", Effort: "low"},
			{Provider: "launcher.good-api", Model: "m-ok", Effort: "low"},
		},
	}); code != http.StatusOK {
		t.Fatalf("valid effort PUT = %d, want 200", code)
	}
	if err := s.models().SaveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.primary-api", Model: "m-bad"}); err != nil {
		t.Fatal(err)
	}
	client := s.models().PurposeModel("kb.project")
	for range 10 {
		_, _ = client.Complete(ctx, "", "x", 16)
	}
	got, err := client.Complete(ctx, "", "x", 16)
	if err != nil || got != "ok-direct" {
		t.Fatalf("unknown ViaMachine was not skipped: got %q, %v", got, err)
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
	s.models().PurposeHealthState().Now = func() time.Time {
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

	keyPrimary, err := s.models().SealKey("synthetic-primary-key")
	if err != nil {
		t.Fatal(err)
	}
	keyBackup, err := s.models().SealKey("synthetic-backup-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: keyPrimary, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-api", Kind: "api", BaseURL: primarySrv.URL, Model: "primary-model",
		}},
		models.StoredLauncher{KeySealed: keyBackup, ManagedLauncher: proto.ManagedLauncher{
			Name: "backup-api", Kind: "api", BaseURL: backupSrv.URL, Model: "backup-model",
		}},
	)
	// Bind kb category to launcher.primary-api.
	if err := s.models().SaveModelRecord(ctx, "kb", 0, ModelBinding{Provider: "launcher.primary-api", Model: "primary-model"}); err != nil {
		t.Fatal(err)
	}
	// Put a CLI launcher ("claude") in assistant.limit_fallbacks: background API purpose MUST NEVER fall back to CLI model.run.
	setSettings(t, s, func(v *Settings) { v.LimitFallbacks = []string{"claude"} })

	// Drive 15 successes + 5 failures (5/20 = 25%) on kb.project -> trips circuit open.
	client := s.models().PurposeModel("kb.project")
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
		Purposes []models.ModelPurpose `json:"purposes"`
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
			if p.Status == models.ModelUnverified || p.Status == "" {
				t.Fatalf("kb purpose status did not reflect open circuit: %q", p.Status)
			}
		}
	}
	if !foundKB {
		t.Fatal("kb purpose missing from GET /api/v1/model-config")
	}

	// Verify distinct half-open status text (no stale "until" timestamp) while a probe is in flight.
	kbKey := models.PurposeHealthKey{Purpose: "kb.project", Provider: "launcher.primary-api", Model: "primary-model"}
	clockMu.Lock()
	now = now.Add(models.PurposeCircuitCooldown + time.Second)
	clockMu.Unlock()
	dec, tok := s.models().PurposeHealthState().Acquire(kbKey)
	if dec != models.PurposeRouteProbe {
		t.Fatalf("expected half-open probe, got %v", dec)
	}
	mcHalf := modelRequest(s, "GET", "", "")
	var mcHalfBody struct {
		Purposes []models.ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(mcHalf.Body.Bytes(), &mcHalfBody); err != nil {
		t.Fatal(err)
	}
	for _, p := range mcHalfBody.Purposes {
		if p.ID == "kb" {
			if p.Circuit == nil || p.Circuit.State != assistantwire.PurposeCircuitHalfOpen {
				t.Fatalf("expected half-open circuit in model-config, got %+v", p.Circuit)
			}
			if strings.Contains(p.Status, "12:15") || strings.Contains(p.Status, "until") || strings.Contains(p.Status, "至") {
				t.Fatalf("half-open status leaked stale open_until wording: %q", p.Status)
			}
		}
	}
	s.models().PurposeHealthState().ReleaseProbe(kbKey, tok)

	// Half-open probe with primary healthy again -> succeeds and restores primary!
	primaryFail.Store(false)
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
	if err := s.models().SaveModelRecord(ctx, "kb", 1, ModelBinding{Provider: "launcher.backup-api", Model: "backup-model"}); err != nil {
		t.Fatal(err)
	}
	mcAfterSwitch := modelRequest(s, "GET", "", "")
	var mcBodyAfter struct {
		Purposes []models.ModelPurpose `json:"purposes"`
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

	kp, _ := s.models().SealKey("k1")
	kt, _ := s.models().SealKey("k-tripped")
	kb, _ := s.models().SealKey("k2")
	putLaunchers(t, s,
		models.StoredLauncher{KeySealed: kp, ManagedLauncher: proto.ManagedLauncher{
			Name: "primary-gw", Kind: "api", BaseURL: primarySrv.URL, Model: "m1",
		}},
		models.StoredLauncher{KeySealed: kt, ManagedLauncher: proto.ManagedLauncher{
			Name: "tripped-gw", Kind: "api", BaseURL: primarySrv.URL, Model: "m-bad",
		}},
		models.StoredLauncher{KeySealed: kb, ManagedLauncher: proto.ManagedLauncher{
			Name: "backup-gw", Kind: "api", BaseURL: backupSrv.URL, Model: "direct-backup",
		}},
	)
	if err := s.models().SaveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.primary-gw", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	// Pre-trip tripped-gw on info.tag so it must also be skipped when selecting a healthy fallback.
	trippedKey := models.PurposeHealthKey{Purpose: "info.tag", Provider: "launcher.tripped-gw", Model: "m-bad"}
	for range 10 {
		s.models().PurposeHealthState().Record(trippedKey, errors.New("upstream 500"), false, 0, false, nil)
	}
	// Put CLI launcher "claude" first, tripped API "tripped-gw" second, healthy direct API "backup-gw" third.
	// Must skip both "claude" (CLI) and "tripped-gw" (open circuit) and pick "backup-gw".
	setSettings(t, s, func(v *Settings) { v.LimitFallbacks = []string{"claude", "tripped-gw", "backup-gw"} })

	client := s.models().PurposeModel("info.tag")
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
	book := models.PurposeHealthBook{
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	}
	keys := []models.PurposeHealthKey{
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
				dec, tok := book.Acquire(key)
				switch dec {
				case models.PurposeRouteProbe:
					if i%2 == 0 {
						book.Record(key, nil, true, tok, false, nil)
					} else {
						book.Record(key, errors.New("probe fail"), true, tok, false, nil)
					}
				case models.PurposeRouteFallback:
					book.NoteFallbackRouted(key, "launcher.backup/m-ok", nil)
					_, _, _ = book.AcquireFallback(key)
					_ = book.IsTripped(key)
				default:
					if i%3 == 0 {
						book.Record(key, errors.New("boom"), false, 0, false, nil)
					} else if i%7 == 0 {
						book.Record(key, context.Canceled, false, 0, false, nil)
					} else {
						book.Record(key, nil, false, 0, false, nil)
					}
				}
				if i%10 == 0 {
					clockMu.Lock()
					now = now.Add(5 * time.Minute)
					clockMu.Unlock()
					_ = book.Snapshots("")
					_ = book.RecentAlerts("")
					_ = book.PurposeSnapshot(key.Purpose, key.Provider, key.Model)
				}
			}
		}(g)
	}
	wg.Wait()
}
