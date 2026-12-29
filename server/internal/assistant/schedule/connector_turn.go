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
	// A cached refusal still applies. A cached interactive turn lacks the
	// channel markers needed for a grant, so verify the current page too.
	if kept, ok := ctx.Value(latestTurnCtxKey{}).(keptLatestTurn); ok && kept.machine == machine && kept.session == session && kept.turn.prov != TurnInteractive {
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
	// The page already proved interactive provenance. Recheck the live
	// conditions of IsUnattended without reading a different turn.
	return !c.recurringCallUnattended(ctx, machine, session)
}

func localConnectorTurn(page proto.TurnOriginPage) bool {
	prov, items := turnPageProvenance(page)
	if prov != TurnInteractive {
		return false
	}
	if origin := page.TurnOrigin; origin != nil && channelMessage(*origin.Opening) {
		return false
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
