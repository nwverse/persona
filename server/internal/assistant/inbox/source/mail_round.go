package source

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MailBaselinesKey stores each mailbox's first-page baseline, last known UIDVALIDITY (#v) and generation (#e)
// after renumbering (#e). An old account-only entry remains its INBOX baseline.
const MailBaselinesKey = "inbox_mail_baselines"

// CollectMail applies a round's mail: each folder's latest page, then the full text of the new mail (the round's
// new items too: they are triaged on it) and of items collected before their text was read.
func (d *Desk) CollectMail(ctx context.Context, read *assistantwire.InboxMailRead) []ledger.Ref {
	d.book.ReadSource("mail", "邮箱")
	var changed []ledger.Ref
	for _, a := range read.Accounts {
		now := time.Now()
		changed = append(changed, d.Mail(a, a.Messages, now)...)
		changed = append(changed, d.SettleMailOffPage(ctx, a, now)...)
		for _, ask := range d.Bodies(a) {
			if d.ReadMailBody(ctx, a, ask) {
				changed = append(changed, ask.Ref())
			}
		}
	}
	d.SaveMailBaselines(ctx)
	return changed
}

// ReadMailBody reads the newest message's text. The hub reads it peeking: the mail stays unread.
func (d *Desk) ReadMailBody(ctx context.Context, a assistantwire.InboxMailAccount, ask BodyAsk) bool {
	var m assistantwire.InboxMailMessage
	ref := assistantwire.InboxMailRef{AccountID: a.ID, UID: ask.UID(), Mailbox: ask.Mailbox()}
	if err := d.host.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxMailBody, ref, &m); err != nil {
		d.host.Logf("inbox: read mail %s/%d: %v", a.Email, ask.UID(), err)
		return false
	}
	d.BodyRead(ask, a, m)
	return true
}

// LoadMailBaselines reads the mail accounts' baselines kept; false when the database could not be read.
func (d *Desk) LoadMailBaselines(ctx context.Context) bool {
	st := d.host.Store()
	if st == nil {
		return true
	}
	var kept map[string]uint32
	if _, err := st.Setting(ctx, MailBaselinesKey, &kept); err != nil {
		d.host.Logf("inbox: mail baselines: %v", err)
		return false
	}
	d.KnowBaselines(kept)
	return true
}

// SaveMailBaselines stores the baselines when a round set one; one that could not be written is tried again after the
// next round.
func (d *Desk) SaveMailBaselines(ctx context.Context) {
	kept, set := d.TakeBaselines()
	st := d.host.Store()
	if !set || st == nil {
		return
	}
	if err := st.PutSetting(ctx, MailBaselinesKey, kept); err != nil {
		d.host.Logf("inbox: mail baselines: %v", err)
		d.BaselinesUnsaved()
	}
}

// SettleMailOffPage settles account a's open mail items off the page a round just applied, at now.
//
//   - past the window (its newest mail older than Window): as a mail past the window on the page;
//   - else the hub is asked once a round which of their mails are still in the mailbox, read or not
//     (inbox.mail_flags, at most assistantwire.InboxMailFlagsMost of them, the longest unasked first): an item whose
//     mail is all read or gone is read elsewhere; one with an unread mail still there stays as it is, and so does
//     every item when the hub can't say.
//
// Both end in mailReadElsewhere: an item that needs the user (Needs you, an FYI conclusion waiting for Got it) is only
// marked read, as on the page.
func (d *Desk) SettleMailOffPage(ctx context.Context, a assistantwire.InboxMailAccount, now time.Time) []ledger.Ref {
	changed, asks := d.OffPage(a, now)
	if len(asks) == 0 {
		return changed
	}
	byBox := map[string][]uint32{}
	var boxes []string
	for _, ask := range asks {
		if _, ok := byBox[ask.Mailbox()]; !ok {
			boxes = append(boxes, ask.Mailbox())
		}
		byBox[ask.Mailbox()] = append(byBox[ask.Mailbox()], ask.UIDs()...)
	}
	state := map[string]map[uint32]bool{} // mailbox → uid → seen; a mailbox the hub could not say about is missing
	for _, box := range boxes {
		var flags assistantwire.InboxMailFlags
		err := d.host.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxMailFlagsMethod,
			assistantwire.InboxMailFlagsAsk{AccountID: a.ID, Mailbox: box, UIDs: byBox[box]}, &flags)
		if err != nil {
			d.host.Logf("inbox: mail %s off the page: %v", a.Email, err)
			continue
		}
		m := map[uint32]bool{}
		for _, uid := range flags.Seen {
			m[uid] = true
		}
		for _, uid := range flags.Unseen {
			m[uid] = false
		}
		state[box] = m
	}
	return append(changed, d.OffPageRead(asks, state, now)...)
}
