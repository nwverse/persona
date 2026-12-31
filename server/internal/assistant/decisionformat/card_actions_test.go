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

	t.Run("recommended writable option with public URL renders primary open_url button", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
			{Label: "Pause for later"},
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			actions, note := CardActionsWithAppLink(lang, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
			if note != "" {
				t.Fatalf("%s: unexpected note %q when public URL is set", lang, note)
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

	t.Run("recommended writable option without public URL renders no button and plain note", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Apply writable fix", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Keep reading only"},
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			actions, note := CardActionsWithAppLink(lang, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
			if !strings.Contains(note, "1") || !strings.Contains(note, "Persona") {
				t.Fatalf("%s: note = %q, want option 1 and Persona guidance", lang, note)
			}
			for _, a := range actions {
				if v := buttonCallbackValue(a); v != nil && v["opt"] == options[0].Label {
					t.Fatalf("%s: rendered doomed callback button for writable recommendation: %v", lang, a)
				}
				if v := buttonCallbackValue(a); v != nil && v["a"] == "accept" && v["opt"] == nil && a["tag"] != "overflow" {
					t.Fatalf("%s: rendered doomed recommendation accept button: %v", lang, a)
				}
			}
			if v := buttonCallbackValue(actions[0]); v["opt"] != options[1].Label {
				t.Fatalf("%s: non-writable option 2 missing callback button: %v", lang, actions[0])
			}
		}
	})

	t.Run("numbered and overflow writable options never render callback or overflow items", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Keep reading only"},
			{Label: "Apply fix on box", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
			{Label: "Pause for later"},
			{Label: "Apply full fix on server", GrantsExecute: true, ExecutionPermission: writableOfferFixture()},
		}
		actions, note := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, []string{"decide_yourself"}, appURL)
		if note != "" {
			t.Fatalf("unexpected note %q with public URL", note)
		}
		raw, err := json.Marshal(actions)
		if err != nil {
			t.Fatal(err)
		}
		js := string(raw)
		if strings.Contains(js, options[1].Label) || strings.Contains(js, options[3].Label) {
			t.Fatalf("writable option labels leaked into callback payloads: %s", js)
		}
		var openCount, nonWritableCount int
		for _, a := range actions {
			if buttonBehaviorType(a) == "open_url" && buttonOpenURL(a) == appURL {
				openCount++
				continue
			}
			if a["tag"] == "overflow" {
				opts := a["options"].([]any)
				if len(opts) != 1 {
					t.Fatalf("overflow options = %v, want only decide_yourself", opts)
				}
				continue
			}
			nonWritableCount++
		}
		if openCount != 2 || nonWritableCount != 2 {
			t.Fatalf("openCount=%d nonWritableCount=%d, want 2 and 2; actions=%v", openCount, nonWritableCount, actions)
		}

		// Without a public URL, neither writable option renders a button or overflow entry, and both are named in the note.
		noURLActions, noURLNote := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, []string{"decide_yourself"}, "")
		if !strings.Contains(noURLNote, "2, 4") {
			t.Fatalf("noURLNote = %q, want option numbers 2, 4", noURLNote)
		}
		noURLRaw, err := json.Marshal(noURLActions)
		if err != nil {
			t.Fatal(err)
		}
		noURLJS := string(noURLRaw)
		if strings.Contains(noURLJS, options[1].Label) || strings.Contains(noURLJS, options[3].Label) {
			t.Fatalf("writable option labels leaked into no-URL callbacks: %s", noURLJS)
		}
		if err := botcard.ValidateOverflowActions(`{"schema":"2.0","body":{"elements":[]}}`); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("grants_execute without ExecutionPermission offer stays actionable", func(t *testing.T) {
		options := []assistantwire.TodoDecisionOption{
			{Label: "Proceed", GrantsExecute: true, ExecutionPermission: nil},
			{Label: "Hold"},
		}
		actions, note := CardActionsWithAppLink(i18n.En, todoID, options[0].Label, options, nil, "")
		if note != "" {
			t.Fatalf("unexpected note %q when no ExecutionPermission offer is attached", note)
		}
		if buttonBehaviorType(actions[0]) != "callback" {
			t.Fatalf("expected callback button when no offer requires app confirmation, got %v", actions[0])
		}
	})
}
