package sysmon

import (
	"time"

	"github.com/nwverse/persona/server/internal/extsignal"
	"github.com/nwverse/persona/server/internal/proto"
)

// externalCollector appends the optional node-local admission signals to the regular 10-second sample. All file I/O
// stays on the node; an absent or invalid configuration leaves the field nil for Hub fail-open compatibility.
type externalCollector struct {
	Collector
}

func (c *externalCollector) Sample(now time.Time) proto.MetricSample {
	s := c.Collector.Sample(now)
	s.External = extsignal.SampleFromEnvironment(now)
	return s
}

func withExternalSignals(c Collector) Collector { return &externalCollector{Collector: c} }
