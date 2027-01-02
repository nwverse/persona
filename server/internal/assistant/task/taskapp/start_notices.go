package taskapp

import (
	"cmp"
	"slices"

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
			Kind: assistantwire.LaunchNoticeNote, Original: droppedMode,
			Text: dispatchcap.StartOptionDroppedWarning(lang, dispatchcap.NoticeStartModeDroppedKey, launcher, droppedMode),
		})
	}
	if _, droppedEffort := dispatchcap.DroppedStartOptions("", effort); droppedEffort != "" && !models.StartTakesEffort(agent) {
		notices = append(notices, assistantwire.LaunchNoticeWire{
			Kind: assistantwire.LaunchNoticeNote, DroppedEffort: droppedEffort,
			Text: dispatchcap.StartOptionDroppedWarning(lang, dispatchcap.NoticeStartEffortDroppedKey, launcher, droppedEffort),
		})
	}
	return notices
}

// KeepStartNotices returns next's notices with the dropped-option notes of prev, an earlier resolution of the same start:
// resolving again no longer sees the dropped option. Each note is kept once, and only while the launcher is the same.
func KeepStartNotices(prev *assistantwire.ResolvedLaunchWire, next assistantwire.ResolvedLaunchWire) []assistantwire.LaunchNoticeWire {
	out := slices.Clip(next.Notices)
	if prev == nil || cmp.Or(prev.LegacyLauncher, prev.Runtime) != cmp.Or(next.LegacyLauncher, next.Runtime) {
		return out
	}
	for _, n := range prev.Notices {
		if n.Kind == assistantwire.LaunchNoticeNote && (n.Original != "" || n.DroppedEffort != "") && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
