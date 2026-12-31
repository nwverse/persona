package push

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Deferred APNs/relay dead-token forgets must not delete a device that was
// revoked and re-registered under a new credential, even when the physical
// phone presents the exact same APNs token and relay URL under a frozen clock.
func TestPushDeferredForgetDoesNotClobberRevokedAndReregisteredSameToken(t *testing.T) {
	for _, mode := range []string{"revoke-before-resume", "revoke-after-resume-pop"} {
		t.Run(mode, func(t *testing.T) {
			h := newDesk(t)
			rows := &deviceRows{rows: map[string]db.Device{}}
			h.push.store = rows
			fixed := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
			h.push.now = func() time.Time { return fixed }

			old := Device{
				DeviceID: "phone-1", Name: "Phone", Kind: "iphone",
				Credential: "cred-old", CredentialID: "cred-old",
				APNSToken: "reused-tok", RelayURL: "https://relay.example.com",
				RelayGrant: "grant-old", PushKey: "pk-same", Topic: "app.example", APNSEnv: "production",
			}
			if err := h.push.register(old); err != nil {
				t.Fatal(err)
			}
			old, _ = h.push.DeviceByID("phone-1")
			if err := h.quiesce.pause(context.Background()); err != nil {
				t.Fatal(err)
			}
			h.push.forgetIfCurrent(old)

			newer := old
			newer.Credential, newer.CredentialID, newer.RelayGrant = "cred-new", "cred-new", "grant-new"
			h.quiesce.resume()
			if mode == "revoke-before-resume" {
				h.push.SignedOut("cred-old")
				if err := h.push.register(newer); err != nil {
					t.Fatal(err)
				}
				h.push.ResumeWrites()
			} else {
				h.push.saveMu.Lock()
				h.push.ResumeWrites()
				h.push.saveMu.Unlock()
				h.push.SignedOut("cred-old")
				if err := h.push.register(newer); err != nil {
					t.Fatal(err)
				}
			}
			h.push.saveMu.Lock()
			h.push.saveMu.Unlock()

			got, ok := h.push.DeviceByID("phone-1")
			if !ok || got.Credential != "cred-new" || got.RelayGrant != "grant-new" {
				t.Fatalf("device after replay = %+v (ok=%v), want cred-new", got, ok)
			}
			if persisted, ok, _ := rows.row("phone-1"); !ok || persisted.Credential != "cred-new" {
				t.Fatalf("persisted device = %+v (ok=%v), want cred-new", persisted, ok)
			}
		})
	}
}

// The maintenance loop and the held-push writer stop at a snapshot pause and finish after it.
func TestPushMaintenanceAndHeldPushesWaitOutAPause(t *testing.T) {
	prev := pushDeviceMaintenance
	pushDeviceMaintenance = 10 * time.Millisecond
	defer func() { pushDeviceMaintenance = prev }()

	store := &countingStore{gradingStore: newGradingStore()}
	h := deskOf(newPusher(store, t.Logf))
	store.reconciles.Store(0) // the one at startup
	store.heldWrites.Store(0)
	ctx, cancel := context.WithCancel(context.Background())
	looped := make(chan struct{})
	defer func() { cancel(); <-looped }()
	if err := h.quiesce.pause(ctx); err != nil {
		t.Fatal(err)
	}
	go func() { defer close(looped); h.push.MaintenanceLoop(ctx) }()
	h.push.recordIntercept(HeldPush{At: time.Now(), Title: "held"})
	// Each pass of the loop tries reconcileDevices first, whose refusal marks maintenance deferred; the held-push
	// writer stops when its write is refused.
	waitUntil(t, "push maintenance and the held-push writer deferred while paused", func() bool {
		h.push.mu.Lock()
		deferred := h.push.maintenanceDeferred
		h.push.mu.Unlock()
		h.push.gradingMu.Lock()
		defer h.push.gradingMu.Unlock()
		return deferred && !h.push.gradingWriting
	})
	if n := store.reconciles.Load(); n != 0 {
		t.Fatalf("ReconcilePushDevices ran %d times while paused", n)
	}
	if store.heldWrites.Load() != 0 {
		t.Fatal("saveIntercepts wrote while paused")
	}
	h.quiesce.resume()
	h.push.ResumeWrites()
	waitUntil(t, "deferred push maintenance and held pushes ran after resume", func() bool {
		return store.reconciles.Load() >= 1 && store.heldWrites.Load() >= 1
	})
}

type countingStore struct {
	*gradingStore
	reconciles, heldWrites atomic.Int32
}

func (s *countingStore) ReconcilePushDevices(context.Context, time.Time, time.Duration) ([]db.PushDeviceRetirement, error) {
	s.reconciles.Add(1)
	return nil, nil
}

func (s *countingStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == heldPushesSettingKey {
		s.heldWrites.Add(1)
	}
	return s.gradingStore.PutSetting(ctx, key, v)
}
