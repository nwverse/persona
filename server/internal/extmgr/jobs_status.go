package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	errJobUnsupported = errors.New("probe_unsupported")
	errJobRead        = errors.New("probe_error")
	errJobArgs        = errors.New("invalid_probe_args")
)

type jobProbes struct {
	gates  sync.Map
	once   sync.Once
	hints  chan w.JobHint
	mu     sync.Mutex
	recent map[w.JobHint]time.Time
}

func (p *jobProbes) channel() chan w.JobHint {
	p.once.Do(func() { p.hints = make(chan w.JobHint, 128); p.recent = make(map[w.JobHint]time.Time) })
	return p.hints
}
func (h *Manager) JobHints() <-chan w.JobHint { return h.jobProbes.channel() }
func (p *jobProbes) changed(id string, data json.RawMessage) {
	var a w.JobsStatusParams
	if len(data) > 4096 || json.Unmarshal(data, &a) != nil || a.JobKey == "" || len(a.JobKey) > 128 || strings.TrimSpace(a.JobKey) != a.JobKey || strings.ContainsAny(a.JobKey, "|\r\n\x00") {
		return
	}
	hint := w.JobHint{ExtensionID: id, JobKey: a.JobKey}
	ch := p.channel()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if now.Before(p.recent[hint]) {
		return
	}
	if len(p.recent) >= cap(ch) {
		for k, end := range p.recent {
			if !now.Before(end) {
				delete(p.recent, k)
			}
		}
		if len(p.recent) >= cap(ch) {
			return
		}
	}
	select {
	case ch <- hint:
		p.recent[hint] = now.Add(time.Second)
	default:
	}
}

type jobGate struct {
	busy     chan struct{}
	timeouts int
	until    time.Time
}

func unavailableJob() (w.JobSnapshot, error) { return w.JobSnapshot{State: w.StateUnavailable}, nil }
func (g *jobGate) run(parent context.Context, read func(context.Context) (w.JobSnapshot, error)) (w.JobSnapshot, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	select {
	case g.busy <- struct{}{}:
		defer func() { <-g.busy }()
	case <-ctx.Done():
		return unavailableJob()
	}
	if time.Now().Before(g.until) || ctx.Err() != nil {
		return unavailableJob()
	}
	// Proc strikes only when its own timer fires before the caller's deadline.
	s, err := read(host.WithCallTimeout(ctx, 15*time.Second))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		g.timeouts++
		if g.timeouts >= 3 {
			g.until = time.Now().Add(10 * time.Minute)
			g.timeouts = 0
		}
		return w.JobSnapshot{}, errJobRead
	}
	g.timeouts = 0
	if errors.Is(err, host.ErrNotRunning) {
		return unavailableJob()
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == wire.ErrorCodeUnknownMethod {
		return w.JobSnapshot{}, errJobUnsupported
	}
	if err != nil && !errors.Is(err, errJobUnsupported) && !errors.Is(err, errJobArgs) {
		return w.JobSnapshot{}, errJobRead
	}
	return s, err
}

func (h *Manager) ProbeJob(ctx context.Context, id string, spec w.ProbeSpec) (w.JobSnapshot, error) {
	if h.extensions == nil || h.extensions.reg == nil || h.extensions.reg.SnapshotExact(id) == nil {
		return unavailableJob()
	}
	v, _ := h.jobProbes.gates.LoadOrStore(id, &jobGate{busy: make(chan struct{}, 1)})
	return v.(*jobGate).run(ctx, func(ctx context.Context) (w.JobSnapshot, error) {
		p := h.extensions.reg.SnapshotExact(id)
		hp := h.extensions.runtimeAt(id)
		if p == nil || !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || hp == nil || hp.proc == nil || !hp.recordUpdatedAt.Equal(p.Record.UpdatedAt) || !hp.proc.Ready() && !hp.proc.Spec().OnCall {
			return unavailableJob()
		}
		if spec.Tool != "" {
			t, ok := h.offered(ctx, spec.Tool, true)
			if !ok || !sameExtensionRevision(t.ext, p) {
				return w.JobSnapshot{}, errJobUnsupported
			}
			return statusTool(ctx, t, spec, hp.proc.Call)
		}
		return jobStatus(ctx, spec.JobKey, hp.proc.Call)
	})
}

type statusCall func(context.Context, string, any, any) error

func jobStatus(ctx context.Context, key string, call statusCall) (w.JobSnapshot, error) {
	var out w.JobsStatusResult
	if err := call(ctx, "jobs.status", w.JobsStatusParams{JobKey: key}, &out); err != nil {
		return w.JobSnapshot{}, err
	}
	for _, s := range out.Jobs {
		if s.JobKey == key {
			return checkedSnapshot(s)
		}
	}
	return w.JobSnapshot{}, errJobRead
}

// Call the read protocol directly. Never issue a review ticket or route
// through general tool dispatch, even if a contribution changes access.
func statusTool(ctx context.Context, t offeredTool, spec w.ProbeSpec, call statusCall) (w.JobSnapshot, error) {
	if t.item.Access != wire.MCPToolAccessRead || string(t.item.ID) != spec.Tool || !strings.HasSuffix(spec.Tool, "_status") {
		return w.JobSnapshot{}, errJobUnsupported
	}
	args := spec.Args
	if args == nil {
		args = json.RawMessage("{}")
	}
	if !validStatusArgs(t.item.InputSchema, args) {
		return w.JobSnapshot{}, errJobArgs
	}
	ctx = connector.WithToolCallScope(ctx, true, false)
	params := wire.MCPToolCallParams{Contribution: t.item.ID, Args: wire.MCPToolArguments(args)}
	var out wire.MCPToolCallResult
	if err := call(ctx, extwire.MCPToolsCallMethod, params, &out); err != nil {
		return w.JobSnapshot{}, err
	}
	var s w.JobSnapshot
	if json.Unmarshal([]byte(out.Text), &s) != nil || s.JobKey != "" && s.JobKey != spec.JobKey {
		return w.JobSnapshot{}, errJobRead
	}
	s.JobKey = spec.JobKey
	return checkedSnapshot(s)
}
func checkedSnapshot(s w.JobSnapshot) (w.JobSnapshot, error) {
	switch s.State {
	case w.StateRunning, w.StateResting, w.StatePaused, w.StateWaitingConfirmation, w.StateFailed, w.StateCompleted, w.StateUnavailable, w.StateUnknown:
	default:
		return w.JobSnapshot{}, errJobRead
	}
	if s.Processed == nil {
		s.Processed = s.Done
	}
	return s, nil
}
