package decisionformat

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// OptionNeedsInAppConfirm reports whether a decision option grants writable
// execution that must be confirmed with an explicit execution mode in the
// Persona app (#35900, #35967).
func OptionNeedsInAppConfirm(option assistantwire.TodoDecisionOption) bool {
	return option.GrantsExecute && option.ExecutionPermission != nil
}

// CardActions builds Feishu decision actions using the numbers in the card's
// option list. Callbacks retain the original choice label.
func CardActions(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string) []botcard.Button {
	buttons, _ := CardActionsWithAppLink(l, todoID, recommend, options, responses, "")
	return buttons
}

// CardActionsWithAppLink builds Feishu decision actions using the numbers in
// the card's option list. Options requiring writable execution confirmation are
// never rendered as callback buttons or overflow menu callbacks: when appURL is
// a valid web link to the to-do, they open that page in the Persona app; when
// no public address is configured, they are omitted and returned in a plain
// localized note directing the owner to confirm in the app.
func CardActionsWithAppLink(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string, appURL string) ([]botcard.Button, string) {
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

	var buttons []botcard.Button
	var inAppButtons []botcard.Button
	var inAppNums []string
	var menu []botcard.MenuItem

	if recommend != "" {
		if recNeedsApp {
			if hasURL {
				btn := botcard.PageBtn(i18n.T(l, "assistant-reports.decision_confirm_in_app_button"), validURL)
				btn["type"] = botcard.Primary
				buttons = append(buttons, btn)
			} else {
				inAppNums = append(inAppNums, strconv.Itoa(recIndex+1))
			}
		} else {
			buttons = append(buttons, botcard.Btn(i18n.T(l, "assistant-reports.verdict_take"), botcard.Primary, map[string]any{"a": "accept", "id": todoID}))
		}
	}

	for i, option := range options {
		if i == 0 && recommend != "" && option.Label == recommend {
			continue
		}
		if OptionNeedsInAppConfirm(option) {
			if i == recIndex && recNeedsApp {
				continue
			}
			if hasURL {
				label := i18n.T(l, "assistant-reports.decision_option_in_app", i18n.Args{"n": i + 1})
				inAppButtons = append(inAppButtons, botcard.PageBtn(label, validURL))
			} else {
				inAppNums = append(inAppNums, strconv.Itoa(i+1))
			}
			continue
		}
		label := i18n.T(l, "assistant-reports.decision_pick_option", i18n.Args{"n": i + 1})
		if len(buttons) < 3 {
			buttons = append(buttons, botcard.Btn(label, botcard.Default, map[string]any{"a": "accept", "id": todoID, "opt": option.Label}))
			continue
		}
		menu = append(menu, botcard.MenuItem{Label: label, Value: map[string]any{"opt": option.Label}})
	}
	for _, response := range responses {
		menu = append(menu, botcard.MenuItem{Label: i18n.T(l, "assistant-reports.decision_response_"+response), Value: map[string]any{"resp": response}})
	}
	buttons = append(buttons, inAppButtons...)
	buttons = append(buttons, botcard.Overflow(map[string]any{"a": "accept", "id": todoID}, menu...))

	var note string
	if len(inAppNums) > 0 {
		note = i18n.T(l, "assistant-reports.decision_option_in_app_note", i18n.Args{"options": strings.Join(inAppNums, ", ")})
	}
	return buttons, note
}
