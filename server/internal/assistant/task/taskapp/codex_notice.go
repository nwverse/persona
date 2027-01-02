package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexRouteNoticeKey is the i18n key for the Codex effort terminal fallback notice.
const CodexRouteNoticeKey = feedwindow.CodexRouteNoticeKey

// DropCodexRouteNote is a task's reason line without the terminal fallback note, in any language, as
// placement.AppendWhyNote added it: the note tells of one attempt's route, and the next may take another.
func DropCodexRouteNote(why string) string {
	for _, lang := range i18n.Langs {
		note := "(" + i18n.T(lang, CodexRouteNoticeKey) + ")"
		why = strings.ReplaceAll(strings.ReplaceAll(why, " "+note, ""), note, "")
	}
	return strings.TrimSpace(why)
}

// IsCodexRouteProgress reports whether a progress record with kind and text is a
// legacy Codex terminal fallback notice previously stored in Supervision.Progress.
func IsCodexRouteProgress(kind, text string) bool {
	return kind == "progress" && feedwindow.IsCodexRouteNoticeText(text)
}

// StartWithCodexRoute runs start, calling asksInTerminal once when Codex falls back to a terminal its approvals and
// questions wait in: a note for the task, never a conversation row. plan and bypassPermissions starts never ask
// (enforce_readonly under another mode can); worker-spawned subagents (an empty todoID) are their parent's business.
// A typed pre-launch refusal is safe to retry; never replay an uncertain start. todoActive reports whether the
// to-do is still open without an endpoint; refused reports an effort-terminal refusal.
func StartWithCodexRoute(todoID, agent string, params map[string]any, start func() error, asksInTerminal func(), todoActive func() bool, refused func(error) bool) error {
	effort, _ := params["effort"].(string)
	if agent != "codex" || effort == "" || params["codex_effort_fallback"] == proto.CodexFallbackAnnounced {
		return start()
	}
	mode, _ := params["permission_mode"].(string)
	mode = strings.TrimSpace(mode)
	if mode == proto.ModeBypass {
		params["codex_effort_fallback"] = proto.CodexFallbackAnnounced
		return start()
	}
	// Without the parameter the node picks the same route and falls back in one call.
	if todoID == "" || mode == proto.ModePlan {
		return start()
	}
	params["codex_effort_fallback"] = proto.CodexFallbackNotify
	err := start()
	if !refused(err) || !todoActive() {
		return err
	}
	params["codex_effort_fallback"] = proto.CodexFallbackAnnounced
	asksInTerminal()
	return start()
}
