package taskapp

import (
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// UnsupportedStartNotices records launch-receipt notes for a permission mode or effort the selected agent cannot
// take. Resolution drops those options instead of refusing; each unsupported value yields one note, mode first.
func UnsupportedStartNotices(lang i18n.Lang, launcher, agent, mode, effort string) []assistantwire.LaunchNoticeWire {
	var notices []assistantwire.LaunchNoticeWire
	if droppedMode, _ := dispatchcap.DroppedStartOptions(mode, ""); droppedMode != "" && !models.StartTakesModes(agent) {
		notices = append(notices, assistantwire.LaunchNoticeWire{
			Kind: "note",
			Text: dispatchcap.StartOptionDroppedWarning(lang, dispatchcap.NoticeStartModeDroppedKey, launcher, droppedMode),
		})
	}
	if _, droppedEffort := dispatchcap.DroppedStartOptions("", effort); droppedEffort != "" && !models.StartTakesEffort(agent) {
		notices = append(notices, assistantwire.LaunchNoticeWire{
			Kind: "note",
			Text: dispatchcap.StartOptionDroppedWarning(lang, dispatchcap.NoticeStartEffortDroppedKey, launcher, droppedEffort),
		})
	}
	return notices
}
