package node

import (
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

func elicitationInteraction(in hookInput, ix *proto.Interaction) bool {
	return hooks.ElicitationInteraction(in, ix)
}

func elicitationOutput(ix proto.Interaction, res proto.Resolution) any {
	if res.Dismiss || (res.Action != "accept" && res.Action != "decline" && res.Action != "cancel") {
		return nil
	}
	out := map[string]any{"hookEventName": "Elicitation", "action": res.Action}
	if res.Action == "accept" && ix.Elicitation != nil && ix.Elicitation.Mode == "form" {
		content := res.Content
		if content == nil {
			content = map[string]any{}
		}
		out["content"] = content
	}
	return map[string]any{"hookSpecificOutput": out}
}
