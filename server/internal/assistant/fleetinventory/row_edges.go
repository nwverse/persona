package fleetinventory

import (
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
)

func resting(status string) bool { return status == proto.StatusDone || status == proto.StatusIdle }

// wasWorking reports whether the row last worked, as far as known.
func (p PriorTurn) wasWorking() bool {
	return p.status == proto.StatusWorking || p.workingBeforeUnknown
}

// RestingRowAdvanced reports whether a row that rested rests with new content: a runtime turn can write its last
// items after its end.
func (p PriorTurn) RestingRowAdvanced(sess *proto.Session) bool {
	return resting(p.status) && resting(sess.Status) && (sess.Rev != p.rev || sess.LastText != p.lastText)
}

// WorkingRowAdvanced reports whether a row works with new content or was just woken.
func (p PriorTurn) WorkingRowAdvanced(sess *proto.Session) bool {
	return sess.Status == proto.StatusWorking && (p.wasWorking() || resting(p.status)) &&
		(sess.Rev != p.rev || sess.LastText != p.lastText || sess.Rev == 0 && !sess.UpdatedAt.Equal(p.updatedAt) ||
			sess.WokeByTask && !p.wokeByTask)
}

// StopsPastTurnEnd returns the assistant rows of rows, the list o was built from, that this list shows stopped along a
// path no turn end is taken from: working to interrupted, offline to idle, a stop first seen on a new connection, or
// a later revision of a stopped row. A working row listed at rest, whether its end is sure
// or not, has its own path. Every case is a change, so a row listed again as it was is not returned.
func (o Observation) StopsPastTurnEnd(rows []proto.Session, isAssistant func(*proto.Session) bool) []proto.Session {
	var out []proto.Session
	for i := range rows {
		sess := &rows[i]
		if roundbind.IsStandaloneCompactionRow(sess.Compaction, sess.Status, sess.UpdatedAt) {
			continue
		}
		was := o.before.rows[sess.SessionID]
		if !was.stoppedPastTurnEnd(sess, o.reconnected || was.reconnectedBeforeUnknown) ||
			was.wasWorking() && fleetstate.TurnEnded(sess) ||
			!sess.Assistant && !isAssistant(sess) {
			continue
		}
		row := *sess
		row.Assistant = true
		out = append(out, row)
	}
	return out
}

func (p PriorTurn) stoppedPastTurnEnd(sess *proto.Session, reconnectStop bool) bool {
	if sess.IsDeleted() || sess.Starting {
		return false
	}
	switch {
	case sess.Status == proto.StatusInterrupted:
		return p.status != proto.StatusInterrupted || reconnectStop || sess.Rev != p.rev
	case !resting(sess.Status):
		return false
	case reconnectStop || p.status == proto.StatusOffline || p.status == proto.StatusInterrupted:
		return true
	case p.status == proto.StatusUnknown:
		return !p.workingBeforeUnknown
	case p.status == "": // its first listing
		return sess.TurnError != "" || sess.Capabilities != nil && sess.Capabilities.StopCause == proto.StopRestart
	default:
		return resting(p.status) &&
			(sess.Rev != p.rev || !sess.UpdatedAt.Equal(p.updatedAt) || sess.TurnError != p.turnError)
	}
}
