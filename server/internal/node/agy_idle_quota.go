package node

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// agyIdleRetryState survives node and companion replacement through state.put/state.load.
// Scope deliberately covers all models on the runtime launcher: quota errors do not reliably name a bucket.
type agyIdleRetryState struct {
	LastAttempt   time.Time   `json:"last_attempt,omitzero"`
	Failures      int         `json:"failures,omitempty"`
	Until         time.Time   `json:"until,omitzero"` // Advisory provider reset; legacy wire name.
	Scope         string      `json:"scope,omitempty"`
	Starts        []time.Time `json:"starts,omitempty"`
	QuotaFailures int         `json:"quota_failures,omitempty"`
	QuotaFailedAt time.Time   `json:"quota_failed_at,omitzero"`
	CooldownUntil time.Time   `json:"cooldown_until,omitzero"`
	ProbeUntil    time.Time   `json:"probe_until,omitzero"`
	RecoveredAt   time.Time   `json:"recovered_at,omitzero"`
}

var agyResetIn = lazyre.New(`(?i)\bresets in ([0-9]+(?:\.[0-9]+)?h(?:[0-9]+m)?|[0-9]+m(?:[0-9]+s)?|[0-9]+s)\b`)

func agyQuotaText(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "429") || strings.Contains(lower, "usage_limit") || strings.Contains(lower, "usage limit") || strings.Contains(lower, "quota") || strings.Contains(lower, "resourceexhausted") || strings.Contains(lower, "resource_exhausted")
}

func agyQuotaReset(text string, at time.Time) time.Time {
	if m := agyResetIn.FindStringSubmatch(text); len(m) > 1 {
		if d, err := time.ParseDuration(m[1]); err == nil && d > 0 && d <= 8*24*time.Hour {
			return at.Add(d)
		}
	}
	return time.Time{}
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	return h.id() + "/" + row.Launcher
}

func (n *Node) agyIdleRetry(id string) *agyIdleRetryState {
	if n.state == nil {
		return nil
	}
	st, _ := n.state.get(id)
	return st.AgyIdleRetry
}

func (n *Node) saveAgyIdleRetry(id string, retry agyIdleRetryState) {
	if n.state == nil {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if old := v.AgyIdleRetry; old != nil {
			last, failures := retry.LastAttempt, retry.Failures
			retry = *old
			retry.LastAttempt, retry.Failures = last, failures
		}
		v.AgyIdleRetry = &retry
		return true
	})
}

// Reset timestamps are advisory: quota can be manually replenished before they pass.
const agyQuotaCooldownBase = 15 * time.Minute
const agyQuotaCooldownMax = 2 * time.Hour
const agyQuotaProbeLease = assistantCompactTimeout + 5*time.Minute

func agyQuotaCooldown(failures int) time.Duration {
	d := agyQuotaCooldownBase
	for i := 1; i < failures && d < agyQuotaCooldownMax; i++ {
		d *= 2
	}
	return min(d, agyQuotaCooldownMax)
}

type agyQuotaWindow struct {
	known                                            bool
	failures                                         int
	failedAt, recoveredAt, cooldownUntil, probeUntil time.Time
}

func (w agyQuotaWindow) pending() bool {
	return w.known && (w.recoveredAt.IsZero() || !w.recoveredAt.After(w.failedAt))
}

func (n *Node) agyQuotaWindow(scope string) agyQuotaWindow {
	var w agyQuotaWindow
	if n.state == nil {
		return w
	}
	n.state.mu.Lock()
	defer n.state.mu.Unlock()
	for _, st := range n.state.Sessions {
		r := st.AgyIdleRetry
		if r == nil || r.Scope != scope {
			continue
		}
		// Legacy Until was a provider reset gate. It identifies quota history only; never wait for it.
		w.known = w.known || !r.Until.IsZero() || !r.QuotaFailedAt.IsZero()
		if r.QuotaFailedAt.After(w.failedAt) {
			w.failedAt, w.failures, w.cooldownUntil = r.QuotaFailedAt, r.QuotaFailures, r.CooldownUntil
		} else if r.QuotaFailedAt.Equal(w.failedAt) && r.CooldownUntil.After(w.cooldownUntil) {
			w.failures, w.cooldownUntil = r.QuotaFailures, r.CooldownUntil
		}
		if r.RecoveredAt.After(w.recoveredAt) {
			w.recoveredAt = r.RecoveredAt
		}
		if r.ProbeUntil.After(w.probeUntil) {
			w.probeUntil = r.ProbeUntil
		}
	}
	return w
}

func (n *Node) recordAgyIdleQuotaFailure(h *runtimeConn, row proto.Session, text string, now time.Time) {
	if (!agyQuotaText(text) && row.TurnErrorKind != proto.TurnErrorUsageLimit) || h == nil || n.state == nil {
		return
	}
	reset := agyQuotaReset(text, now)
	if row.TurnErrorResetsAt != nil {
		reset = *row.TurnErrorResetsAt
	}
	n.agyScheduleMu.Lock()
	defer n.agyScheduleMu.Unlock()
	n.setAgyQuotaCooldown(h, row, now, reset)
}

// Caller holds agyScheduleMu, including for a failed single-session probe.
func (n *Node) setAgyQuotaCooldown(h *runtimeConn, row proto.Session, now, reset time.Time) {
	scope := agyIdleQuotaScope(h, row)
	window := n.agyQuotaWindow(scope)
	failures := 1
	if window.pending() {
		failures = window.failures + 1
	}
	until := now.Add(agyQuotaCooldown(failures))
	n.state.update(row.SessionID, func(v *sessionState) bool {
		retry := agyIdleRetryState{}
		if v.AgyIdleRetry != nil {
			retry = *v.AgyIdleRetry
		}
		retry.Scope, retry.Until = scope, reset
		retry.QuotaFailures, retry.QuotaFailedAt, retry.CooldownUntil = failures, now, until
		retry.ProbeUntil = time.Time{}
		v.AgyIdleRetry = &retry
		return true
	})
	n.logger.Printf("agy %s: automatic compaction quota cooldown until %s (failures=%d; provider reset=%s, advisory only)", row.SessionID, until.UTC().Format(time.RFC3339), failures, reset.UTC().Format(time.RFC3339))
}

func (n *Node) agyIdleQuotaCooling(h *runtimeConn, row proto.Session, now time.Time) bool {
	window := n.agyQuotaWindow(agyIdleQuotaScope(h, row))
	return window.pending() && (now.Before(window.cooldownUntil) || now.Before(window.probeUntil))
}

// During exhaustion, reserve exactly one probe when cooldown expires. Only a successful probe unlocks
// recovery pacing (two proactive requests per rolling hour, at least ten minutes apart).
func (n *Node) reserveAgyRecoveryCompact(h *runtimeConn, row proto.Session, now time.Time) bool {
	if n.state == nil {
		return true
	}
	n.agyScheduleMu.Lock()
	defer n.agyScheduleMu.Unlock()
	scope := agyIdleQuotaScope(h, row)
	window := n.agyQuotaWindow(scope)
	if !window.known {
		return true
	}
	if window.pending() {
		if now.Before(window.cooldownUntil) || now.Before(window.probeUntil) {
			return false
		}
		n.state.update(row.SessionID, func(v *sessionState) bool {
			retry := agyIdleRetryState{Scope: scope}
			if v.AgyIdleRetry != nil {
				retry = *v.AgyIdleRetry
			}
			retry.Scope, retry.ProbeUntil = scope, now.Add(agyQuotaProbeLease)
			v.AgyIdleRetry = &retry
			return true
		})
		n.logger.Printf("agy %s: automatic compaction quota recovery probe", row.SessionID)
		return true
	}
	count := 0
	var latest time.Time
	n.state.mu.Lock()
	for _, st := range n.state.Sessions {
		if r := st.AgyIdleRetry; r != nil && r.Scope == scope {
			for _, at := range r.Starts {
				if at.After(now.Add(-time.Hour)) {
					count++
					if at.After(latest) {
						latest = at
					}
				}
			}
		}
	}
	n.state.mu.Unlock()
	if count >= 2 || (!latest.IsZero() && now.Sub(latest) < 10*time.Minute) {
		return false
	}
	n.state.update(row.SessionID, func(v *sessionState) bool {
		retry := agyIdleRetryState{Scope: scope}
		if v.AgyIdleRetry != nil {
			retry = *v.AgyIdleRetry
		}
		retry.Scope = scope
		starts := []time.Time{now}
		for _, at := range retry.Starts {
			if at.After(now.Add(-time.Hour)) {
				starts = append(starts, at)
			}
		}
		retry.Starts = starts
		v.AgyIdleRetry = &retry
		return true
	})
	return true
}

func (n *Node) finishAgyRecoveryCompact(h *runtimeConn, row proto.Session, failure string, now time.Time) {
	if n.state == nil {
		return
	}
	n.agyScheduleMu.Lock()
	defer n.agyScheduleMu.Unlock()
	retry := n.agyIdleRetry(row.SessionID)
	if retry == nil || retry.ProbeUntil.IsZero() {
		return
	}
	if agyQuotaText(failure) || (failure != "" && row.TurnErrorKind == proto.TurnErrorUsageLimit) {
		return
	}
	if failure != "" {
		n.setAgyQuotaCooldown(h, row, now, time.Time{})
		return
	}
	// Only actual success opens the recovered lane. Remember the probe as its first hourly start.
	n.state.update(row.SessionID, func(v *sessionState) bool {
		r := *v.AgyIdleRetry
		r.RecoveredAt, r.ProbeUntil, r.Starts = now, time.Time{}, []time.Time{now}
		v.AgyIdleRetry = &r
		return true
	})
	n.logger.Printf("agy %s: quota recovery probe succeeded; resuming staggered automatic compaction", row.SessionID)
}

func (n *Node) recordAgyIdleStartFailure(h *runtimeConn, row proto.Session, err error, now time.Time) {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == proto.TurnErrorUsageLimit {
		row.TurnErrorKind = proto.TurnErrorUsageLimit
		var data struct {
			ResetsAt          *time.Time `json:"resets_at"`
			TurnErrorResetsAt *time.Time `json:"turn_error_resets_at"`
		}
		if json.Unmarshal(re.Data, &data) == nil {
			row.TurnErrorResetsAt = data.ResetsAt
			if data.TurnErrorResetsAt != nil {
				row.TurnErrorResetsAt = data.TurnErrorResetsAt
			}
		}
	}
	n.recordAgyIdleQuotaFailure(h, row, err.Error(), now)
}
