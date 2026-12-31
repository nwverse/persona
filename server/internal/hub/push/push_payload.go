package push

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	apnsMaxAlert = pushburst.APNSMaxAlert
)

func interactionPayloadAt(l i18n.Lang, ix proto.Interaction, machine, level string) map[string]any {
	return pushburst.InteractionPayloadAt(l, ix, machine, level)
}

func donePayloadIn(l i18n.Lang, machineID, machine, sessionID, title, text string) map[string]any {
	return pushburst.DonePayloadIn(l, machineID, machine, sessionID, title, text)
}

func decidePayloadIn(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo) map[string]any {
	return pushburst.DecidePayloadIn(owner, machineID, machine, sessionID, title, text, todo)
}

func cleanAlert(payload map[string]any) map[string]any { return pushburst.CleanAlert(payload) }
