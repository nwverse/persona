package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// replyPolicyHost connects the inbox's reply-policy gates to the assistant's model, fresh visibility check and hello.
type replyPolicyHost struct{ s *Service }

func (h replyPolicyHost) Complete(ctx context.Context, system, input string, maxTokens int) (string, error) {
	return h.s.inboxModelComplete(ctx, purposeTriage, system, input, maxTokens)
}
func (h replyPolicyHost) ItemAllowed(ctx context.Context, id string) (bool, error) {
	return h.s.inboxAccess().IDAllowed(ctx, id)
}
func (h replyPolicyHost) Hello(ctx context.Context) assistantwire.Hello { return h.s.hello(ctx) }
func (h replyPolicyHost) Logf(format string, args ...any)               { h.s.logf(format, args...) }

// replyPolicySuggestionErr is how a policy refusal reaches the suggestion tool: a retryable model-facing refusal with
// the same wording as before the gates moved to assist.
func replyPolicySuggestionErr(snap *record.InboxReplyPolicySnapshot, err error) error {
	if snap != nil && snap.Route != "" && snap.Route != assistantwire.ReplyRouteOwnerDraft {
		return errSuggestion{fmt.Sprintf("reply policy routed category %q to %q; an owner reply suggestion is not allowed", snap.Category, snap.Route)}
	}
	if err != nil {
		return errSuggestion{fmt.Sprintf("reply policy blocked this owner reply suggestion: %v", err)}
	}
	return errSuggestion{"reply policy blocked this owner reply suggestion"}
}

var _ assist.ReplyPolicyHost = replyPolicyHost{}
