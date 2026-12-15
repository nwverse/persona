package decisionformat

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestCardActionsNumberedChoicesPreserveOriginalLabels(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{
		{Label: "Proceed with the proposed schedule after confirming the dependency"},
		{Label: "Review the proposed schedule with the team and wait for the dependency"},
		{Label: "Review the proposed schedule with the team and move the target date"},
		{Label: "Review the proposed schedule with the team and request a new estimate"},
	}
	for _, tc := range []struct {
		lang   i18n.Lang
		prefix string
	}{
		{i18n.En, "Option "},
		{i18n.ZhHans, "选项 "},
		{i18n.Ja, "選択肢 "},
	} {
		t.Run(string(tc.lang), func(t *testing.T) {
			const todoID = "example-todo"
			actions := CardActions(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"})
			if len(actions) != 4 || actions[0]["type"] != botcard.Primary || actions[3]["tag"] != "overflow" {
				t.Fatalf("want a recommendation, two choice buttons and overflow, got %v", actions)
			}
			for i, option := range options[1:] {
				button := actions[i+1]
				value := button["behaviors"].([]any)[0].(map[string]any)["value"]
				event := map[string]any{"tag": button["tag"], "value": value}
				caption := button["text"]
				if button["tag"] == "overflow" {
					item := button["options"].([]any)[0].(map[string]any)
					caption, event["option"] = item["text"], item["value"]
				}
				if got, want := caption.(assistantwire.BotCardText).Content, tc.prefix+strconv.Itoa(i+2); got != want {
					t.Errorf("caption = %q, want %q", got, want)
				}
				row := CardOptionLine(tc.lang, i+1, option.Label, "Follow-up", false)
				if !strings.HasPrefix(row, tc.prefix+strconv.Itoa(i+2)) || !strings.Contains(row, option.Label) {
					t.Errorf("row does not identify the action and preserve the choice: %q", row)
				}
				raw, err := json.Marshal(map[string]any{"action": event})
				if err != nil {
					t.Fatal(err)
				}
				var callback botcard.CardAction
				if err := json.Unmarshal(raw, &callback); err != nil {
					t.Fatal(err)
				}
				if callback.Str("a") != "accept" || callback.Str("id") != todoID || callback.Str("opt") != option.Label {
					t.Errorf("callback = %v, want accept for %q", callback.Action.Value, option.Label)
				}
			}
		})
	}
}
