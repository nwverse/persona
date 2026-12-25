package notifylog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type gatedSettingStore struct {
	*platformtest.MemStore
	onSetting func(ctx context.Context, key string) error
}

func (s *gatedSettingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.onSetting != nil {
		if err := s.onSetting(ctx, key); err != nil {
			return false, err
		}
	}
	return s.MemStore.Setting(ctx, key, out)
}

func TestWarmDeduplicatesConcurrentReadsAndRetriesAfterFailure(t *testing.T) {
	l := newTestLog(t)
	now := time.Now().UTC().Truncate(time.Second)
	baseStore := &platformtest.MemStore{}
	if err := baseStore.PutSetting(t.Context(), notificationsKey, persistedNotifications{
		Items: []assistantwire.NotificationRecord{{
			ID:         "ntf_warm_1",
			Kind:       assistantwire.NotificationKindNotifyUser,
			Source:     "notify_user",
			Title:      "Warm loaded",
			At:         now,
			SpaceKnown: true,
		}},
	}); err != nil {
		t.Fatalf("seed notifications: %v", err)
	}

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var failFirst atomic.Bool
	failFirst.Store(true)

	l.h.SetStore(&gatedSettingStore{
		MemStore: baseStore,
		onSetting: func(_ context.Context, key string) error {
			if key != notificationsKey {
				return nil
			}
			calls.Add(1)
			if failFirst.Swap(false) {
				return errors.New("transient read failure")
			}
			enterOnce.Do(func() { close(entered) })
			<-release
			return nil
		},
	})

	// First warm hits a transient read failure and leaves the log unloaded so a later call retries.
	if items, ok := l.Warm(t.Context()); ok || len(items) != 0 {
		t.Fatalf("Warm on failed read = (%+v, %v), want (nil, false)", items, ok)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("failed warm issued %d reads, want 1", got)
	}

	// One caller times out while the background read is blocked; the shared read stays active for other callers.
	shortCtx, cancelShort := context.WithCancel(t.Context())
	shortDone := make(chan bool, 1)
	go func() {
		_, ok := l.Warm(shortCtx)
		shortDone <- ok
	}()
	<-entered
	cancelShort()
	if ok := <-shortDone; ok {
		t.Fatal("canceled caller unexpectedly saw loaded view before read finished")
	}

	// Concurrent callers join the single in-flight warm read instead of triggering additional store reads.
	const waiters = 8
	var wg sync.WaitGroup
	ready := make(chan struct{}, waiters)
	results := make(chan int, waiters)
	for range waiters {
		wg.Go(func() {
			ready <- struct{}{}
			items, ok := l.Warm(t.Context())
			if !ok {
				results <- -1
				return
			}
			results <- len(items)
		})
	}
	for range waiters {
		<-ready
	}
	close(release)
	wg.Wait()
	close(results)

	for n := range results {
		if n != 1 {
			t.Fatalf("concurrent Warm returned count=%d, want 1", n)
		}
	}
	// Total store reads: 1 failed initial attempt + 1 shared successful warm read.
	if got := calls.Load(); got != 2 {
		t.Fatalf("Setting called %d times across failed + %d concurrent warms, want 2", got, waiters+1)
	}
	// Subsequent Warm calls hit the published view directly without calling the store again.
	if items, ok := l.Warm(t.Context()); !ok || len(items) != 1 || items[0].ID != "ntf_warm_1" {
		t.Fatalf("subsequent Warm = (%+v, %v), want ntf_warm_1", items, ok)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("cached Warm hit store: calls=%d, want 2", got)
	}
}

func TestClaimP0FallbackAndRecordOutcomeAtomicUnderConcurrency(t *testing.T) {
	l := newTestLog(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	l.Record(ctx, assistantwire.NotificationRecord{
		ID:             "ntf_p0_fail",
		Kind:           assistantwire.NotificationKindNotifyUser,
		Source:         "notify_user",
		Title:          "Critical outage",
		Body:           "Primary DB down",
		At:             now,
		PushID:         "push_p0_1",
		PushLevel:      assistantwire.LevelP0,
		DeliveryFailed: true,
		MachineID:      "mac",
		SessionID:      "sess-1",
	}, true)
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:             "ntf_p1_fail",
		Kind:           assistantwire.NotificationKindNotifyUser,
		Source:         "notify_user",
		Title:          "Non-P0 failure",
		At:             now,
		PushLevel:      assistantwire.LevelP1,
		DeliveryFailed: true,
		MachineID:      "mac",
		SessionID:      "sess-1",
	}, true)

	// Non-P0, unknown ID, and nil FollowupBook must not claim.
	var followups FollowupBook
	if _, _, ok, err := l.ClaimP0Fallback(ctx, "ntf_p1_fail", &followups, now); err != nil || ok {
		t.Fatalf("P1 claim = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if _, _, ok, err := l.ClaimP0Fallback(ctx, "ntf_missing", &followups, now); err != nil || ok {
		t.Fatalf("missing claim = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if _, _, ok, err := l.ClaimP0Fallback(ctx, "ntf_p0_fail", nil, now); err != nil || ok {
		t.Fatalf("nil followups claim = (ok=%v, err=%v), want (false, nil)", ok, err)
	}

	// Concurrent claims for the same failed P0 notification allow exactly one winner.
	const contenders = 12
	start := make(chan struct{})
	var wins atomic.Int32
	var claimedKey atomic.Value
	var wg sync.WaitGroup
	for range contenders {
		wg.Go(func() {
			<-start
			rec, key, ok, err := l.ClaimP0Fallback(ctx, "ntf_p0_fail", &followups, now)
			if err != nil {
				t.Errorf("ClaimP0Fallback err = %v", err)
				return
			}
			if ok {
				wins.Add(1)
				claimedKey.Store(key)
				if rec.ID != "ntf_p0_fail" || rec.PushLevel != assistantwire.LevelP0 {
					t.Errorf("claimed unexpected record: %+v", rec)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Fatalf("concurrent ClaimP0Fallback winners = %d, want 1", got)
	}
	if got, want := claimedKey.Load().(string), P0FallbackKey("ntf_p0_fail", "push_p0_1"); got != want {
		t.Fatalf("fallback key = %q, want %q", got, want)
	}

	// RecordFallbackOutcome persists the result and broadcasts NotificationsChanged after releasing the lock.
	changedBefore := l.h.changed
	l.RecordFallbackOutcome(ctx, "ntf_p0_fail", "feishu", assistantwire.PushFallbackSent, "", now.Add(time.Second))
	if l.h.changed != changedBefore+1 {
		t.Fatalf("NotificationsChanged calls = %d, want %d", l.h.changed, changedBefore+1)
	}

	// Reload from store to confirm durable persistence, and verify follow-up is now suppressed because fallback succeeded.
	l.Unload()
	got := listNotificationsForTest(t, l)["ntf_p0_fail"]
	if got.FallbackChannel != "feishu" || got.FallbackStatus != assistantwire.PushFallbackSent || got.FallbackReason != "" {
		t.Fatalf("persisted fallback = (%q, %q, %q), want (feishu, sent, empty)", got.FallbackChannel, got.FallbackStatus, got.FallbackReason)
	}
	if _, ok := l.ClaimDeliveryFollowup(ctx, "ntf_p0_fail", now.Add(2*time.Second)); ok {
		t.Fatal("ClaimDeliveryFollowup succeeded after P0 fallback already reached the owner")
	}
}

func TestClaimDeliveryFollowupPreventsDuplicatesAndRespectsEligibility(t *testing.T) {
	l := newTestLog(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	l.Record(ctx, assistantwire.NotificationRecord{
		ID:             "ntf_followup",
		Kind:           assistantwire.NotificationKindNotifyUser,
		Source:         "notify_user",
		Title:          "Needs wake",
		Body:           "Push failed",
		At:             now,
		MachineID:      "mac",
		SessionID:      "sess-wake",
		DeliveryFailed: true,
	}, true)
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:                   "ntf_suppressed",
		Kind:                 assistantwire.NotificationKindNotifyUser,
		Source:               "notify_user",
		Title:                "No loop",
		At:                   now,
		MachineID:            "mac",
		SessionID:            "sess-wake",
		DeliveryFailed:       true,
		DeliverySuppressWake: true,
	}, true)

	if _, ok := l.ClaimDeliveryFollowup(ctx, "ntf_suppressed", now); ok {
		t.Fatal("ClaimDeliveryFollowup claimed a wake-suppressed notification")
	}

	changedBefore := l.h.changed
	const contenders = 12
	start := make(chan struct{})
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range contenders {
		wg.Go(func() {
			<-start
			rec, ok := l.ClaimDeliveryFollowup(ctx, "ntf_followup", now)
			if ok {
				wins.Add(1)
				if !rec.DeliveryFollowupSent || rec.SessionID != "sess-wake" {
					t.Errorf("claimed record = %+v, want DeliveryFollowupSent=true SessionID=sess-wake", rec)
				}
			}
		})
	}
	close(start)
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("concurrent ClaimDeliveryFollowup winners = %d, want 1", got)
	}
	if l.h.changed != changedBefore+1 {
		t.Fatalf("NotificationsChanged calls = %d, want %d", l.h.changed, changedBefore+1)
	}

	// Durable mark prevents a second wake even after reload.
	l.Unload()
	if _, ok := l.ClaimDeliveryFollowup(ctx, "ntf_followup", now.Add(time.Second)); ok {
		t.Fatal("ClaimDeliveryFollowup claimed again after reload")
	}
}

func TestExternalIODuringFallbackDoesNotBlockNotificationBook(t *testing.T) {
	l := newTestLog(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	l.Record(ctx, assistantwire.NotificationRecord{
		ID:             "ntf_io_p0",
		Kind:           assistantwire.NotificationKindNotifyUser,
		Source:         "notify_user",
		Title:          "P0 alert",
		At:             now,
		PushID:         "push_io",
		PushLevel:      assistantwire.LevelP0,
		DeliveryFailed: true,
		MachineID:      "mac",
		SessionID:      "sess-io",
	}, true)

	var followups FollowupBook
	ioEntered := make(chan struct{})
	ioRelease := make(chan struct{})
	ioDone := make(chan struct{})

	go func() {
		defer close(ioDone)
		_, _, ok, err := l.ClaimP0Fallback(ctx, "ntf_io_p0", &followups, now)
		if err != nil || !ok {
			t.Errorf("ClaimP0Fallback = (ok=%v, err=%v), want (true, nil)", ok, err)
			return
		}
		// Simulate slow external Feishu DM I/O between ClaimP0Fallback and RecordFallbackOutcome.
		close(ioEntered)
		<-ioRelease
		l.RecordFallbackOutcome(ctx, "ntf_io_p0", "feishu", assistantwire.PushFallbackFailed, "feishu timeout", now.Add(time.Second))
	}()

	<-ioEntered

	// While external I/O is blocked, concurrent book writes, receipt claims, views, and HTTP reads proceed unblocked.
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:    "ntf_concurrent_write",
		Kind:  assistantwire.NotificationKindNotifyUser,
		Title: "Unblocked write",
		At:    now,
	}, false)
	if !l.ClaimOnce(ctx, "ntf_unblocked_claim") {
		t.Fatal("ClaimOnce failed while external fallback I/O was in flight")
	}
	if items, ok := l.View(); !ok || len(items) != 2 {
		t.Fatalf("View during external I/O = (%d items, ok=%v), want (2, true)", len(items), ok)
	}
	rr := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET notifications during external I/O status = %d", rr.Code)
	}

	close(ioRelease)
	<-ioDone

	// After fallback failure is recorded, the follow-up claim succeeds and includes the recorded fallback failure reason.
	wakeRec, ok := l.ClaimDeliveryFollowup(ctx, "ntf_io_p0", now.Add(2*time.Second))
	if !ok || wakeRec.FallbackStatus != assistantwire.PushFallbackFailed || wakeRec.FallbackReason != "feishu timeout" {
		t.Fatalf("ClaimDeliveryFollowup after failed fallback = (%+v, %v), want failed fallback reason preserved", wakeRec, ok)
	}
}
