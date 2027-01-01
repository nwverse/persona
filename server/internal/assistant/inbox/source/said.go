package source

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
)

// SaidIn is what it received, by its chain's received entries.
func SaidIn(it *record.InboxItem) []knowledge.InboxSaid {
	var out []knowledge.InboxSaid
	from := it.StartedAt
	for _, e := range it.Chain {
		if e.Kind != record.ChainReceived {
			continue
		}
		for _, m := range e.Messages {
			sender, at, to := m.Sender, from, e.At
			if sender == "" {
				sender = e.Sender
			}
			if m.At != nil {
				at, to = *m.At, *m.At
			}
			out = append(out, knowledge.NewInboxSaid(sender, m.Text, at, to))
		}
		from = e.At
	}
	return out
}
