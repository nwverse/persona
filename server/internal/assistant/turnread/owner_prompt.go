package turnread

import (
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// hookClockSkew tolerates clock differences between the node's transcript timestamps and the time of a hook.
const hookClockSkew = 5 * time.Second

// OwnerPrompted judges, by a session's latest items, whose prompt a UserPromptSubmit hook at hookAt told of. The hook
// fires before its prompt is appended to the transcript, and a spooled one can arrive several turns later, so a line
// older than the hook (minus clock skew) belongs to another prompt and says nothing of this one. seen: a line since the
// hook was read; without one the caller goes by the node's word.
//
// Every user input since the hook counts (words, pictures or files), as another session can write into the same turn,
// or into the same line of it (a batch of messages): one input of the owner's is their prompt, inputs of others alone
// are not. An input is another's when it names its sender (From: a Claude session's message, another Agent's), whatever
// its words quote (#41246), or when it carries the provenance of a relay, a side conversation, an automated run or a
// notice. The owner's own protected paste of one of those stays theirs.
func OwnerPrompted(items []proto.Item, hookAt time.Time) (owner, seen bool) {
	_, last := SplitLastTurn(items)
	for _, it := range last {
		if !isUserInput(it) || it.TS.Before(hookAt.Add(-hookClockSkew)) {
			continue
		}
		seen = true
		if it.From == "" && ownInput(it) {
			return true, true
		}
	}
	return false, seen
}

// ownInput: a user input with no sender named carries no other provenance than the owner's.
func ownInput(it proto.Item) bool {
	if it.Kind == proto.KindImage {
		if src := prompts.ItemSource(it); src != nil && src.Kind != "" {
			return false
		}
		return it.Injected == nil && !it.Wake && !it.SupervisionUser
	}
	if prompts.UserAuthoredContext(it.Text) {
		return true
	}
	if src := prompts.ItemSource(it); src != nil && src.Kind != "" {
		return false
	}
	return !prompts.IsSideConversation(it.Text) && prompts.ParseInjected(it.Text) == nil && prompts.ParseRelaySource(it.Text) == nil
}
