package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// suggestFollow is the wire shape of one suggested follow-up.
type suggestFollow = assistantwire.TwinFollowInput

// parseSuggestFollow validates the suggested follow-up through its owner and maps a validation failure to the
// suggestion tool's existing error wording.
func parseSuggestFollow(f *suggestFollow, now time.Time) (*assistantwire.InboxFollow, error) {
	rec, err := inboxfollowadapt.ParseFollowInput(*f, instant.At(now))
	if err != nil {
		return nil, errSuggestion{err.Error()}
	}
	at := rec.CheckAt
	return &assistantwire.InboxFollow{Who: rec.Who, Next: rec.Next, CheckAt: &at, TargetKind: rec.TargetKind, TaskID: rec.TaskID, ExternalRef: rec.ExternalRef}, nil
}
