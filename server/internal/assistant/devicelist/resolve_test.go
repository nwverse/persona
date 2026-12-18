package devicelist

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
)

func TestLookupPrefersInProcessAndNeverSwallowsError(t *testing.T) {
	fetchCalls := 0
	local := func(id string) (devices.Summary, bool) {
		if id == "box-1" {
			return devices.Summary{ID: "box-1", Name: "Box One", Online: true, Reachable: true}, true
		}
		return devices.Summary{}, false
	}
	fetch := func(context.Context) ([]assistantwire.Device, error) {
		fetchCalls++
		return nil, bus.ErrOffline
	}

	got, ok, err := Lookup(context.Background(), "box-1", local, fetch)
	if err != nil || !ok || got.ID != "box-1" || fetchCalls != 0 {
		t.Fatalf("in-process lookup = (%+v, ok=%v, err=%v, fetchCalls=%d)", got, ok, err, fetchCalls)
	}

	_, ok, err = Lookup(context.Background(), "box-2", local, fetch)
	if ok || !errors.Is(err, botcard.ErrDeviceInventoryUnavailable) || !errors.Is(err, bus.ErrOffline) {
		t.Fatalf("remote lookup on offline bus = (ok=%v, err=%v), want ErrDeviceInventoryUnavailable wrapping bus.ErrOffline", ok, err)
	}
}

func TestLookupLocalOfflineChecksHubAndFallsBackToLocal(t *testing.T) {
	localOffline := func(id string) (devices.Summary, bool) {
		if id == "box-1" {
			return devices.Summary{ID: "box-1", Name: "Box One Local", Online: false, Reachable: false}, true
		}
		return devices.Summary{}, false
	}

	// When the hub sees box-1 online elsewhere, Lookup returns the online hub entry instead of short-circuiting.
	got, ok, err := Lookup(context.Background(), "box-1", localOffline, func(context.Context) ([]assistantwire.Device, error) {
		return []assistantwire.Device{{ID: "box-1", Name: "Box One Hub", Online: true, Reachable: true}}, nil
	})
	if err != nil || !ok || !got.Online || got.Name != "Box One Hub" {
		t.Fatalf("hub override for local offline = (%+v, ok=%v, err=%v), want online hub entry", got, ok, err)
	}

	// When the hub fetch fails, Lookup falls back to the local summary without failing.
	got, ok, err = Lookup(context.Background(), "box-1", localOffline, func(context.Context) ([]assistantwire.Device, error) {
		return nil, bus.ErrOffline
	})
	if err != nil || !ok || got.ID != "box-1" || got.Name != "Box One Local" {
		t.Fatalf("fallback to local on fetch error = (%+v, ok=%v, err=%v), want local summary", got, ok, err)
	}

	// When hub fetch returns a partial list alongside an error and the list contains id, return the match.
	got, ok, err = Lookup(context.Background(), "box-2", nil, func(context.Context) ([]assistantwire.Device, error) {
		return []assistantwire.Device{{ID: "box-2", Online: true, Reachable: true}}, bus.ErrOffline
	})
	if err != nil || !ok || got.ID != "box-2" {
		t.Fatalf("partial list hit with err = (%+v, ok=%v, err=%v), want box-2", got, ok, err)
	}
}

func TestResolveTargetMachineControlledFallbackAndIsolation(t *testing.T) {
	inventory := map[string]assistantwire.Device{
		"box-1": {ID: "box-1", Name: "Box One", Online: false, Reachable: false},
		"box-2": {ID: "box-2", Name: "Box Two", Online: true, Reachable: true},
		"box-3": {ID: "box-3", Name: "Box Three", Online: true, Reachable: true},
	}
	lookup := func(_ context.Context, id string) (assistantwire.Device, bool, error) {
		d, ok := inventory[id]
		return d, ok, nil
	}

	// Explicit machine never drifts even when offline and fallbacks exist.
	got, err := ResolveTargetMachine(context.Background(), "box-1", "box-1", []string{"box-2", "box-3"}, true, nil, lookup)
	if err != nil || got.ID != "box-1" {
		t.Fatalf("explicit machine = (%+v, %v), want box-1", got, err)
	}

	// Explicit missing machine returns ErrNoAssistantMachine and never falls back.
	if _, err := ResolveTargetMachine(context.Background(), "box-missing", "box-1", []string{"box-2"}, true, nil, lookup); !errors.Is(err, botcard.ErrNoAssistantMachine) {
		t.Fatalf("explicit missing = %v, want ErrNoAssistantMachine", err)
	}

	// Non-sensitive space falls back in order, skipping a machine that cannot host space directories.
	got, err = ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2", "box-3"}, true,
		func(id string) bool { return id == "box-3" }, lookup)
	if err != nil || got.ID != "box-3" {
		t.Fatalf("controlled fallback = (%+v, %v), want box-3", got, err)
	}

	// Non-sensitive space with no space-capable fallback keeps primary when primary exists and no transient error occurred.
	got, err = ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2"}, true,
		func(string) bool { return false }, lookup)
	if err != nil || got.ID != "box-1" {
		t.Fatalf("fallback none eligible = (%+v, %v), want primary box-1", got, err)
	}

	// Sensitive space (allowFallback=false) stays fail-closed when primary is absent.
	if _, err := ResolveTargetMachine(context.Background(), "", "box-absent", []string{"box-2", "box-3"}, false, nil, lookup); !errors.Is(err, botcard.ErrNoAssistantMachine) {
		t.Fatalf("sensitive space fail-closed = %v, want ErrNoAssistantMachine", err)
	}

	// Transient inventory failure on primary is preserved and never turned into ErrNoAssistantMachine or fallback.
	transientLookup := func(_ context.Context, id string) (assistantwire.Device, bool, error) {
		return assistantwire.Device{}, false, botcard.ErrDeviceInventoryUnavailable
	}
	if _, err := ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2"}, true, nil, transientLookup); !errors.Is(err, botcard.ErrDeviceInventoryUnavailable) {
		t.Fatalf("transient lookup = %v, want ErrDeviceInventoryUnavailable", err)
	}

	// When primary is offline and fallback lookup hits a transient error with no eligible backup,
	// return the transient error so callers can retry rather than silently returning the offline primary.
	fallbackTransient := func(_ context.Context, id string) (assistantwire.Device, bool, error) {
		if id == "box-1" {
			return assistantwire.Device{ID: "box-1", Online: false, Reachable: false}, true, nil
		}
		return assistantwire.Device{}, false, botcard.ErrDeviceInventoryUnavailable
	}
	if _, err := ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2"}, true, nil, fallbackTransient); !errors.Is(err, botcard.ErrDeviceInventoryUnavailable) {
		t.Fatalf("offline primary + transient fallback = %v, want ErrDeviceInventoryUnavailable", err)
	}
}
