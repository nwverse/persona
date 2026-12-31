package source

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// WatchWakeMark is one session's active external watch wake. The fields stay private: the schedule wiring reads the
// watch id, tests in this package can read the rest, and no other flow writes the mark.
type WatchWakeMark struct {
	machine     string
	watchID     w.ExternalWatchID
	at          time.Time
	triggeredAt time.Time
}

// WatchID is the watch rule that woke the session.
func (m WatchWakeMark) WatchID() w.ExternalWatchID { return m.watchID }

// Machine is the computer the wake runs on.
func (m WatchWakeMark) Machine() string { return m.machine }

// ExternalWatchReader is the watch-rule store the owner-subscription check reads.
type ExternalWatchReader interface {
	ExternalWatch(ctx context.Context, id w.ExternalWatchID) (w.ExternalWatch, bool, error)
}

// NoteWatchWake marks session as executing a wake of watchID. An empty session or watch id marks nothing.
func (d *Desk) NoteWatchWake(machine, session string, watchID w.ExternalWatchID, at, triggeredAt time.Time) {
	if session == "" || watchID == "" {
		return
	}
	at = cmp.Or(at, time.Now().UTC())
	triggeredAt = cmp.Or(triggeredAt, at)
	d.watchWakes.Store(session, WatchWakeMark{machine: machine, watchID: watchID, at: at.UTC(), triggeredAt: triggeredAt.UTC()})
}

// ClearWatchWake forgets session's wake mark.
func (d *Desk) ClearWatchWake(session string) {
	if session != "" {
		d.watchWakes.Delete(session)
	}
}

// ActiveWatchWake returns session's mark while it is still live on machine.
func (d *Desk) ActiveWatchWake(machine, session string, now time.Time) (WatchWakeMark, bool) {
	if session == "" {
		return WatchWakeMark{}, false
	}
	raw, ok := d.watchWakes.Load(session)
	if !ok {
		return WatchWakeMark{}, false
	}
	mark := raw.(WatchWakeMark)
	if !inboxread.WakeLive(mark.machine, mark.watchID, mark.at, machine, now, donealert.ReportLead, schedule.RunWatchTimeout) {
		return WatchWakeMark{}, false
	}
	return mark, true
}

// OwnerSubscribedWatch reports whether (machine, session) is currently executing an owner-created external watch
// wake. conversationhistory.OriginTask alone is only historical provenance: the watch must be an active standing
// rule or the exact completed one-shot occurrence with a live wake.
func (d *Desk) OwnerSubscribedWatch(ctx context.Context, store ExternalWatchReader, machine, session string, now time.Time) bool {
	if session == "" || store == nil {
		return false
	}
	mark, ok := d.ActiveWatchWake(machine, session, now)
	if !ok {
		return false
	}
	watch, exists, err := store.ExternalWatch(ctx, mark.watchID)
	return err == nil && inboxread.OwnerSubscribed(watch, exists, mark.watchID, mark.triggeredAt)
}
