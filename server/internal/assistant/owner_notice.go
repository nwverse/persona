package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/proto"
)

// appendOwnerWaitingNotice is the tools.go hook: it appends the notice as a separate second text block without
// touching the first block's JSON. When there is no notice it returns result unchanged (same slice header and
// contents), preserving the byte-for-byte no-wait contract.
func appendOwnerWaitingNotice(result proto.ToolResult, sessionID string, s *Service) proto.ToolResult {
	if s == nil || s.a2aInTurn.Busy(sessionID) {
		// An outstanding claim must not clear the existing announcement marks.
		return result
	}
	notice := s.relays.TakeWaitingNotice(sessionID, time.Now().UTC(), func(m relay.Message) bool {
		once := relay.MessageID(sessionID, m)
		return s.a2aInTurn.HasMatching(sessionID, func(n a2ahop.Note) bool {
			return n.Conv != nil && a2ahop.MsgID(sessionID, *n.Conv) == once
		})
	})
	if notice == "" {
		return result
	}
	result.Content = append(result.Content, proto.TextResult(notice, false).Content...)
	return result
}
