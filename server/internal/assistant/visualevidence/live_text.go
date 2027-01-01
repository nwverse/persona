package visualevidence

import (
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/i18n"
)

// LiveText says how far a task's work went out, from its delivery (delivery.go) or else its stage; "" when not known.
func LiveText(l i18n.Lang, st stages.TodoStage) string {
	if d := st.Delivery; d != nil {
		switch d.State {
		case stages.DeliveryLive:
			return i18n.T(l, "assistant-reports.live_live")
		case stages.DeliveryNone:
			return i18n.T(l, "assistant-reports.live_none")
		case stages.DeliveryPR, stages.DeliveryMerged, stages.DeliveryOff:
			return i18n.T(l, "assistant-reports.live_held_"+d.State)
		}
	}
	switch st.Stage {
	case "verify":
		return i18n.T(l, "assistant-reports.live_live")
	case "deploy":
		return i18n.T(l, "assistant-reports.live_unchecked")
	case "review":
		return i18n.T(l, "assistant-reports.live_held_pr")
	case "merge":
		return i18n.T(l, "assistant-reports.live_held_merged")
	}
	return ""
}
