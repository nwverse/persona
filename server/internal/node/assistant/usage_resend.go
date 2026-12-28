package assistant

import (
	"context"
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

// UsageRetryCooldownDue reports whether enough time has passed since lastRetry
// to allow another automatic retry after transcript usage repair.
func UsageRetryCooldownDue(lastRetry, now time.Time) bool {
	return now.Sub(lastRetry) > UsageRetryEvery
}

// UsageTurnDeps bridges node/process state into CheckTurnUsage so the
// impossible-usage repair and retry cadence stays testable without *Node.
type UsageTurnDeps interface {
	TranscriptPath() string
	UsageChecked() int64
	SetUsageChecked(end int64)
	LogRepairError(err error)
	LogRepaired(lines, largest int, backup string)
	IsBusy() bool
	TryStopIdleAndCleanup() bool
	WaitExited(timeout time.Duration)
	ClaimTooLongRetry(now time.Time) (mine bool, retry bool)
	StopProcess()
	SendRetry(ctx context.Context, text string) error
	LogResendError(err error)
	LogResent()
}

// CheckTurnUsage repairs impossible usage entries in a finished Claude turn's
// transcript, stops an idle process holding the inflated count, and resends a
// too-long refusal at most once per UsageRetryEvery.
func CheckTurnUsage(d UsageTurnDeps, tooLong bool) {
	CheckTurnUsageAt(d, tooLong, time.Now)
}

// CheckTurnUsageAt is CheckTurnUsage with an injected clock for deterministic
// unit tests.
func CheckTurnUsageAt(d UsageTurnDeps, tooLong bool, nowFn func() time.Time) {
	path := d.TranscriptPath()
	if path == "" {
		return
	}
	from := d.UsageChecked()
	r, err := assistantrecovery.RepairUsage(path, from)
	d.SetUsageChecked(r.End())
	if err != nil {
		d.LogRepairError(err)
		return
	}
	if r.Lines() == 0 {
		return
	}
	d.LogRepaired(r.Lines(), r.Largest(), r.Backup())
	if !tooLong {
		if !d.TryStopIdleAndCleanup() {
			return
		}
		d.WaitExited(UsageStopWaitTimeout)
		return
	}
	if d.IsBusy() {
		return
	}
	mine, retry := d.ClaimTooLongRetry(nowFn())
	if !mine {
		return
	}
	d.StopProcess()
	d.WaitExited(UsageStopWaitTimeout)
	if !retry {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), UsageResendTimeout)
	defer cancel()
	if err := d.SendRetry(ctx, prompts.RenderUsageRetry()); err != nil {
		d.LogResendError(err)
		return
	}
	d.LogResent()
}
