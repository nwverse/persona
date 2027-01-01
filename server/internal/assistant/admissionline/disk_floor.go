package admissionline

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineResourceReader reads one retained machine and its latest resource sample.
type MachineResourceReader interface {
	MachineResources(machineID string) (*proto.Machine, *proto.MetricSample, *bool)
}

// FreshMachineSample returns the retained machine and fresh sample shared by placement and final admission.
// Freshness is checked against wall-clock time so schedule-clock overrides still reject stale samples.
func FreshMachineSample(devs MachineResourceReader, machineID string, maxAge time.Duration) (*proto.Machine, *proto.MetricSample, *i18n.Message) {
	if devs == nil {
		return nil, nil, nil
	}
	m, sample, _ := devs.MachineResources(machineID)
	if m == nil {
		return nil, nil, nil
	}
	if sample == nil {
		return m, nil, Message("assistant-tasks.admission_no_metrics")
	}
	if obs := sample.ObservedAt(); obs.IsZero() || time.Since(obs) > maxAge {
		return m, nil, Message("assistant-tasks.admission_stale")
	}
	return m, sample, nil
}

// MachineDiskFloorChecker builds a read-only disk-floor checker for automatic execution-pool machine selection.
// Final admission still rechecks the live sample under its lock before claiming a slot.
func MachineDiskFloorChecker(cfg assistantwire.AdmissionSettings, hub string, now time.Time, loc *time.Location,
	maxAge time.Duration, devs MachineResourceReader) func(string) *i18n.Message {
	if devs == nil || !AdmissionEnabled(cfg) {
		return nil
	}
	return func(machine string) *i18n.Message {
		m, sample, _ := FreshMachineSample(devs, machine, maxAge)
		if m == nil {
			return nil
		}
		eff := EffectiveLimits(cfg, machine, machineOS(m), machine == hub, machineTimezone(m), now, loc)
		var disks []proto.DiskSpace
		if sample != nil {
			disks = sample.Disks
		}
		if key, args := FreeDisk(disks, eff.Limits().MinFreeDisk()); key != "" {
			return Message(key, args)
		}
		return nil
	}
}

func machineOS(m *proto.Machine) string {
	if m.System != nil && strings.TrimSpace(m.System.OS) != "" {
		return strings.ToLower(strings.TrimSpace(m.System.OS))
	}
	return strings.ToLower(strings.TrimSpace(m.OS))
}

func machineTimezone(m *proto.Machine) string {
	if m.System != nil {
		return m.System.Timezone
	}
	return ""
}
