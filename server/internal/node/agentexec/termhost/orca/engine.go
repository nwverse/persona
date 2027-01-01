package orca

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Engine probe cadence and single-probe timeout.
const (
	EngineEvery = 10 * time.Second
	EngineWait  = 5 * time.Second
)

// EngineReport remembers the engine list last reported to the hub (node.info) and computes deltas as individual engine
// rows change while connected. Its fields stay unexported; callers update and read it through its methods.
type EngineReport struct {
	mu        sync.Mutex
	list      []proto.Engine
	pollEvery time.Duration
	extraKick chan struct{}
}

// Said records list as what the hub was last told (node.info) and returns list.
func (r *EngineReport) Said(list []proto.Engine) []proto.Engine {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = slices.Clone(list)
	return list
}

// Found returns the engine list last told to the hub (nil before node.info).
func (r *EngineReport) Found() []proto.Engine {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

// Replace updates rows by ID and returns the updated engine list when at least one row changed; returns nil when
// nothing changed or before Said recorded an initial list.
func (r *EngineReport) Replace(rows ...proto.Engine) []proto.Engine {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for _, e := range rows {
		i := slices.IndexFunc(r.list, func(x proto.Engine) bool { return x.ID == e.ID })
		if i >= 0 && r.list[i] != e {
			r.list[i] = e
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return slices.Clone(r.list)
}

// PollInterval returns the Orca engine probe interval (EngineEvery when unset).
func (r *EngineReport) PollInterval() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pollEvery > 0 {
		return r.pollEvery
	}
	return EngineEvery
}

// SetPollInterval overrides the probe interval (for tests; non-positive restores EngineEvery).
func (r *EngineReport) SetPollInterval(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pollEvery = d
}
