package assistant

import (
	"context"
	"sort"

	"github.com/nwverse/persona/server/internal/assistant/translatesegment"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The inbox's side of translation (inbox_translate.go): what translation reads and writes of the inbox's book, each
// under the book's lock — the background pass that translates new mail into its item before it is opened, the
// translation an item keeps of a mail, and a mail folder's generation, which keys a mail's translation in the cache.

type InboxTranslation = assistantwire.InboxTranslation

func foreignScript(text, target string) bool { return translatesegment.ForeignScript(text, target) }

type translateJob struct {
	it      *InboxItem
	target  string
	account string
	mailbox string
	uid     uint32
	last    string
}

// translateInbox translates what needs it, in the background, one pass at a time.
func (s *Service) translateInbox(ctx context.Context) {
	// Like triageInbox: the pass outlives the caller, since a pull to refresh answers before it is done.
	ctx = context.WithoutCancel(ctx)
	cfg := s.inboxConfig(ctx)
	targets := cfg.Translate
	if len(targets) == 0 {
		return
	}
	fingerprint, err := s.translateFingerprint(ctx)
	b := &s.inbox
	if err != nil || !b.translating.TryLock() {
		return
	}
	b.mu.Lock()
	var jobs []translateJob
	for _, it := range b.items {
		if it.Mail == nil || !it.open() || len(it.Mail.UIDs) == 0 || it.BodyOf != it.Last {
			continue
		}
		for _, t := range targets {
			if have := it.Translations[t]; have != nil && have.Of == it.Last && have.ModelFingerprint == fingerprint {
				continue
			}
			if !foreignScript(it.Title+"\n"+it.Preview, t) {
				continue
			}
			jobs = append(jobs, translateJob{it, t, it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[len(it.Mail.UIDs)-1], it.Last})
		}
	}
	b.mu.Unlock()
	if len(jobs) == 0 {
		b.translating.Unlock()
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].it.UpdatedAt.After(jobs[j].it.UpdatedAt) }) // newest first
	go func() {
		defer b.translating.Unlock()
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, j.it)
			if visibilityErr != nil {
				s.logf("inbox: translate %s: chat visibility: %v", j.it.ID, visibilityErr)
				return
			}
			if !allowed {
				continue
			}
			t, err := s.translateMailFresh(ctx, assistantwire.InboxMailRef{AccountID: j.account, UID: j.uid, Mailbox: j.mailbox}, j.target, fingerprint)
			if err != nil {
				if paused, _ := modelPaused(err); paused { // the rest wait for the next pass
					return
				}
				s.logf("inbox: translate %s into %s: %v", j.it.ID, j.target, err)
				continue
			}
			b.mu.Lock()
			if j.it.Last != j.last { // new mail in the thread meanwhile: the next pass
				b.mu.Unlock()
				continue
			}
			w := beginWrite(j.it)
			if j.it.Translations == nil {
				j.it.Translations = map[string]*InboxTranslation{}
			}
			j.it.Translations[j.target] = &InboxTranslation{Subject: t.Subject, Preview: clip(oneLine(t.Text), 200), Text: t.Text,
				Clipped: t.Clipped, Of: j.last, ModelFingerprint: t.ModelFingerprint}
			b.settle(w)
			b.mu.Unlock()
			// Undone (#4981), the item holds what its row does: the next pass makes this one again, from the cache.
			s.saveWrites(ctx, []*inboxWrite{w}, "its translation")
		}
	}()
}

// storedMailTranslation is the translation an inbox item keeps of this mail, made by the model fingerprint names.
func (s *Service) storedMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (mailTranslation, bool) {
	if s.inboxReady(ctx) != nil {
		return mailTranslation{}, false
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	folder := assistantwire.MailFolderKey(ref.AccountID, ref.Mailbox)
	for _, it := range b.items {
		m := it.Mail
		if m == nil || m.folderKey() != folder || len(m.UIDs) == 0 || m.UIDs[len(m.UIDs)-1] != ref.UID {
			continue
		}
		if t := it.Translations[target]; t != nil && t.Of == it.Last && t.Text != "" && t.ModelFingerprint == fingerprint {
			return mailTranslation{Subject: t.Subject, Text: t.Text, Clipped: t.Clipped, ModelFingerprint: fingerprint}, true
		}
	}
	return mailTranslation{}, false
}

// mailGeneration is folder's generation: it goes up each time the server renumbers the folder's messages (a new
// UIDVALIDITY, inbox_mail.go), so a translation kept by a message's UID is never another message's.
func (s *Service) mailGeneration(folder string) uint32 {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mailBaselines[folder+"#e"]
}
