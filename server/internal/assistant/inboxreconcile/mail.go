package inboxreconcile

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MailBaseline tracks read-on-arrival only. The archive checkpoint and
// the Inbox have different consumers and never advance one another.
func MailBaseline(baselines map[string]uint32, key string, f assistantwire.InboxMailFolder) (baseline uint32, since bool, generation uint32, changed bool) {
	validity := baselines[key+"#v"]
	renumbered := false
	if f.UIDValidity != 0 && validity != f.UIDValidity {
		baselines[key+"#v"] = f.UIDValidity
		changed = true
		if validity != 0 {
			renumbered = true
			baselines[key+"#e"]++
		}
	}
	generation = baselines[key+"#e"]
	var newest uint32
	for _, m := range f.Messages {
		newest = max(newest, m.UID)
	}
	baseline, since = baselines[key]
	if since && !renumbered && (newest >= baseline || validity != 0 && f.UIDValidity != 0) {
		return baseline, true, generation, changed
	}
	// When either validity is unknown (including an upgrade), retain the original lower-page heuristic.
	baselines[key] = newest
	return newest, false, generation, true
}

// An IMAP UID identifies a message only within its generation. Persist the
// identities of all messages admitted to a thread, including ones no longer
// on its current page. Message-ID is preferred, with a content fingerprint
// for mail lacking one. Never use a bare UID across generations.
func mailReceipt(m assistantwire.InboxMailSummary) string {
	if m.MessageID != "" {
		return "id:" + m.MessageID
	}
	return fmt.Sprintf("hash:%x", sha256.Sum256([]byte(m.From.Email+"\x00"+m.Date+"\x00"+m.Subject+"\x00"+m.Snippet)))
}

// IndexMail includes the last Message-ID of items stored before receipts.
func IndexMail(index map[string]bool, receipts []string, legacy string) {
	if legacy != "" {
		index["id:"+legacy] = true
	}
	for _, key := range receipts {
		index[key] = true
	}
}

func RememberMail(receipts []string, legacy string, msgs []assistantwire.InboxMailSummary) []string {
	keys := make(map[string]bool)
	IndexMail(keys, receipts, legacy)
	for _, m := range msgs {
		keys[mailReceipt(m)] = true
	}
	return slices.Sorted(maps.Keys(keys))
}

// WithoutMailReplays keeps the source page intact for the other readers.
func WithoutMailReplays(msgs []assistantwire.InboxMailSummary, previous map[string]bool) []assistantwire.InboxMailSummary {
	if len(previous) == 0 {
		return msgs
	}
	return slices.DeleteFunc(slices.Clone(msgs), func(m assistantwire.InboxMailSummary) bool { return previous[mailReceipt(m)] })
}
