package compactbeforeinput

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The rules of Antigravity's automatic compaction that read nothing but their arguments: when a session row is safe
// to compact, which inputs skip the check before an input, when an Assistant conversation at its soft window is due
// (at a turn's end, or before an input close to the hard limit), which failures latch a session as uncompactable and
// how long a session backs off after failures. The node root applies them to its live state (agy_idle_compact.go).

// After a transient failed automatic compaction a session waits agyIdleRetryCooldown before the next try, doubling
// with each failure in a row up to agyIdleRetryCooldownMax (#17260). Permanent unreadable/missing session errors
// (such as "Failed to read session …" or not_found/session_unreadable) are latched as uncompactable and persisted in
// session state so restarts do not keep spawning Antigravity ACP workers until row.UpdatedAt advances or context
// tokens drop below the threshold.
const (
	agyIdleRetryCooldown    = 5 * time.Minute
	agyIdleRetryCooldownMax = 4 * time.Hour

	// AgyWarmMaxAge bounds how long after a turn's end its warm compaction may still start. The end of the turn
	// starts it at once; the reaper, which sweeps once a minute, retries one that could not start then (no free slot,
	// an input holding the write lock, a paused account) while the turn is still recent.
	AgyWarmMaxAge = 3 * time.Minute
)

// AgyRetryDelay is the wait after failures failed attempts in a row.
func AgyRetryDelay(failures int) time.Duration {
	d := agyIdleRetryCooldown
	for i := 1; i < failures && d < agyIdleRetryCooldownMax; i++ {
		d *= 2
	}
	return min(d, agyIdleRetryCooldownMax)
}

// AgyPreInputDue reports whether an Antigravity conversation's context is close enough to its model's hard limit that
// the next input must wait for a compaction first: tokens fill proto.ContextNearlyFullShare of window, the model's
// window (the one agy reports with its usage, else the launcher's or the model catalog's). It is the share at which
// compact_if_full and agent_send already compact an Agent ahead of a message, because the next turn would make the
// runtime compact mid-turn or run out as it reads. An unknown window (0) is never close (#35565).
func AgyPreInputDue(tokens, window int) bool {
	return proto.ContextNearlyFull(tokens, window)
}

// AgyWarmDue reports whether an Assistant conversation whose context reached its soft window (soft > 0, the
// assistant.main_compact_window) is due its silent compaction. At a turn's end (atTurnEnd) it is, once the turn has
// settled and while the conversation's last activity (endedAt) is at most AgyWarmMaxAge old, so a restart or a lowered
// window does not wake old conversations. Before an input it is only when the context is close to the hard limit
// (AgyPreInputDue): below that the input is written right away and the end of its turn compacts (#35565).
func AgyWarmDue(soft, tokens, window int, endedAt, now time.Time, atTurnEnd bool) bool {
	if soft <= 0 || tokens < soft {
		return false
	}
	if !atTurnEnd {
		return AgyPreInputDue(tokens, window)
	}
	age := now.Sub(endedAt)
	return !endedAt.IsZero() && age >= 0 && age <= AgyWarmMaxAge
}

// AgyUnreadable reports whether err indicates a permanently unreadable or missing Antigravity session
// that will not succeed on blind retries (compatible with both plain error text and structured not_found errors).
func AgyUnreadable(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "not_found", "conversation_deleted":
			return true
		}
		if len(re.Data) > 0 {
			var data struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(re.Data, &data) == nil {
				switch data.Reason {
				case "session_unreadable", proto.NotFoundNoTranscript, proto.NotFoundUnknownSession:
					return true
				}
			}
		}
		if agyUnreadableMessage(re.Message) {
			return true
		}
	}
	return agyUnreadableMessage(err.Error())
}

func agyUnreadableMessage(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "failed to read session") ||
		strings.Contains(lower, "session_unreadable") ||
		strings.Contains(lower, "invalidsession") ||
		strings.Contains(lower, "invalid session") ||
		strings.Contains(lower, "antigravity conversation not found") ||
		strings.Contains(lower, "antigravity session is closed") ||
		strings.Contains(lower, "conversation not found") ||
		strings.Contains(lower, "session not found")
}

// AgyRowSafeIdle reports whether what an Antigravity session row says leaves it safe to compact: settled, with no
// turn, question, queued input or background work of its own or of its sub-agents and workflows.
func AgyRowSafeIdle(row proto.Session) bool {
	if row.SessionID == "" || row.Archived || row.IsSubagent || row.Starting || row.StartError != "" {
		return false
	}
	if row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
		return false
	}
	if row.State == proto.StateWorking || row.State == proto.StateNeedsYou {
		return false
	}
	if row.PendingInteractions > 0 || len(row.Queued) > 0 {
		return false
	}
	if row.BackgroundWorking || row.BackgroundWaiting || len(row.Background) > 0 || row.WokeByTask || row.Loop != nil {
		return false
	}
	for _, sub := range row.Subagents {
		if sub.Running {
			return false
		}
	}
	for _, wf := range row.Workflows {
		if wf.Running {
			return false
		}
	}
	return true
}

// AgySkipsPreInput reports whether an input goes without the check before an input: an empty one, or a command
// that compacts, clears or ends the conversation itself.
func AgySkipsPreInput(text string, images int) bool {
	if images > 0 {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return true
	}
	switch strings.ToLower(fields[0]) {
	case "/compact", "/clear", "/new", "/exit", "/quit", "/reset":
		return true
	default:
		return false
	}
}
