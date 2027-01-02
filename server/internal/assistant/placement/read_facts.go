package placement

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SampleFresh matches devices.metricsFresh (3 samples): an older sample means the node stopped reporting.
const SampleFresh = 30 * time.Second

// ReadResourceFacts are the facts the lines of computer m go by, from its latest sample at now, or why there are none: a
// start is not let through on a reading that is missing, old or makes no sense.
func ReadResourceFacts(m *proto.Machine, sample *proto.MetricSample, now time.Time) (loadadmit.ResourceFacts, *i18n.Message) {
	if sample == nil {
		return loadadmit.ResourceFacts{}, admissionline.Message("assistant-tasks.admission_no_metrics")
	}
	if obs := sample.ObservedAt(); obs.IsZero() || now.Sub(obs) > SampleFresh {
		return loadadmit.ResourceFacts{}, admissionline.Message("assistant-tasks.admission_stale")
	}
	cores := 0
	if m.System != nil {
		cores = m.System.Cores
	}
	diskFree, diskTotal, diskMount := EffectiveDiskFree(sample.Disks, sample.DiskUsed, sample.DiskTotal)
	facts, reason := loadadmit.AssembleResourceFacts(PlatformOS(m), cores, sample, diskFree, diskTotal, diskMount)
	if reason != "" {
		return loadadmit.ResourceFacts{}, admissionline.Message("assistant-tasks.admission_" + reason)
	}
	return facts, nil
}
