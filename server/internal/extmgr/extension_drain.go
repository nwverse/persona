package extmgr

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

const (
	defaultDrainTimeout = 30 * time.Second
	maxDrainTimeout     = 10 * time.Minute
	shutdownDrainGrace  = 4 * time.Second
)

type ExtensionDrainRequest struct {
	Action       extension.DrainAction `json:"action,omitempty"`
	TimeoutMS    int                   `json:"timeout_ms,omitempty"`
	ExtensionIDs []string              `json:"extension_ids,omitempty"`
	Reason       string                `json:"reason,omitempty"`
}

type ExtensionDrainItem struct {
	ID        string                `json:"id"`
	Supported bool                  `json:"supported"`
	Result    extension.DrainResult `json:"result"`
	Error     string                `json:"error,omitempty"`
	TimedOut  bool                  `json:"timed_out,omitempty"`
}

type ExtensionDrainReport struct {
	AllSafe    bool                 `json:"all_safe"`
	Drained    bool                 `json:"drained"`
	TimedOut   bool                 `json:"timed_out"`
	Extensions []ExtensionDrainItem `json:"extensions"`
}

// DrainExtensions shares one deadline across every process and all subsequent status checks.
func (h *Manager) DrainExtensions(ctx context.Context, req ExtensionDrainRequest) ExtensionDrainReport {
	if req.Action == "" {
		req.Action = extension.DrainActionDrain
	}
	budget := defaultDrainTimeout
	if req.TimeoutMS > 0 {
		budget = time.Duration(min(req.TimeoutMS, int(maxDrainTimeout.Milliseconds()))) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	procs := make(map[string]*host.Proc)
	report := ExtensionDrainReport{AllSafe: true, Drained: true, Extensions: []ExtensionDrainItem{}}
	if ps := h.extensions; ps != nil {
		ps.mu.Lock()
		for id, hp := range ps.byID {
			if hp != nil && hp.proc != nil && (len(req.ExtensionIDs) == 0 || slices.Contains(req.ExtensionIDs, id)) {
				procs[id] = hp.proc
			}
		}
		ps.mu.Unlock()
	}
	var wg sync.WaitGroup
	for id, p := range procs {
		if state, _ := p.Status(); state == host.StateRunning {
			report.Extensions = append(report.Extensions, ExtensionDrainItem{ID: id})
		}
	}
	slices.SortFunc(report.Extensions, func(a, b ExtensionDrainItem) int { return strings.Compare(a.ID, b.ID) })
	for i := range report.Extensions {
		item := &report.Extensions[i]
		wg.Go(func() { item.run(ctx, procs[item.ID], req) })
	}
	wg.Wait()
	for _, item := range report.Extensions {
		report.TimedOut = report.TimedOut || item.TimedOut
		if item.Error != "" || item.Supported && (!item.Result.SafeToCutover || item.Result.Committing) {
			report.AllSafe = false
		}
		if item.Error != "" || item.Supported && !item.Result.Drained {
			report.Drained = false
		}
	}
	return report
}

func (item *ExtensionDrainItem) run(ctx context.Context, p *host.Proc, req ExtensionDrainRequest) {
	deadline, _ := ctx.Deadline()
	params := extension.DrainParams{Action: req.Action, Reason: req.Reason}
	for {
		params.TimeoutMS = max(1, int(time.Until(deadline).Milliseconds()))
		result, supported, err := p.Drain(ctx, params)
		if err != nil {
			item.Supported = supported
			item.Error = err.Error()
			item.TimedOut = errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)
			return
		}
		if !supported {
			if item.Supported {
				item.Error = "drain status unavailable"
			}
			return
		}
		item.Result, item.Supported = result, true
		if req.Action != extension.DrainActionDrain || result.SafeToCutover && !result.Committing {
			return
		}
		params.Action = extension.DrainActionStatus
		select {
		case <-ctx.Done():
			item.Error = ctx.Err().Error()
			item.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (h *Manager) ResumeExtensions(ctx context.Context, ids []string) ExtensionDrainReport {
	return h.DrainExtensions(ctx, ExtensionDrainRequest{Action: extension.DrainActionResume, ExtensionIDs: ids})
}

func (h *Manager) DrainStatus(ctx context.Context, ids []string) ExtensionDrainReport {
	return h.DrainExtensions(ctx, ExtensionDrainRequest{Action: extension.DrainActionStatus, ExtensionIDs: ids})
}
