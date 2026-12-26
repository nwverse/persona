package outboundonce

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	cardTargetMaxRunes  = 120
	cardContentMaxRunes = 280
)

// CardDetails holds the context required to render an actionable privacy confirmation card
// showing destination, bounded content preview, and concrete privacy trigger reason.
type CardDetails struct {
	tool                string
	targetLabel         string
	summary             string
	text                string
	input               json.RawMessage
	space               string
	spaceKnown          bool
	spaceDefaultConfirm bool
	spaceHasHealthFloor bool
	floorCategories     []string
	matchedCategories   []string
	infoKnown           bool
}

func NewCardDetails(tool, targetLabel, summary, text string, input json.RawMessage, space string, spaceKnown, spaceDefaultConfirm, spaceHasHealthFloor bool, floorCategories, matchedCategories []string, infoKnown bool) CardDetails {
	return CardDetails{tool, targetLabel, summary, text, input, space, spaceKnown, spaceDefaultConfirm, spaceHasHealthFloor, floorCategories, matchedCategories, infoKnown}
}

// FormatTargetLabel builds a concise human-readable destination label from live session/machine names.
func FormatTargetLabel(sessionTitle, targetSession, machineName, targetMachine string) string {
	sess := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(sessionTitle)), 80)
	if sess == "" {
		sess = strings.TrimSpace(targetSession)
	}
	mach := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(machineName)), 40)
	if mach == "" {
		mach = strings.TrimSpace(targetMachine)
	}
	switch {
	case sess != "" && mach != "":
		return sess + " · " + mach
	case sess != "":
		return sess
	default:
		return mach
	}
}

// FormatCardSummary renders the full localized privacy confirmation card body containing:
//  1. Destination (never empty),
//  2. Bounded content or change preview, and
//  3. Privacy trigger reason (space policy, unregistered space, or matched categories).
func FormatCardSummary(l i18n.Lang, d CardDetails) string {
	head, body, _ := splitSummary(d.summary)
	dest := formatDestination(l, d.tool, d.targetLabel, head, d.input)
	content := formatContentPreview(l, d.tool, d.text, body, head, d.input)
	reason := formatPrivacyReason(l, d)

	details := strings.Join([]string{
		i18n.T(l, "assistant-health.outbound_destination", i18n.Args{"target": dest}),
		i18n.T(l, "assistant-health.outbound_content", i18n.Args{"content": content}),
		i18n.T(l, "assistant-health.outbound_reason", i18n.Args{"reason": reason}),
	}, "\n")

	if d.spaceHasHealthFloor {
		return i18n.T(l, "assistant-health.outbound", i18n.Args{"what": details})
	}
	return i18n.T(l, "assistant-health.sensitive_outbound", i18n.Args{"what": details})
}

// ReasonToken returns a non-sensitive enum token (never user text or custom slugs) describing
// why privacy confirmation was required, for interaction metadata and diagnostic logging.
func ReasonToken(d CardDetails) string {
	if !d.spaceKnown || !d.infoKnown {
		return "unknown_space"
	}
	if d.spaceDefaultConfirm {
		if len(d.floorCategories) > 0 {
			return "space_policy:" + strings.Join(d.floorCategories, ",")
		}
		return "space_policy"
	}
	if len(d.matchedCategories) > 0 {
		return "categories:" + strings.Join(d.matchedCategories, ",")
	}
	return "boundary"
}

func splitSummary(summary string) (head, body string, hasBody bool) {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" {
		return "", "", false
	}
	if h, b, ok := strings.Cut(trimmed, "\n\n"); ok {
		return strings.TrimSpace(h), strings.TrimSpace(b), true
	}
	return trimmed, "", false
}

func formatDestination(l i18n.Lang, tool, targetLabel, summaryHead string, input json.RawMessage) string {
	head := textfmt.Clip(textfmt.OneLine(summaryHead), cardTargetMaxRunes)
	label := textfmt.Clip(textfmt.OneLine(targetLabel), cardTargetMaxRunes)
	switch ClassifyTool(tool) {
	case ClassInternalTaskCreate(), ClassInternalTaskWrite():
		name := cmp.Or(head, label, TaskIDFromArgs(input))
		if name == "" {
			return i18n.T(l, "assistant-health.outbound_target_todo_unnamed")
		}
		return i18n.T(l, "assistant-health.outbound_target_todo", i18n.Args{"name": name})
	}

	switch tool {
	case "web_publish":
		name := stripAnyPrefix(head, "web_publish state_set:", "web_publish:")
		name = cmp.Or(name, head, label, tool)
		return i18n.T(l, "assistant-health.outbound_target_web_publish", i18n.Args{"name": name})
	case "page":
		name := cmp.Or(head, label, tool)
		return i18n.T(l, "assistant-health.outbound_target_page", i18n.Args{"name": name})
	case "schedule_routine", "cancel_followup", "pause_followup", "resume_followup", "delete_routine":
		name := cmp.Or(head, label, tool)
		return i18n.T(l, "assistant-health.outbound_target_schedule", i18n.Args{"name": name})
	case "agent_send", "agent_start", "agent_interrupt", "agent_modes", "agent_switch", "agents_switch", "a2a_send":
		name := chooseTargetName(label, head, tool)
		return i18n.T(l, "assistant-health.outbound_target_agent", i18n.Args{"name": name})
	case "conversation_send", "conversation_rename", "conversation_archive", "conversation_unarchive", "conversation_tags_set", "conversations_switch":
		name := chooseTargetName(label, head, tool)
		return i18n.T(l, "assistant-health.outbound_target_conversation", i18n.Args{"name": name})
	case "message_send":
		if name := cmp.Or(label, nonGeneric(head)); name != "" {
			return i18n.T(l, "assistant-health.outbound_target_message") + " · " + name
		}
		return i18n.T(l, "assistant-health.outbound_target_message")
	default:
		if name := cmp.Or(label, nonGeneric(head)); name != "" {
			return i18n.T(l, "assistant-health.outbound_target_other", i18n.Args{"tool": cmp.Or(tool, "outbound")}) + " · " + name
		}
		return i18n.T(l, "assistant-health.outbound_target_other", i18n.Args{"tool": cmp.Or(tool, "outbound")})
	}
}

func chooseTargetName(label, head, fallback string) string {
	if nonGeneric(head) != "" && (label == "" || strings.Contains(head, label)) {
		return head
	}
	return cmp.Or(label, nonGeneric(head), head, fallback)
}

func nonGeneric(s string) string {
	if strings.EqualFold(strings.TrimSpace(s), "summary") {
		return ""
	}
	return strings.TrimSpace(s)
}

func stripAnyPrefix(s string, prefixes ...string) string {
	for _, p := range prefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return strings.TrimSpace(rest)
		}
	}
	return s
}

func formatContentPreview(l i18n.Lang, tool, text, summaryBody, summaryHead string, input json.RawMessage) string {
	raw := strings.TrimSpace(NormalizeOutboundText(tool, text, input))
	if raw == "" {
		raw = strings.TrimSpace(summaryBody)
	}
	if raw == "" && (ClassifyTool(tool) == ClassInternalTaskCreate() || ClassifyTool(tool) == ClassInternalTaskWrite()) {
		raw = strings.TrimSpace(TaskWriteText(input))
	}
	if raw == "" {
		raw = strings.TrimSpace(summaryHead)
	}
	if raw == "" {
		return i18n.T(l, "assistant-health.outbound_content_empty")
	}
	return textfmt.Clip(textfmt.OneLine(raw), cardContentMaxRunes)
}

func formatPrivacyReason(l i18n.Lang, d CardDetails) string {
	if !d.spaceKnown || !d.infoKnown {
		return i18n.T(l, "assistant-health.outbound_reason_unknown_space")
	}
	if d.spaceDefaultConfirm {
		spaceName := cmp.Or(strings.TrimSpace(d.space), "default")
		if cats := localizedCategories(l, d.floorCategories); cats != "" {
			return i18n.T(l, "assistant-health.outbound_reason_space_default_categories", i18n.Args{"space": spaceName, "categories": cats})
		}
		return i18n.T(l, "assistant-health.outbound_reason_space_default", i18n.Args{"space": spaceName})
	}
	if cats := localizedCategories(l, d.matchedCategories); cats != "" {
		return i18n.T(l, "assistant-health.outbound_reason_categories", i18n.Args{"categories": cats})
	}
	return i18n.T(l, "assistant-health.outbound_reason_boundary")
}

func localizedCategories(l i18n.Lang, cats []string) string {
	if len(cats) == 0 {
		return ""
	}
	out := make([]string, 0, len(cats))
	for _, cat := range cats {
		key := "assistant-health.outbound_cat_" + cat
		label := i18n.T(l, key)
		if label == key || label == "" {
			label = cat
		}
		out = append(out, label)
	}
	sep := i18n.T(l, "assistant-health.outbound_cat_sep")
	if sep == "assistant-health.outbound_cat_sep" || sep == "" {
		sep = ", "
	}
	return strings.Join(out, sep)
}
