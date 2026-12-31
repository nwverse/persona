package relay

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsUnreachable reports whether conversation to takes no message at all (code of NoteUnreachable), until it took one again.
func (b *Ledger) IsUnreachable(to string) bool    { return b.setup.Unreachable().Has(to) }
func (b *Ledger) NoteUnreachable(to, code string) { b.setup.Unreachable().Note(to, code) }
func (b *Ledger) Reached(to string)               { b.setup.Unreachable().Clear(to) }

// SetupTargets are the conversations whose messages wait for a setup to change.
func (b *Ledger) SetupTargets() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.setup.Conversations()
}

// TakeRefusalDue reports whether the owner is to hear that to, which runs on on, refused a message with code. A conversation
// that refuses every message is told of once.
func (b *Ledger) TakeRefusalDue(on, to, code string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.setup.RefusalNoticeDue(on, to, code, b.now())
}

// RefusalPass admits a call with params into a conversation that a refusal closed, by refused (safetyrefusal.Gate).
func (b *Ledger) RefusalPass(ctx context.Context, params any, refused func(id string) bool) (*safetyrefusal.Pass, error) {
	return b.refusals.Admit(ctx, params, refused)
}

// ResumeUpdates has automatic messages go into id again though a refusal closed it, which Resumed then says.
func (b *Ledger) ResumeUpdates(id string) { b.refusals.Resume(id) }
func (b *Ledger) Resumed(id string) bool  { return b.refusals.Resumed(id) }

// MarkTold notes that id's owner is told of the refusal that closed it, and reports whether that is news.
func (b *Ledger) MarkTold(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := b.load(context.Background())
	next, newly := safetyrefusal.MarkTold(b.st.SetupNotified, id)
	if !loaded || !newly {
		return false
	}
	b.st.SetupNotified = next
	b.saveSoon()
	return true
}

// Behind is what conversation from, which has just queued a message for to, is told of a hold on what waits there.
func (b *Ledger) Behind(to, from string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held(&b.st).Behind(to, from, b.now(), func() { b.saveRows(to) })
}

// LimitEscalationDue reports whether a decision that waits since queued for to, whose session row shows, goes to somebody
// else now for all that is known of its usage limit.
func (b *Ledger) LimitEscalationDue(to string, row *proto.Session, queued, now time.Time, after time.Duration) bool {
	return b.callbacks.CheckUsageLimitEscalation(to, row, queued, now, after)
}

// DaemonAlert takes in an alert of a local daemon for one of host's conversations.
func (b *Ledger) DaemonAlert(ctx context.Context, in assistantwire.DaemonAlertRequest, host daemonalert.Host) assistantwire.DaemonAlertReply {
	return daemonalert.Post(ctx, in, &b.alerts, host)
}

// DaemonDelivered notes that an alert went into conversation to.
func (b *Ledger) DaemonDelivered(to, from, key, state string) {
	b.alerts.MarkDelivered(to, from, key, state, b.alerts.Clock())
}
