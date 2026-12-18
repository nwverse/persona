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

	// Non-sensitive space with no space-capable fallback keeps primary when primary exists.
	got, err = ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2"}, true,
		func(string) bool { return false }, lookup)
	if err != nil || got.ID != "box-1" {
		t.Fatalf("fallback none eligible = (%+v, %v), want primary box-1", got, err)
	}

	// Sensitive space (allowFallback=false) stays fail-closed when primary is absent.
	if _, err := ResolveTargetMachine(context.Background(), "", "box-absent", []string{"box-2", "box-3"}, false, nil, lookup); !errors.Is(err, botcard.ErrNoAssistantMachine) {
		t.Fatalf("sensitive space fail-closed = %v, want ErrNoAssistantMachine", err)
	}

	// Transient inventory failure is preserved and never turned into ErrNoAssistantMachine or fallback.
	transientLookup := func(_ context.Context, id string) (assistantwire.Device, bool, error) {
		return assistantwire.Device{}, false, botcard.ErrDeviceInventoryUnavailable
	}
	if _, err := ResolveTargetMachine(context.Background(), "", "box-1", []string{"box-2"}, true, nil, transientLookup); !errors.Is(err, botcard.ErrDeviceInventoryUnavailable) {
		t.Fatalf("transient lookup = %v, want ErrDeviceInventoryUnavailable", err)
	}
}
