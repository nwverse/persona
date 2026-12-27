package taskapp

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// CodexRouteNoticeKey is the i18n key for the Codex effort terminal fallback notice.
const CodexRouteNoticeKey = "assistant-tasks.codex_effort_terminal"

// codexRouteFeedPrefix starts the feed ID of the notices earlier hubs stored, one per conversation and to-do.
const codexRouteFeedPrefix = "feed_codex_effort_"

// IsCodexRouteFeed reports whether a stored feed item is a Codex terminal fallback notice an earlier hub wrote, as a
// notice or as a progress report. The hub no longer writes any, and conversations leave the stored ones out.
func IsCodexRouteFeed(id, kind, ref string, body json.RawMessage) bool {
	if kind != "notice" {
		return IsLegacyCodexReportFeed(kind, ref, body)
	}
	if strings.HasPrefix(id, codexRouteFeedPrefix) {
		return true
	}
	var notice struct {
		Text string `json:"text"`
	}
	return ref != "" && json.Unmarshal(body, &notice) == nil && IsCodexRouteNoticeText(notice.Text)
}

// IsCodexRouteNoticeText reports whether text matches the hub's Codex terminal
// fallback notice in any supported language.
func IsCodexRouteNoticeText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return slices.ContainsFunc(i18n.Langs, func(lang i18n.Lang) bool {
		return trimmed == i18n.T(lang, CodexRouteNoticeKey)
	})
}

// IsCodexRouteProgress reports whether a progress record with kind and text is a
// legacy Codex terminal fallback notice previously stored in Supervision.Progress.
func IsCodexRouteProgress(kind, text string) bool {
	return kind == "progress" && IsCodexRouteNoticeText(text)
}

// IsLegacyCodexReportFeed reports whether a stored feed report item represents a
// legacy Codex terminal fallback notice that should be presented as a notice.
func IsLegacyCodexReportFeed(kind, ref string, body json.RawMessage) bool {
	if kind != "report" || ref == "" {
		return false
	}
	var report struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	return json.Unmarshal(body, &report) == nil && report.Kind == "progress" && IsCodexRouteNoticeText(report.Text)
}
