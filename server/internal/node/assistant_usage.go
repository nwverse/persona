package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

// The impossible-usage repair's pure scanning and in-place rewriting core lives in
// internal/node/assistantrecovery/usage.go, and the turn-end repair/retry cadence lives in
// internal/node/assistant/usage_resend.go. This file keeps only the *Node/*assistantProc adapter.

type usageResendFunc func(ctx context.Context, n *Node, id, cwd, launcher, text string, execution modelExecution) error

func sendAssistantUsageRetry(ctx context.Context, n *Node, id, cwd, launcher, text string, execution modelExecution) error {
	execution.OriginDecisionRequired = true
	_, err := n.assistantSend(ctx, id, cwd, launcher, text, nil, "", "", execution)
	return err
}

// promptTooLong delegates to assistantrecovery.PromptTooLong for root call sites.
func promptTooLong(result string) bool { return assistantrecovery.PromptTooLong(result) }

// checkTurnUsage runs after a claude turn ended (readAssistant's result).
func (n *Node) checkTurnUsage(p *assistantProc, tooLong bool) {
	n.checkTurnUsageWith(p, tooLong, sendAssistantUsageRetry)
}

func (n *Node) checkTurnUsageWith(p *assistantProc, tooLong bool, resend usageResendFunc) {
	if resend == nil {
		resend = sendAssistantUsageRetry
	}
	nodeassistant.CheckTurnUsage(nodeUsageTurnDeps{n: n, p: p, resend: resend}, tooLong)
}

type nodeUsageTurnDeps struct {
	n      *Node
	p      *assistantProc
	resend usageResendFunc
}

func (d nodeUsageTurnDeps) TranscriptPath() string { return d.n.transcriptPath(d.p.id) }
func (d nodeUsageTurnDeps) UsageChecked() int64 {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	return d.p.usageChecked
}
func (d nodeUsageTurnDeps) SetUsageChecked(end int64) {
	d.p.mu.Lock()
	d.p.usageChecked = end
	d.p.mu.Unlock()
}
func (d nodeUsageTurnDeps) IsBusy() bool { d.p.mu.Lock(); defer d.p.mu.Unlock(); return d.p.busy }
func (d nodeUsageTurnDeps) StopProcess() { d.n.stopAssistant(d.p.id) }
func (d nodeUsageTurnDeps) LogRepairError(err error) {
	d.n.logger.Printf("assistant %s: repair the transcript's usage: %v", d.p.id[:8], err)
}
func (d nodeUsageTurnDeps) LogResendError(err error) {
	d.n.logger.Printf("assistant %s: send the refused message again: %v", d.p.id[:8], err)
}
func (d nodeUsageTurnDeps) LogResent() {
	d.n.logger.Printf("assistant %s: refused as too long because of it, sent again", d.p.id[:8])
}
func (d nodeUsageTurnDeps) LogRepaired(lines, largest int, backup string) {
	d.n.logger.Printf("assistant %s: %d replies reported an impossible usage (up to %d tokens), set to 0 (copy: %s)", d.p.id[:8], lines, largest, backup)
}
func (d nodeUsageTurnDeps) TryStopIdleAndCleanup() bool {
	unlock, ok := d.n.assistantExec().Life().TryTake(d.p.id)
	if !ok {
		return false
	}
	if !d.n.stopIdleAssistant(d.p.id, d.p) {
		unlock()
		return false
	}
	d.n.forgetCacheWarm(d.p.id)
	d.n.cancelAssistantRecovery(d.p.id)
	unlock()
	return true
}
func (d nodeUsageTurnDeps) WaitExited(timeout time.Duration) {
	select {
	case <-d.p.exited:
	case <-time.After(timeout):
	}
}
func (d nodeUsageTurnDeps) ClaimTooLongRetry(now time.Time) (bool, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	mine := d.n.processes.Session(d.p.id) == d.p
	retry := mine && nodeassistant.UsageRetryCooldownDue(d.n.usageRetried[d.p.id], now)
	if retry {
		if d.n.usageRetried == nil {
			d.n.usageRetried = map[string]time.Time{}
		}
		d.n.usageRetried[d.p.id] = now
	}
	return mine, retry
}
func (d nodeUsageTurnDeps) SendRetry(ctx context.Context, text string) error {
	d.p.mu.Lock()
	launcher, cwd, execution := d.p.launcher, d.p.cwd, d.p.model
	d.p.mu.Unlock()
	return d.resend(ctx, d.n, d.p.id, cwd, launcher, text, execution)
}
