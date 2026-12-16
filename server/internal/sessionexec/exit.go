package sessionexec

import (
	"context"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// Runner supplies the two adapter operations needed at exit. A successful
// detach relinquishes the old reader, even if encoding subsequently fails.
type Runner struct {
	Session string
	Conv    sessionhost.ConvID
	Runtime string
	Detach  func() (uint64, bool)
	Encode  func(uint64) ([]byte, error)
}

type CompanionSnapshot func(map[sessionhost.ConvID]sessionhost.Hosted) ([]sessionhost.Hosted, []string)

// ExitHost decorates the stdio host for one Coordinator.Run. The coordinator
// lists and detaches serially, then publishes its snapshot at Spawn. Results
// are read only after that signal or Run's return. Rollback lists the base host.
type ExitHost struct {
	sessionhost.Host
	Runners    []Runner
	Inputs     *handover.InSeqTracker
	Companions func() CompanionSnapshot
	Logf       func(string, ...any)

	cursors  map[sessionhost.ConvID]sessionhost.Cursor
	detached map[sessionhost.ConvID]string
	release  []string
}

func (h *ExitHost) List(ctx context.Context) ([]sessionhost.Hosted, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.cursors != nil {
		return h.Host.List(ctx)
	}
	h.cursors = map[sessionhost.ConvID]sessionhost.Cursor{}
	h.detached = map[sessionhost.ConvID]string{}
	companions := h.Companions()
	// Each reader can take the entire drain window.
	type result struct {
		cursor uint64
		ok     bool
	}
	results := make([]result, len(h.Runners))
	var wg sync.WaitGroup
	for i, r := range h.Runners {
		wg.Go(func() { results[i].cursor, results[i].ok = r.Detach() })
	}
	wg.Wait()
	listed, err := h.Host.List(ctx)
	if err != nil {
		h.Logf("runner handover: list the runners: %v", err)
	}
	disk := make(map[sessionhost.ConvID]sessionhost.Hosted, len(listed))
	for _, e := range listed {
		disk[e.Conv] = e
	}
	var entries []sessionhost.Hosted
	for i, r := range h.Runners {
		x := results[i]
		if !x.ok {
			continue
		}
		h.detached[r.Conv] = r.Session
		e, ok := disk[r.Conv]
		if !ok {
			h.Logf("runner %s missing from inventory after detach", r.Conv)
			continue
		}
		blob, err := r.Encode(x.cursor)
		if err != nil {
			h.Logf("runner %s: encode handover: %v", r.Conv, err)
			continue
		}
		e.Runtime, e.AdapterBlob = r.Runtime, blob
		e.OutSeq, e.InSeq = x.cursor, h.Inputs.Written(r.Conv)
		h.cursors[e.Conv] = e.Cursor()
		entries = append(entries, e)
	}
	extra, release := companions(disk)
	for _, e := range extra {
		h.cursors[e.Conv] = e.Cursor()
	}
	h.release = release
	return append(entries, extra...), nil
}

func (h *ExitHost) Detach(ref sessionhost.Ref) (sessionhost.Cursor, error) {
	c, ok := h.cursors[ref.Conv]
	if !ok {
		return sessionhost.Cursor{}, fmt.Errorf("runner %s was not handed off", ref.Conv)
	}
	return c, nil
}

// Result partitions ownership. Only an entry in a written snapshot belongs
// to the next image. Detached runners outside it require explicit reclaim.
// The caller still owns all processes whose readers did not detach.
func (h *ExitHost) Result(written bool, outcomes map[string]string) []string {
	release := h.release
	for conv, id := range h.detached {
		if _, ok := h.cursors[conv]; written && ok {
			outcomes[id] = "handed_over"
		} else {
			release = append(release, string(conv))
		}
	}
	if !written {
		for conv := range h.cursors {
			if _, ok := h.detached[conv]; !ok {
				release = append(release, string(conv))
			}
		}
	}
	return release
}

// A replaced process must not reacquire a runner during rollback.
func (h *ExitHost) Attach(ctx context.Context, ref sessionhost.Ref, c sessionhost.Cursor) (sessionhost.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.Host.Attach(ctx, ref, c)
}
func (h *ExitHost) Probe(ctx context.Context, ref sessionhost.Ref) (sessionhost.Health, error) {
	if err := ctx.Err(); err != nil {
		return sessionhost.Health{}, err
	}
	return h.Host.Probe(ctx, ref)
}
