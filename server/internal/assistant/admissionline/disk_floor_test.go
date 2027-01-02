package admissionline

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type stubResourceReader struct {
	machines map[string]*proto.Machine
	samples  map[string]*proto.MetricSample
}

func (s *stubResourceReader) MachineResources(id string) (*proto.Machine, *proto.MetricSample, *bool) {
	return s.machines[id], s.samples[id], nil
}

func TestFreshMachineSample(t *testing.T) {
	t.Parallel()
	if m, s, why := FreshMachineSample(nil, "m1", 30*time.Second); m != nil || s != nil || why != nil {
		t.Fatalf("nil reader = (%v, %v, %v), want all nil", m, s, why)
	}
	devs := &stubResourceReader{
		machines: map[string]*proto.Machine{"m1": {ID: "m1"}},
		samples:  map[string]*proto.MetricSample{},
	}
	if m, s, why := FreshMachineSample(devs, "unknown", 30*time.Second); m != nil || s != nil || why != nil {
		t.Fatalf("unknown machine = (%v, %v, %v), want all nil", m, s, why)
	}
	if m, s, why := FreshMachineSample(devs, "m1", 30*time.Second); m == nil || s != nil || why == nil || why.Key != "assistant-tasks.admission_no_metrics" {
		t.Fatalf("missing sample = (%v, %v, %v), want no_metrics", m, s, why)
	}
	devs.samples["m1"] = &proto.MetricSample{T: 0}
	if m, s, why := FreshMachineSample(devs, "m1", 30*time.Second); m == nil || s != nil || why == nil || why.Key != "assistant-tasks.admission_stale" {
		t.Fatalf("zero timestamp = (%v, %v, %v), want stale", m, s, why)
	}
	devs.samples["m1"] = &proto.MetricSample{T: time.Now().Add(-time.Minute).Unix()}
	if m, s, why := FreshMachineSample(devs, "m1", 30*time.Second); m == nil || s != nil || why == nil || why.Key != "assistant-tasks.admission_stale" {
		t.Fatalf("stale sample = (%v, %v, %v), want stale", m, s, why)
	}
	devs.samples["m1"] = &proto.MetricSample{T: time.Now().Unix()}
	if m, s, why := FreshMachineSample(devs, "m1", 30*time.Second); m == nil || s == nil || why != nil {
		t.Fatalf("fresh sample = (%v, %v, %v), want fresh", m, s, why)
	}
}

func TestMachineDiskFloorChecker(t *testing.T) {
	t.Parallel()
	int64Ptr := func(v int64) *int64 { return &v }
	boolPtr := func(v bool) *bool { return &v }

	freshSample := func(free int64) *proto.MetricSample {
		return &proto.MetricSample{
			T:     time.Now().Unix(),
			Disks: []proto.DiskSpace{{Mount: "/", Total: 100, Free: 80}, {Mount: "/data", Total: 100, Free: free}},
		}
	}
	devs := &stubResourceReader{
		machines: map[string]*proto.Machine{
			"m1": {ID: "m1", OS: "windows", System: &proto.System{OS: "Linux", Timezone: "Asia/Tokyo"}},
			"m2": {ID: "m2", OS: "linux"},
		},
		samples: map[string]*proto.MetricSample{
			"m1": freshSample(9),
			"m2": freshSample(10),
		},
	}

	if fn := MachineDiskFloorChecker(assistantwire.AdmissionSettings{MinFreeDiskBytes: int64Ptr(10)}, "hub", time.Now(), time.UTC, 30*time.Second, nil); fn != nil {
		t.Fatal("nil devs should return nil checker")
	}
	if fn := MachineDiskFloorChecker(assistantwire.AdmissionSettings{Enabled: boolPtr(false), MinFreeDiskBytes: int64Ptr(10)}, "hub", time.Now(), time.UTC, 30*time.Second, devs); fn != nil {
		t.Fatal("disabled admission should return nil checker")
	}

	// Floor=10: m1 (9) refused with FreeDiskKey, m2 (10) passes, unknown machine returns nil.
	check := MachineDiskFloorChecker(assistantwire.AdmissionSettings{MinFreeDiskBytes: int64Ptr(10)}, "hub", time.Now(), time.UTC, 30*time.Second, devs)
	if why := check("m1"); why == nil || why.Key != FreeDiskKey || why.Args["mount"] != "/data" {
		t.Fatalf("m1 below floor = %v, want FreeDiskKey on /data", why)
	}
	if why := check("m2"); why != nil {
		t.Fatalf("m2 at floor = %v, want nil", why)
	}
	if why := check("unmanaged"); why != nil {
		t.Fatalf("unmanaged machine = %v, want nil", why)
	}

	// Machine static exemption (0) passes even with missing/stale sample, while active node-local window overrides it.
	// m1 has System.Timezone Asia/Tokyo (+09:00): 03:00 UTC is 12:00 JST (inside 11:00-13:00), 05:00 UTC is 14:00 JST (outside).
	winCfg := assistantwire.AdmissionSettings{
		Timezone: "UTC",
		Machines: map[string]assistantwire.MachineAdmission{
			"m1": {
				MinFreeDiskBytes: int64Ptr(0),
				Windows: []assistantwire.AdmissionWindow{{
					Start:            "11:00",
					End:              "13:00",
					MinFreeDiskBytes: int64Ptr(10),
				}},
			},
		},
	}
	inWindow := MachineDiskFloorChecker(winCfg, "hub", time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC), time.UTC, 30*time.Second, devs)
	if why := inWindow("m1"); why == nil || why.Key != FreeDiskKey {
		t.Fatalf("active machine window override = %v, want FreeDiskKey", why)
	}
	outWindow := MachineDiskFloorChecker(winCfg, "hub", time.Date(2026, 1, 5, 5, 0, 0, 0, time.UTC), time.UTC, 30*time.Second, devs)
	if why := outWindow("m1"); why != nil {
		t.Fatalf("outside machine window = %v, want nil", why)
	}

	// Missing writable disk list or stale sample returns FreeDiskUnknownKey when floor > 0, but passes when exempt.
	devs.samples["m1"] = &proto.MetricSample{T: time.Now().Unix(), DiskTotal: 100}
	if why := inWindow("m1"); why == nil || why.Key != FreeDiskUnknownKey {
		t.Fatalf("missing disks under active floor = %v, want FreeDiskUnknownKey", why)
	}
	if why := outWindow("m1"); why != nil {
		t.Fatalf("missing disks under exemption = %v, want nil", why)
	}
	devs.samples["m1"] = &proto.MetricSample{T: time.Now().Add(-time.Hour).Unix(), Disks: freshSample(50).Disks}
	if why := inWindow("m1"); why == nil || why.Key != FreeDiskUnknownKey {
		t.Fatalf("stale sample under active floor = %v, want FreeDiskUnknownKey", why)
	}
	devs.samples["m1"] = nil
	if why := inWindow("m1"); why == nil || why.Key != FreeDiskUnknownKey {
		t.Fatalf("nil sample under active floor = %v, want FreeDiskUnknownKey", why)
	}
	if why := outWindow("m1"); why != nil {
		t.Fatalf("nil sample under exemption = %v, want nil", why)
	}
}


func TestMachineDiskFloorCheckerProperty(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	boolPtr := func(v bool) *bool { return &v }
	now := time.Now().UTC()
	freshMax := 30 * time.Second
	rapid.Check(t, func(rt *rapid.T) {
		enabled := rapid.Bool().Draw(rt, "enabled")
		globalFloor := rapid.Int64Range(0, 100).Draw(rt, "global_floor")
		hasOverride := rapid.Bool().Draw(rt, "has_machine_override")
		overrideFloor := rapid.Int64Range(0, 100).Draw(rt, "machine_override_floor")
		managed := rapid.Bool().Draw(rt, "managed")
		sampleKind := rapid.IntRange(0, 2).Draw(rt, "sample_kind") // 0=nil, 1=stale, 2=fresh

		cfg := assistantwire.AdmissionSettings{
			Enabled: boolPtr(enabled),
		}
		if globalFloor > 0 {
			cfg.MinFreeDiskBytes = int64Ptr(globalFloor)
		}
		if hasOverride {
			cfg.Machines = map[string]assistantwire.MachineAdmission{
				"m1": {MinFreeDiskBytes: int64Ptr(overrideFloor)},
			}
		}

		devs := &stubResourceReader{
			machines: map[string]*proto.Machine{},
			samples:  map[string]*proto.MetricSample{},
		}
		if managed {
			devs.machines["m1"] = &proto.Machine{ID: "m1", System: &proto.System{OS: "linux"}}
		}
		hasWritable := false
		minWritableFree := int64(1<<62 - 1)
		if sampleKind > 0 {
			ts := now.Unix()
			if sampleKind == 1 {
				ts = now.Add(-time.Hour).Unix()
			}
			nDisks := rapid.IntRange(0, 3).Draw(rt, "num_disks")
			var disks []proto.DiskSpace
			for i := 0; i < nDisks; i++ {
				valid := rapid.Bool().Draw(rt, "valid_disk")
				free := rapid.Int64Range(0, 120).Draw(rt, "free")
				total := int64(0)
				if valid {
					total = free + rapid.Int64Range(1, 100).Draw(rt, "used")
				}
				disks = append(disks, proto.DiskSpace{
					Mount: "/" + string(rune(97+i)),
					Total: total,
					Free:  free,
				})
				if valid && total > 0 {
					hasWritable = true
					if free < minWritableFree {
						minWritableFree = free
					}
				}
			}
			devs.samples["m1"] = &proto.MetricSample{T: ts, Disks: disks}
		}

		checker := MachineDiskFloorChecker(cfg, "hub", now, time.UTC, freshMax, devs)
		if !enabled {
			if checker != nil {
				rt.Fatal("disabled admission must return nil checker")
			}
			return
		}
		if checker == nil {
			rt.Fatal("enabled admission with non-nil reader must return checker")
		}

		got := checker("m1")
		effFloor := globalFloor
		if hasOverride {
			effFloor = overrideFloor
		}
		if !managed || effFloor <= 0 {
			if got != nil {
				rt.Fatalf("managed=%v effFloor=%d got refusal %v, want nil", managed, effFloor, got)
			}
			return
		}
		if sampleKind != 2 || !hasWritable {
			if got == nil || got.Key != FreeDiskUnknownKey {
				rt.Fatalf("sampleKind=%d hasWritable=%v effFloor=%d got %v, want FreeDiskUnknownKey", sampleKind, hasWritable, effFloor, got)
			}
			return
		}
		if minWritableFree < effFloor {
			if got == nil || got.Key != FreeDiskKey {
				rt.Fatalf("minWritableFree=%d < effFloor=%d got %v, want FreeDiskKey", minWritableFree, effFloor, got)
			}
			return
		}
		if got != nil {
			rt.Fatalf("minWritableFree=%d >= effFloor=%d got %v, want nil", minWritableFree, effFloor, got)
		}
	})
}
