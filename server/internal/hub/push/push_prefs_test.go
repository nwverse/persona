package push

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// stuckPrefsStore is a database whose prefs write hangs (a locked row) until the caller gives up.
type stuckPrefsStore struct {
	Store
	entered chan struct{}
}

func (s *stuckPrefsStore) Devices(context.Context) ([]Device, error) { return nil, nil }

func (s *stuckPrefsStore) SetDevicePrefs(ctx context.Context, _, _ string, _ json.RawMessage) error {
	close(s.entered)
	<-ctx.Done()
	return ctx.Err()
}

// A prefs write stuck in the database holds only itself: other devices' settings still read at once, and the
// write gives up after storeTimeout without touching the settings in memory.
func TestSetPrefsStuckStoreDoesNotBlockOthers(t *testing.T) {
	store := &stuckPrefsStore{entered: make(chan struct{})}
	p := newPusher(store, t.Logf)
	p.storeTimeout = 300 * time.Millisecond
	p.devices["dev-b"] = Device{DeviceID: "dev-b"}

	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- p.setPrefs("dev-a", NotifyPrefs{Input: false, Done: DoneOff}) }()
	<-store.entered

	read := make(chan NotifyPrefs, 1)
	go func() { read <- p.Prefs("dev-b") }()
	select {
	case got := <-read:
		if want := defaultPrefs(); got.Input != want.Input || got.Done != want.Done {
			t.Fatalf("dev-b prefs = %+v, want defaults", got)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("prefs for another device blocked behind a stuck prefs write")
	}

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("setPrefs err = %v, want deadline exceeded", err)
		}
		if took := time.Since(start); took < p.storeTimeout {
			t.Fatalf("setPrefs returned after %v, before the %v bound", took, p.storeTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("setPrefs did not give up after storeTimeout")
	}
	if _, ok := p.DeviceByID("dev-a"); ok {
		t.Fatal("a failed prefs write still added dev-a in memory")
	}
}

func TestDevicePrefs(t *testing.T) {
	if p := DecodePrefs(nil); !reflect.DeepEqual(p, NotifyPrefs{Input: true, Done: DoneLong, LiveActivity: true, Island: IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("default %+v", p)
	}
	if p := DecodePrefs(json.RawMessage(`{"input":false,"done":"always","live_activity":false,"lock_details":true}`)); !reflect.DeepEqual(p, NotifyPrefs{Input: false, Done: DoneAlways, LockDetails: true, Island: IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("stored %+v", p)
	}
	// Only what was stored changes; nonsense falls back.
	if p := DecodePrefs(json.RawMessage(`{"done":"sometimes"}`)); !reflect.DeepEqual(p, defaultPrefs()) {
		t.Fatalf("unknown done %+v", p)
	}
	long := time.Minute
	for _, c := range []struct {
		done string
		took time.Duration
		want bool
	}{
		{DoneOff, time.Hour, false},
		{DoneLong, 59 * time.Second, false},
		{DoneLong, time.Minute, true},
		{DoneAlways, time.Second, true},
	} {
		if got := (NotifyPrefs{Done: c.done}).wantsDone(c.took, long); got != c.want {
			t.Errorf("%s %v: %v", c.done, c.took, got)
		}
	}
}

// Registration (every launch) must not wipe what the device chose; prefs can be set before it has a token.
func TestPusherPrefsSurviveRegistration(t *testing.T) {
	p := newPusher(nil, func(string, ...any) {})
	if err := p.setPrefs("d1", NotifyPrefs{Input: false, Done: DoneOff}); err != nil {
		t.Fatal(err)
	}
	p.register(Device{DeviceID: "d1", APNSToken: "tok"})
	if got := p.Prefs("d1"); !reflect.DeepEqual(got, NotifyPrefs{Input: false, Done: DoneOff, Island: IslandPrefs{Preset: "a"}, MutedManagers: []string{}}) {
		t.Fatalf("%+v", got)
	}
	if got := p.Prefs("unknown"); !reflect.DeepEqual(got, defaultPrefs()) {
		t.Fatalf("unknown device %+v", got)
	}
}

func TestTheHubsOwnPushesAreNobodysToMute(t *testing.T) {
	if (NotifyPrefs{MutedManagers: []string{""}}).mutes("") {
		t.Fatal("the hub's own pushes are nobody's to mute")
	}
}
