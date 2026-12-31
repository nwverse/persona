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
		{Label: "Keep the schedule open while the team checks the remaining dependency"},
		{Label: "Move the target date after everyone reviews the downstream changes"},
		{Label: "Ask the reviewer for an updated estimate before choosing a date"},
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

func writableOfferFixture() *assistantwire.TodoExecutionPermission {
	return &assistantwire.TodoExecutionPermission{
		Mode:         "default",
		Source:       "device",
		Revision:     "rev-1",
		Workspace:    "/code/app",
		AllowedModes: []string{"default"},
	}
}

func buttonBehaviorType(b botcard.Button) string {
	if len(b) == 0 {
		return ""
	}
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return ""
	}
	m, _ := bs[0].(map[string]any)
	t, _ := m["type"].(string)
	return t
}

func buttonOpenURL(b botcard.Button) string {
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return ""
	}
	m, _ := bs[0].(map[string]any)
	u, _ := m["default_url"].(string)
	return u
}

func buttonCallbackValue(b botcard.Button) map[string]any {
	bs, ok := b["behaviors"].([]any)
	if !ok || len(bs) == 0 {
		return nil
	}
	m, _ := bs[0].(map[string]any)
	v, _ := m["value"].(map[string]any)
	return v
}

func TestCardActionsWritableChoicesOpenInApp(t *testing.T) {
	const todoID = "todo-35967"
	const appURL = "https://hub.example/todos/todo-35967"

	buildCardJSON := func(t *testing.T, actions []botcard.Button, note string) string {
		t.Helper()
		c := botcard.NewCard("Decision", botcard.Orange, "")
		c.Buttons(actions...)
		if note != "" {
			c.Note(note)
		}
		js := c.JSON()
		if err := botcard.ValidateOverflowActions(js); err != nil {
			t.Fatalf("ValidateOverflowActions failed on real rendered card: %v\n%s", err, js)
		}
		return js
	}

	t.Run("recommended writable option with public URL renders one primary open_url button and no OK hint", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
			{Label: "Pause for later"},
		}
		if got := DecisionHintKey(options[0].Label, options); got != "" {
			t.Fatalf("DecisionHintKey = %q, want empty (no Reply OK hint)", got)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			actions, note, usedAppURL := CardActionsWithAppLink(lang, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
			if note != "" || !usedAppURL {
				t.Fatalf("%s: note=%q usedAppURL=%v, want empty note and usedAppURL=true", lang, note, usedAppURL)
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[0].Label) {
				t.Fatalf("%s: writable recommendation label leaked into card callbacks: %s", lang, js)
			}
			if len(actions) != 4 {
				t.Fatalf("%s: len(actions) = %d, want 4", lang, len(actions))
			}
			if actions[0]["type"] != botcard.Primary || buttonBehaviorType(actions[0]) != "open_url" || buttonOpenURL(actions[0]) != appURL {
				t.Fatalf("%s: recommended button = %v, want primary open_url to %s", lang, actions[0], appURL)
			}
			if v := buttonCallbackValue(actions[1]); v["opt"] != options[1].Label {
				t.Fatalf("%s: option 2 callback = %v, want %q", lang, v, options[1].Label)
			}
			if v := buttonCallbackValue(actions[2]); v["opt"] != options[2].Label {
				t.Fatalf("%s: option 3 callback = %v, want %q", lang, v, options[2].Label)
			}
			if actions[3]["tag"] != "overflow" {
				t.Fatalf("%s: last action = %v, want overflow", lang, actions[3])
			}
		}
	})

	t.Run("recommended writable option without public URL renders no button and everyday trilingual note", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
		}
		for _, tc := range []struct {
			lang      i18n.Lang
			wantParts []string
			ban       []string
		}{
			{i18n.En, []string{"1", "edit files", "Persona app"}, []string{"Writable execution", "execution mode"}},
			{i18n.ZhHans, []string{"1", "修改文件", "Persona App"}, []string{"可写执行", "执行模式"}},
			{i18n.Ja, []string{"1", "編集", "Personaアプリ", "ToDo"}, []string{"Persona アプリ", " ToDo "}},
		} {
			actions, note, usedAppURL := CardActionsWithAppLink(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
			if usedAppURL {
				t.Fatalf("%s: usedAppURL=true without public URL", tc.lang)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(note, part) {
					t.Fatalf("%s: note = %q, missing %q", tc.lang, note, part)
				}
			}
			for _, bad := range tc.ban {
				if strings.Contains(note, bad) {
					t.Fatalf("%s: note = %q, contains %q", tc.lang, note, bad)
				}
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[0].Label) {
				t.Fatalf("%s: writable recommendation leaked into callbacks: %s", tc.lang, js)
			}
			if v := buttonCallbackValue(actions[0]); v["opt"] != options[1].Label {
				t.Fatalf("%s: non-writable option 2 missing callback button: %v", tc.lang, actions[0])
			}
		}
	})

	t.Run("multiple writable options emit at most one app link button plus locale-separated note", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Keep reading only"},
			{Label: "Apply fix on box", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Pause for later"},
			{Label: "Apply full fix on server", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
		}
		for _, tc := range []struct {
			lang    i18n.Lang
			wantSep string
		}{
			{i18n.En, "2, 4"},
			{i18n.ZhHans, "2、4"},
			{i18n.Ja, "2、4"},
		} {
			actions, note, usedAppURL := CardActionsWithAppLink(tc.lang, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
			if !usedAppURL || !strings.Contains(note, tc.wantSep) {
				t.Fatalf("%s: usedAppURL=%v note=%q, want usedAppURL=true and %q", tc.lang, usedAppURL, note, tc.wantSep)
			}
			js := buildCardJSON(t, actions, note)
			if strings.Contains(js, options[1].Label) || strings.Contains(js, options[3].Label) {
				t.Fatalf("%s: writable option labels leaked into callback payloads: %s", tc.lang, js)
			}
			openCount := 0
			for _, a := range actions {
				if buttonBehaviorType(a) == "open_url" && buttonOpenURL(a) == appURL {
					openCount++
				}
				if a["tag"] == "overflow" {
					opts := a["options"].([]any)
					if len(opts) != 1 {
						t.Fatalf("%s: overflow options = %v, want only decide_yourself", tc.lang, opts)
					}
				}
			}
			if openCount != 1 {
				t.Fatalf("%s: openCount=%d, want exactly 1 deduplicated open_url button", tc.lang, openCount)
			}
		}

		noURLActions, noURLNote, used := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
		if used || !strings.Contains(noURLNote, "2, 4") {
			t.Fatalf("noURL used=%v note=%q, want false and '2, 4'", used, noURLNote)
		}
		noURLJS := buildCardJSON(t, noURLActions, noURLNote)
		if strings.Contains(noURLJS, options[1].Label) || strings.Contains(noURLJS, options[3].Label) {
			t.Fatalf("writable option labels leaked into no-URL callbacks: %s", noURLJS)
		}
	})

	t.Run("grants_execute with nil ExecutionPermission still requires in-app confirmation", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Proceed", GrantsExecute: true, ExecutionPermission: nil},
			{Label: "Hold"},
		}
		actions, note, used := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, nil, "")
		if used || !strings.Contains(note, "1") {
			t.Fatalf("expected in-app note for nil-offer GrantsExecute option, got used=%v note=%q", used, note)
		}
		if buttonBehaviorType(actions[0]) != "callback" || buttonCallbackValue(actions[0])["opt"] != "Hold" {
			t.Fatalf("expected only non-writable Hold callback button, got %v", actions)
		}
		buildCardJSON(t, actions, note)
	})

	t.Run("FeishuAcceptRefusal preserves already_handled for closed or mismatched rounds", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply fix", GrantsExecute: true, ExecutionPermission: nil},
			{Label: "Hold"},
		}
		if _, blocked := FeishuAcceptRefusal(i18n.En, true, true, true, true, "", "r1", "", "", "Apply fix", options); blocked {
			t.Fatal("closed round must not be intercepted as execution_confirm_in_app")
		}
		if _, blocked := FeishuAcceptRefusal(i18n.En, true, false, true, false, "", "r1", "", "", "Apply fix", options); blocked {
			t.Fatal("non-current card must not be intercepted")
		}
		if _, blocked := FeishuAcceptRefusal(i18n.En, true, false, true, false, "old-round", "new-round", "", "", "Apply fix", options); blocked {
			t.Fatal("mismatched briefing round must not be intercepted")
		}
		if msg, blocked := FeishuAcceptRefusal(i18n.En, true, false, true, true, "", "r1", "", "", "Apply fix", options); !blocked || !strings.Contains(msg, "Persona app") {
			t.Fatalf("open round writable choice = (%q, %v), want blocked with Persona app guidance", msg, blocked)
		}
		if msg, blocked := FeishuAcceptRefusal(i18n.En, true, false, true, false, "r1", "r1", "", "", "Apply fix", options); !blocked || !strings.Contains(msg, "Persona app") {
			t.Fatalf("matching briefing round writable choice = (%q, %v), want blocked", msg, blocked)
		}
	})
}
