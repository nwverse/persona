package inboxlink

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
)

// Forward is an item on its way to a task, as it was when it was picked.
type Forward struct {
	it   *record.InboxItem
	snap record.InboxItem
}

func (f Forward) Item() record.InboxItem { return f.snap }

// Forwards matches each row independently under the item lock. The additional
// permission check for competing rows runs on snapshots after releasing it.
func (l *Linker) Forwards(owner string, attempts map[[2]string]bool, pick func(Subject) bool, allowed func(string) bool) (out []Forward) {
	var duplicates map[string]string
	l.book.Step(func(b *ledger.Step) {
		var own []string
		b.Kept(func(it *record.InboxItem) {
			if it.Mail != nil && strings.Contains(it.AccountName, "@") && !slices.Contains(own, it.AccountName) {
				own = append(own, it.AccountName)
			}
		})
		mentions := map[string]*record.InboxItem{}
		b.Kept(func(it *record.InboxItem) {
			eligible := !it.VisibilityExcluded && (it.Open() || it.NowKey() == record.NowDoneMuted) &&
				!it.ExternallyRouted() && !it.CommandFYI() && !source.OwnWriting(it, owner, own) && pick(SubjectOf(it))
			if it.Kind == record.KindMention && inboxview.LarkMentionSource(it.Source) && (eligible || it.ForwardAttempted(attempts)) {
				mentions[it.ID] = it
			}
			if eligible {
				out = append(out, Forward{it: it, snap: inboxread.Clone(*it)})
			}
		})
		if len(mentions) > 1 {
			duplicates = record.DuplicateForwards(mentions, attempts)
		}
	})
	if len(duplicates) == 0 {
		return out
	}
	skip := map[string]bool{}
	for id, preferred := range duplicates {
		if preferred != "" && allowed != nil && !allowed(preferred) {
			skip[preferred] = true
		} else {
			skip[id] = true
		}
	}
	return slices.DeleteFunc(out, func(f Forward) bool { return skip[f.snap.ID] })
}

// Stands says whether the item is still what was picked. A muted one goes only to a task that waits for it.
func (l *Linker) Stands(f Forward, waited bool) (ok bool) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		ok = b.Item(f.snap.ID) == it && it.Last == f.snap.Last && !it.ExternallyRouted() && !it.CommandFYI() &&
			(f.snap.NowKey() != record.NowDoneMuted || waited && it.NowKey() == record.NowDoneMuted)
	})
	return ok
}

// Reached records the supervisor cursor after a forward was already delivered (to the bound Agent, or already to the
// supervisor fallback) but its record could not be saved: the supervisor route must not send the same message again,
// while the forward record itself is retried.
func (l *Linker) Reached(f Forward, todoID string) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		if b.Item(f.snap.ID) == it && it.Last == f.snap.Last && it.Agent != nil && it.Agent.TodoID == todoID {
			it.Agent.SignalUpTo(it.Count, it.Last)
		}
	})
}

// Forwarded records on the item where it went. committed: it arrived, and exact: by a link rather than a judgement.
// It returns nil when the item is gone, or failed again as before.
func (l *Linker) Forwarded(f Forward, to record.InboxTodoForward, committed, exact, failed bool) (w *ledger.Write) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		if b.Item(f.snap.ID) != it {
			return
		}
		if was := it.TodoForward; !committed && was != nil && was.TodoID == to.TodoID && was.Status == to.Status && was.Reason == to.Reason && was.Last == to.Last {
			return
		}
		w = ledger.BeginWrite(it)
		it.TodoForward = &to
		if it.Agent == nil {
			it.Agent = &record.InboxAgent{State: record.AgentSkipped}
		}
		if it.Agent.TodoID == "" || committed && it.Agent.TaskMatchOf != "" && exact {
			link(it, to.TodoID)
		}
		if failed {
			it.Tier = record.TierAction
		}
		// Avoid duplicate supervision signal if assistant.inbox_signals is also enabled for this committed delivery.
		if committed && it.Agent.TodoID == to.TodoID && to.Last != "" {
			it.Agent.SignalUpTo(it.Count, to.Last)
		}
		b.Settle(w)
	})
	return w
}
