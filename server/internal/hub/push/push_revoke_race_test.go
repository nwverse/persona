package push

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// SignedOut for an old credential must not delete a device registration that has already been
// re-registered under a newer credential for the same device_id.
func TestSignedOutDoesNotClobberNewerCredentialForSameDeviceID(t *testing.T) {
	for range 8 {
		h, store := newPushRevokeTestHub(t)
		if err := h.push.register(Device{
			DeviceID: "phone-1", Name: "Old", Kind: "phone",
			APNSToken: "tok-old", Credential: "cred_old", CredentialID: "cred_old",
		}); err != nil {
			t.Fatal(err)
		}
		upsertEntered := make(chan struct{})
		releaseUpsert := make(chan struct{})
		var enterOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(releaseUpsert) }) }

		store.mu.Lock()
		store.onUpsert = func(d db.Device) error {
			if d.Credential == "cred_new" {
				enterOnce.Do(func() { close(upsertEntered) })
				<-releaseUpsert
			}
			return nil
		}
		store.mu.Unlock()

		regDone := make(chan error, 1)
		go func() {
			regDone <- h.push.register(Device{
				DeviceID: "phone-1", Name: "New", Kind: "phone",
				APNSToken: "tok-new", Credential: "cred_new", CredentialID: "cred_new",
			})
		}()

		select {
		case <-upsertEntered:
		case <-time.After(3 * time.Second):
			unblock()
			t.Fatal("new registration did not enter UpsertDevice")
		}

		// Start SignedOut("cred_old") while cred_new holds saveMu (before cred_new updates p.devices).
		signedOutStarted := make(chan struct{})
		signedOutDone := make(chan struct{})
		go func() {
			defer close(signedOutDone)
			close(signedOutStarted)
			h.push.SignedOut("cred_old")
		}()

		<-signedOutStarted
		for range 32 {
			runtime.Gosched()
		}
		unblock()

		if err := <-regDone; err != nil {
			t.Fatalf("new registration failed: %v", err)
		}
		select {
		case <-signedOutDone:
		case <-time.After(3 * time.Second):
			t.Fatal("signedOut did not complete")
		}

		got, ok := h.push.DeviceByID("phone-1")
		if !ok {
			t.Fatal("signedOut(cred_old) clobbered cred_new's registration in h.push.devices")
		}
		if got.Credential != "cred_new" || got.APNSToken != "tok-new" {
			t.Fatalf("unexpected device after signedOut(cred_old): %+v", got)
		}
		stored, ok := storeHasDevice(t, store, "phone-1")
		if !ok || stored.Credential != "cred_new" {
			t.Fatalf("signedOut(cred_old) clobbered cred_new in store: ok=%v stored=%+v", ok, stored)
		}
	}
}

// HUB-NOTIFYWS-REGISTRATION-FENCE (#9613). Re-pair the same installation,
// then sign out stale credentials in different orders.
func TestHubNotifyWSHistoryRegistrationFence(t *testing.T) {
	h, _ := newPushRevokeTestHub(t)
	for i := range 8 {
		old, next := fmt.Sprint("credential-", i), fmt.Sprint("credential-", i+1)
		d := Device{DeviceID: "phone", APNSToken: "fixture", Credential: old, CredentialID: old, Kind: "phone"}
		if err := h.push.register(d); err != nil {
			t.Fatal(err)
		}
		d.Credential, d.CredentialID = next, next
		if err := h.push.register(d); err != nil {
			t.Fatal(err)
		}
		h.push.SignedOut(old)
		got, ok := h.push.DeviceByID("phone")
		if !ok || got.CredentialID != next {
			t.Fatalf("retiring %s removed %s", old, next)
		}
	}
}
