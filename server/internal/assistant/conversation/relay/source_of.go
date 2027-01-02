package relay

import "github.com/nwverse/persona/server/internal/proto"

// SourceOf is what a queued message counts as in the availability metrics (availability/availability.go): its message
// source's kind, or a notice when it has none.
func SourceOf(msg Message) string {
	if src := msg.Source(); src != nil {
		return src.Kind
	}
	return proto.SourceNotice
}
