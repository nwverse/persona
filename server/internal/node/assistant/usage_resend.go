package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// UsageRetryEvery bounds how often a conversation's refused message is
	// retried after repairing impossible usage in its transcript.
	UsageRetryEvery = 10 * time.Minute
	// UsageStopWaitTimeout bounds how long turn-end cleanup waits for a stopped
	// Claude process to exit.
	UsageStopWaitTimeout = 10 * time.Second
	// UsageResendTimeout bounds the resend call after a too-long turn repair.
	UsageResendTimeout = time.Minute
)

// UsageRetries tracks when a conversation's refused message was last sent again after its transcript's usage was
// repaired. Its zero value is ready for use and safe for concurrent callers.
type UsageRetries struct {
	mu sync.Mutex
	at map[string]time.Time
}

// Take says whether conversation id's message may go again now, and counts it when it may.
func (r *UsageRetries) Take(id string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.at[id]) <= UsageRetryEvery {
		return false
	}
	if r.at == nil {
		r.at = map[string]time.Time{}
	}
	r.at[id] = now
	return true
}

// TurnUsageActions supplies the three node-side process lifecycle actions needed by CheckTurnUsage.
type TurnUsageActions struct {
	stopIdle     func(id string, p *Process) bool
	takeForRetry func(id string, p *Process) bool
	resend       func(ctx context.Context, p *Process, text string, again *Again) error
}

// NewTurnUsageActions constructs TurnUsageActions for CheckTurnUsage.
func NewTurnUsageActions(
	stopIdle func(id string, p *Process) bool,
	takeForRetry func(id string, p *Process) bool,
	resend func(ctx context.Context, p *Process, text string, again *Again) error,
) TurnUsageActions {
	return TurnUsageActions{
		stopIdle:     stopIdle,
		takeForRetry: takeForRetry,
		resend:       resend,
	}
}

// CheckTurnUsage runs after a Claude turn ends: it repairs replies whose reported usage is impossible, lets an idle
// process go that holds the inflated count, and resends a message refused as too long because of it, at most once per
// UsageRetryEvery unless a Stop, close or newer message comes first. again was registered before the refused turn ended;
// nil when it was not refused as too long.
func CheckTurnUsage(p *Process, path string, again *Again, retries *UsageRetries, warm *WarmPool, actions TurnUsageActions, logf func(string, ...any)) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	id := p.ID()
	if path == "" {
		return
	}
	lines, largest, backup, err := p.RepairUsage(path)
	if err != nil {
		logf("assistant %s: repair the transcript's usage: %v", id[:8], err)
		return
	}
	if lines == 0 {
		return
	}
	logf("assistant %s: %d replies reported an impossible usage (up to %d tokens), set to 0 (copy: %s)", id[:8], lines, largest, backup)
	if again == nil {
		if actions.stopIdle != nil && actions.stopIdle(id, p) {
			if warm != nil {
				warm.Forget(id)
			}
			p.AwaitExit(UsageStopWaitTimeout)
		}
		return
	}
	if actions.takeForRetry == nil || !actions.takeForRetry(id, p) {
		return
	}
	mayRetry := retries != nil && retries.Take(id, time.Now())
	if warm != nil {
		warm.Forget(id)
	}
	p.Stop()
	p.AwaitExit(UsageStopWaitTimeout)
	if !mayRetry {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), UsageResendTimeout)
	defer cancel()
	if err := actions.resend(ctx, p, prompts.RenderUsageRetry(), again); err != nil {
		logf("assistant %s: send the refused message again: %v", id[:8], err)
		return
	}
	logf("assistant %s: refused as too long because of it, sent again", id[:8])
}

// RepairUsage sets the impossible usage that replies in p's transcript reported since the last look to 0: how many there
// were, the largest, and the copy of the file as it was.
func (p *Process) RepairUsage(path string) (lines, largest int, backup string, err error) {
	r, err := assistantrecovery.RepairUsage(path, p.usageCheckedTo())
	p.usageCheckedUpTo(r.End())
	return r.Lines(), r.Largest(), r.Backup(), err
}

// AwaitExit waits for p to exit, at most wait.
func (p *Process) AwaitExit(wait time.Duration) {
	select {
	case <-p.Exited():
	case <-time.After(wait):
	}
}
