package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func waitNeedsYouIdle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the inbox count teller to finish", func() bool {
		s.inbox.countMu.Lock()
		defer s.inbox.countMu.Unlock()
		return !s.inbox.counting.telling
	})
}

// speak has b write for people in lang, whatever the user's language is.
func speak(b *inboxBook, lang i18n.Lang) { b.core = inboxSpeaking{b.core, lang} }

type inboxSpeaking struct {
	inboxCore
	lang i18n.Lang
}

func (c inboxSpeaking) Lang() i18n.Lang { return c.lang }

// newHeldInbox is a book held for good, for a test that calls what runs under the hold and nothing that takes it.
func newHeldInbox() *inboxBook {
	b := newInbox()
	b.mu.Lock()
	return b
}
