package decisionformat

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// OptionNeedsInAppConfirm reports whether a decision option grants writable
// execution and therefore must be confirmed in the Persona app (#35900, #35967),
// regardless of whether an ExecutionPermission offer is attached.
func OptionNeedsInAppConfirm(option assistantwire.TodoDecisionOption) bool {
	return option.GrantsExecute
}

// RecommendNeedsInAppConfirm reports whether the recommended option requires
// in-app confirmation.
func RecommendNeedsInAppConfirm(recommend string, options []assistantwire.TodoDecisionOption) bool {
	recommend = strings.TrimSpace(recommend)
	if recommend == "" {
		return false
	}
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool {
		return strings.TrimSpace(o.Label) == recommend && OptionNeedsInAppConfirm(o)
	})
}

// ChoiceNeedsInAppConfirm reports whether the selected option (or the
// recommended option when opt is empty) requires in-app confirmation.
func ChoiceNeedsInAppConfirm(opt, recommend string, options []assistantwire.TodoDecisionOption) bool {
	selected := strings.TrimSpace(opt)
	if selected == "" {
		selected = strings.TrimSpace(recommend)
	}
	if selected == "" {
		return false
	}
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool {
		return strings.TrimSpace(o.Label) == selected && OptionNeedsInAppConfirm(o)
	})
}

// FeishuAcceptRefusal returns the localized in-app confirmation message when a
// Feishu decision callback targets an open round's writable-execution choice.
// Closed or mismatched rounds return ok=false so callers keep already_handled.
func FeishuAcceptRefusal(l i18n.Lang, hasAsk, accepted, isDecision, currentCard bool, askedAt, askRound, resp, opt, recommend string, options []assistantwire.TodoDecisionOption) (string, bool) {
	if !hasAsk || accepted || !isDecision || strings.TrimSpace(resp) != "" {
		return "", false
	}
	if askedAt != "" {
		if askedAt != askRound {
			return "", false
		}
	} else if !currentCard {
		return "", false
	}
	if !ChoiceNeedsInAppConfirm(opt, recommend, options) {
		return "", false
	}
	return i18n.T(l, "assistant-reports.execution_confirm_in_app"), true
}

// DecisionHintKey returns the footer reply-hint key for an open decision card.
// When the recommended option requires in-app confirmation, no "reply OK" hint
// is returned.
func DecisionHintKey(recommend string, options []assistantwire.TodoDecisionOption) string {
	if recommend == "" {
		return "assistant-reports.verdict_decide_hint_none"
	}
	if RecommendNeedsInAppConfirm(recommend, options) {
		return ""
	}
	return "assistant-reports.verdict_decide_hint"
}

func optionListSeparator(l i18n.Lang) string {
	if l == i18n.ZhHans || l == i18n.Ja {
		return "、"
	}
	return ", "
}

// CardActions builds Feishu decision actions using the numbers in the card's
// option list. Callbacks retain the original choice label.
func CardActions(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string) []botcard.Button {
	buttons, _, _ := CardActionsWithAppLink(l, todoID, recommend, options, responses, "")
	return buttons
}

// CardActionsWithAppLink builds Feishu decision actions using the numbers in
// the card's option list. Options requiring writable execution confirmation are
// never rendered as callback buttons or overflow menu callbacks: when appURL is
// a valid web link to the to-do, at most one open_url link button is emitted
// (and usedAppURL is true so callers can avoid duplicating the same link). When
// multiple options require in-app confirmation or no public address is
// configured, a plain localized note lists the affected option numbers.
func CardActionsWithAppLink(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string, appURL string) (buttons []botcard.Button, note string, usedAppURL bool) {
	validURL, hasURL := botcard.NormalizeVisualURL(strings.TrimSpace(appURL))
	recIndex := -1
	recNeedsApp := false
	if recommend != "" {
		for i, option := range options {
			if option.Label == recommend {
				recIndex = i
				recNeedsApp = OptionNeedsInAppConfirm(option)
				break
			}
		}
	}

	var inAppNums []string
	var menu []botcard.MenuItem
	// Track occupied button slots (including omitted recommended/writable choices)
	// so non-writable options keep predictable button-vs-overflow positions.
	slots := 0

	if recommend != "" {
		slots = 1
		if recNeedsApp {
			if recIndex >= 0 {
				inAppNums = append(inAppNums, strconv.Itoa(recIndex+1))
			}
			if hasURL {
				btn := botcard.PageBtn(i18n.T(l, "assistant-reports.decision_confirm_in_app_button"), validURL)
				btn["type"] = botcard.Primary
				buttons = append(buttons, btn)
				usedAppURL = true
			}
		} else {
			buttons = append(buttons, botcard.Btn(i18n.T(l, "assistant-reports.verdict_take"), botcard.Primary, map[string]any{"a": "accept", "id": todoID}))
		}
	}

	for i, option := range options {
		if i == 0 && recommend != "" && option.Label == recommend {
			continue
		}
		if i == recIndex && recNeedsApp {
			continue
		}
		if OptionNeedsInAppConfirm(option) {
			inAppNums = append(inAppNums, strconv.Itoa(i+1))
			slots++
			continue
		}
		label := i18n.T(l, "assistant-reports.decision_pick_option", i18n.Args{"n": i + 1})
		if slots < 3 {
			buttons = append(buttons, botcard.Btn(label, botcard.Default, map[string]any{"a": "accept", "id": todoID, "opt": option.Label}))
		} else {
			menu = append(menu, botcard.MenuItem{Label: label, Value: map[string]any{"opt": option.Label}})
		}
		slots++
	}
	for _, response := range responses {
		menu = append(menu, botcard.MenuItem{Label: i18n.T(l, "assistant-reports.decision_response_"+response), Value: map[string]any{"resp": response}})
	}
	if !usedAppURL && len(inAppNums) > 0 && hasURL {
		btnLabel := i18n.T(l, "assistant-reports.decision_confirm_in_app_button")
		if len(inAppNums) == 1 {
			btnLabel = i18n.T(l, "assistant-reports.decision_option_in_app", i18n.Args{"n": inAppNums[0]})
		}
		buttons = append(buttons, botcard.PageBtn(btnLabel, validURL))
		usedAppURL = true
	}
	buttons = append(buttons, botcard.Overflow(map[string]any{"a": "accept", "id": todoID}, menu...))

	if len(inAppNums) > 0 && (!hasURL || len(inAppNums) > 1) {
		note = i18n.T(l, "assistant-reports.decision_option_in_app_note", i18n.Args{"options": strings.Join(inAppNums, optionListSeparator(l))})
	}
	return buttons, note, usedAppURL
}
