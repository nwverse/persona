package cardpolicy

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// RelayCardSessionMissing reports err deterministically proves the reviewer session is gone (session_not_found/gone):
// CardSessionMissing for a failed relay send, which first excludes a send in doubt.
func RelayCardSessionMissing(err error) bool {
	if err == nil || supervisequeue.RelayInDoubt(err) {
		return false
	}
	code, coded := supervisequeue.ErrorCode(err)
	return CardSessionMissing(code, coded, err.Error())
}

// CardSessionMissing reports whether a relay error deterministically proves the card's
// reviewer session no longer exists (session_not_found / conversation gone). The caller
// first excludes in-doubt sends (the message may have landed); this pure classifier only
// reads the code and message text.
func CardSessionMissing(code string, coded bool, errMsg string) bool {
	if coded {
		switch code {
		case "session_not_found", "not_found", "session_gone", "conversation_deleted",
			proto.NotFoundSessionUnreadable, proto.NotFoundUnknownSession:
			return true
		}
	}
	low := strings.ToLower(errMsg)
	return strings.Contains(low, "session_not_found") ||
		strings.Contains(low, "session_gone") ||
		strings.Contains(low, "conversation_deleted")
}
