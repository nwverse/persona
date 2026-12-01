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
	LastAttempt time.Time   `json:"last_attempt,omitzero"`
	Failures    int         `json:"failures,omitempty"`
	Until       time.Time   `json:"until,omitzero"`
	Scope       string      `json:"scope,omitempty"`
	Starts      []time.Time `json:"starts,omitempty"`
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
			retry.Scope, retry.Starts = old.Scope, old.Starts
			if old.Until.After(retry.Until) {
				retry.Until = old.Until
			}
		}
		v.AgyIdleRetry = &retry
		return true
	})
}

func (n *Node) recordAgyIdleQuotaFailure(h *runtimeConn, row proto.Session, text string, now time.Time) {
	if (!agyQuotaText(text) && row.TurnErrorKind != proto.TurnErrorUsageLimit) || h == nil || n.state == nil {
		return
	}
	until := agyQuotaReset(text, now)
	if row.TurnErrorResetsAt != nil && row.TurnErrorResetsAt.After(until) {
		until = *row.TurnErrorResetsAt
	}
	// Without a reset, exponential retry still applies, with at least an hour of quota quiet.
	if !until.After(now) {
		until = now.Add(time.Hour)
	}
	n.state.update(row.SessionID, func(v *sessionState) bool {
		retry := agyIdleRetryState{}
		if v.AgyIdleRetry != nil {
			retry = *v.AgyIdleRetry
		}
		retry.Scope = agyIdleQuotaScope(h, row)
		if until.After(retry.Until) {
			retry.Until = until
		}
		v.AgyIdleRetry = &retry
		return true
	})
	n.logger.Printf("agy %s: automatic compaction quota cooling until %s", row.SessionID, until.UTC().Format(time.RFC3339))
}

func (n *Node) agyIdleQuotaCooling(h *runtimeConn, row proto.Session, now time.Time) bool {
	if row.TurnErrorResetsAt != nil && now.Before(*row.TurnErrorResetsAt) {
		return true
	}
	// Existing rows also seed cooling after upgrading, before the first automatic request.
	if agyQuotaText(row.TurnError) && !row.UpdatedAt.IsZero() && now.Before(agyQuotaReset(row.TurnError, row.UpdatedAt)) {
		return true
	}
	if n.state == nil {
		return false
	}
	scope := agyIdleQuotaScope(h, row)
	n.state.mu.Lock()
	defer n.state.mu.Unlock()
	for _, st := range n.state.Sessions {
		if r := st.AgyIdleRetry; r != nil && r.Scope == scope && now.Before(r.Until) {
			return true
		}
	}
	return false
}

// reserveAgyRecoveryCompact serializes recovered quota use across sessions, including across restarts.
// At most two proactive requests per rolling hour, at least ten minutes apart. Real user input is not paced.
func (n *Node) reserveAgyRecoveryCompact(h *runtimeConn, row proto.Session, now time.Time) bool {
	if n.state == nil {
		return true
	}
	n.agyScheduleMu.Lock()
	defer n.agyScheduleMu.Unlock()
	scope := agyIdleQuotaScope(h, row)
	recovering, count := false, 0
	var latest time.Time
	n.state.mu.Lock()
	for _, st := range n.state.Sessions {
		if r := st.AgyIdleRetry; r != nil && r.Scope == scope {
			recovering = recovering || !r.Until.IsZero()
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
	if !recovering {
		return true
	}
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
