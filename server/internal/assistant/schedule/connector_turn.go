package schedule

import (
	"context"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// InteractiveConnectorTurn checks live activity on both sides of the transcript
// read. A channel can send an ordinary-looking message into an existing main
// conversation without changing the stored origin of that conversation.
func (c *Component) InteractiveConnectorTurn(ctx context.Context, machine, session string) bool {
	if prior, ok := ctx.Value(turnProvenanceCtxKey{}).(cachedTurnProvenance); ok && prior.machine == machine && prior.session == session && prior.prov != TurnInteractive {
		return false
	}
	scheduled, err := c.scheduledSession(ctx, session)
	if err != nil || scheduled || c.recurringCallUnattended(ctx, machine, session) {
		return false
	}
	page, ok := c.readTurnOriginPage(ctx, machine, session)
	if !ok || !localConnectorTurn(page) {
		return false
	}
	return !c.IsUnattended(WithTurnProvenance(ctx, machine, session, TurnInteractive), machine, session)
}

func localConnectorTurn(page proto.TurnOriginPage) bool {
	if classifyTurnPage(page) != TurnInteractive {
		return false
	}
	_, items := splitLastTurn(page.Items)
	if origin := page.TurnOrigin; origin != nil {
		if channelMessage(*origin.Opening) {
			return false
		}
		items = origin.UserItems
	}
	for _, item := range items {
		if channelMessage(item) {
			return false
		}
	}
	return true
}

func channelMessage(item proto.Item) bool {
	return item.Role == "user" && channel.FromClientMsgID(item.ClientMsgID, []string{channel.Feishu, channel.LarkAgent}) != ""
}
