package taskcaps

import (
	"slices"
	"testing"
	"time"
)

func TestModuleFeaturesHelpers(t *testing.T) {
	for _, flag := range []string{"modules", "module.recording", "module.health", "module."} {
		if !IsModuleFeature(flag) {
			t.Errorf("IsModuleFeature(%q) = false, want true", flag)
		}
	}
	for _, flag := range []string{"", "module", "modules.extra", "extensions", "recording_day"} {
		if IsModuleFeature(flag) {
			t.Errorf("IsModuleFeature(%q) = true, want false", flag)
		}
	}

	if got := ModuleFeatures([]string{"module.recording", "extensions"}); got != nil {
		t.Fatalf("ModuleFeatures without marker = %v, want nil", got)
	}
	got := ModuleFeatures([]string{"extensions", "modules", "module.recording", "module.recording", "module.voice"})
	if !slices.Equal(got, []string{"modules", "module.recording", "module.voice"}) {
		t.Fatalf("ModuleFeatures = %v", got)
	}

	replaced := ReplaceModuleFeatures(
		[]string{"example_feature", "modules", "module.recording"},
		[]string{"modules", "module.voice", "module.voice", "foreign_flag"},
	)
	if !slices.Equal(replaced, []string{"example_feature", "modules", "module.voice"}) {
		t.Fatalf("ReplaceModuleFeatures = %v", replaced)
	}

	merged := AppendUnique([]string{"a", "modules"}, []string{"modules", "module.recording", "a"})
	if !slices.Equal(merged, []string{"a", "modules", "module.recording"}) {
		t.Fatalf("AppendUnique = %v", merged)
	}

	type prov struct {
		id string
		on bool
	}
	provs := []prov{{id: "volc", on: true}, {id: "voice", on: false}, {id: "unlisted", on: true}}
	applied := ApplyModuleProviders(
		[]string{"modules", "module.voice", "module.recording"},
		len(provs),
		func(i int) (string, bool) { return provs[i].id, provs[i].on },
		func(id string) bool { return id == "volc" || id == "voice" },
	)
	if !slices.Equal(applied, []string{"modules", "module.recording", "module.volc"}) {
		t.Fatalf("ApplyModuleProviders = %v", applied)
	}
}

func TestModuleHoldTransientAndBoundarySemantics(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	now := t0
	var hold ModuleHold
	hold.SetClock(func() time.Time { return now })

	// Cold start: never connected manager has no held module flags.
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("cold start Active = %v, want nil", got)
	}

	// Empty manager id is ignored.
	hold.Hold("", []string{"modules", "module.recording"})
	if got := hold.Active(""); got != nil {
		t.Fatalf("empty id Active = %v, want nil", got)
	}

	// Disconnect after publishing modules + module.recording holds only module flags within the grace window.
	hold.Hold("assistant", []string{"example_non_module", "modules", "module.recording", "module.health"})
	wantOn := []string{"modules", "module.recording", "module.health"}
	if got := hold.Active("assistant"); !slices.Equal(got, wantOn) {
		t.Fatalf("immediately after disconnect: got %v, want %v", got, wantOn)
	}
	// Caller mutation of returned slice must not corrupt retained state.
	mutated := hold.Active("assistant")
	mutated[0] = "tampered"
	if got := hold.Active("assistant"); !slices.Equal(got, wantOn) {
		t.Fatalf("after caller slice mutation: got %v, want %v", got, wantOn)
	}

	// Still active just before the grace window expires.
	now = t0.Add(DefaultModuleHoldWindow - time.Nanosecond)
	if got := hold.Active("assistant"); !slices.Equal(got, wantOn) {
		t.Fatalf("within grace window: got %v, want %v", got, wantOn)
	}

	// Exact expiration boundary and beyond (long disconnect) fail closed.
	now = t0.Add(DefaultModuleHoldWindow)
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("at exact expiry boundary: got %v, want nil", got)
	}
	now = t0.Add(DefaultModuleHoldWindow + time.Minute)
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("after long disconnect: got %v, want nil", got)
	}

	// Negative elapsed time (clock regression) fails closed.
	now = t0
	hold.Hold("assistant", []string{"modules", "module.recording"})
	now = t0.Add(-time.Second)
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("before disconnect timestamp: got %v, want nil", got)
	}

	// Explicitly disabled module (modules without module.recording) is preserved as disabled.
	now = t0
	hold.Hold("assistant", []string{"modules", "module.voice"})
	if got := hold.Active("assistant"); !slices.Equal(got, []string{"modules", "module.voice"}) {
		t.Fatalf("disabled recording hold = %v, want [modules module.voice]", got)
	}

	// Legacy or non-publishing manager (no modules marker) clears any prior hold.
	hold.Hold("assistant", []string{"legacy_feature"})
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("after legacy disconnect: got %v, want nil", got)
	}

	// Per-manager isolation, pruning expired entries, custom window, and Clear on reconnect.
	hold.SetWindow(30 * time.Second)
	hold.Hold("assistant", []string{"modules", "module.recording"})
	if got := hold.Active("other"); got != nil {
		t.Fatalf("other manager leaked assistant hold: %v", got)
	}
	now = t0.Add(31 * time.Second)
	hold.Hold("other", []string{"modules", "module.voice"})
	if got := hold.Active("assistant"); got != nil {
		t.Fatalf("expired assistant hold still active: %v", got)
	}
	if got := hold.Active("other"); !slices.Equal(got, []string{"modules", "module.voice"}) {
		t.Fatalf("other manager hold = %v", got)
	}
	hold.Clear("other")
	if got := hold.Active("other"); got != nil {
		t.Fatalf("after Clear: got %v, want nil", got)
	}
}
