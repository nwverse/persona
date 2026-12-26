package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func personaCardsBotFeatures(t *testing.T, w *botWorld) map[string]any {
	t.Helper()
	code, out := w.do(t, "GET", "/api/v1/bots/feishu", "")
	if code != 200 {
		t.Fatalf("GET bot settings: %d, %v", code, out)
	}
	features, _ := out["features"].(map[string]any)
	return features
}

func TestBotPersonaCardsSettingDefaultOff(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	features := personaCardsBotFeatures(t, w)
	on, ok := features["persona_cards"].(bool)
	if !ok || on {
		t.Fatalf("default features = %v, want persona_cards present and off", features)
	}
	if features["cards"] != true || features["all_cards"] != false {
		t.Fatalf("default features = %v, want cards=true and all_cards=false preserved", features)
	}
}

func TestBotPersonaCardsSettingRoundTripAndReversible(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"features":{"persona_cards":true}}`, true},
		{`{"features":{"persona_cards":false}}`, false},
	} {
		if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", tc.body); code != 200 {
			t.Fatalf("PUT %s: %d, %v", tc.body, code, out)
		}
		features := personaCardsBotFeatures(t, w)
		if got, ok := features["persona_cards"].(bool); !ok || got != tc.want || features["main"] != true || features["cards"] != true || features["all_cards"] != false {
			t.Fatalf("after PUT %s: features = %v, want persona_cards %v and unrelated switches preserved", tc.body, features, tc.want)
		}
	}

	// Partial PUT touching another feature must preserve persona_cards=true.
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"persona_cards":true}}`); code != 200 {
		t.Fatalf("PUT enable persona_cards: %d, %v", code, out)
	}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"features":{"agents":true}}`); code != 200 {
		t.Fatalf("PUT partial agents: %d, %v", code, out)
	}
	features := personaCardsBotFeatures(t, w)
	if features["persona_cards"] != true || features["agents"] != true {
		t.Fatalf("after partial PUT agents=true: features = %v, want persona_cards=true preserved", features)
	}
}

// Settings persisted before persona_cards existed preserve both default and all_cards scopes
// while reading persona_cards as off until the owner opts in.
func TestBotSettingsSavedBeforePersonaCardsKeepExistingScope(t *testing.T) {
	needsLarkModule(t)
	for _, tc := range []struct {
		name     string
		allCards bool
	}{
		{name: "default driven scope", allCards: false},
		{name: "existing all_cards scope", allCards: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newBotWorld(t)
			w.pair(t)
			st := w.h.store.(*botStore)
			var saved FeishuBotSettings
			if ok, err := st.Setting(context.Background(), botSettingsKey, &saved); !ok || err != nil {
				t.Fatalf("read settings: ok %v, %v", ok, err)
			}
			raw, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			var loose map[string]any
			if err := json.Unmarshal(raw, &loose); err != nil {
				t.Fatal(err)
			}
			features, _ := loose["features"].(map[string]any)
			delete(features, "persona_cards")
			features["cards"] = true
			features["all_cards"] = tc.allCards
			if err := st.PutSetting(context.Background(), botSettingsKey, loose); err != nil {
				t.Fatal(err)
			}
			w.h.bots.mu.Lock()
			w.h.bots.loaded = false
			w.h.bots.mu.Unlock()
			got := personaCardsBotFeatures(t, w)
			if got["persona_cards"] != false || got["cards"] != true || got["all_cards"] != tc.allCards {
				t.Fatalf("settings saved before persona_cards: %v, want persona_cards=false cards=true all_cards=%v", got, tc.allCards)
			}
		})
	}
}

func TestChannelListIncludesPersonaCardsSetting(t *testing.T) {
	needsLarkModule(t)
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(l), func(t *testing.T) {
			w := newChannelWorld(t)
			raw, _ := json.Marshal(nil)
			out, ok, err := w.h.AppCall(i18n.With(context.Background(), l), assistantwire.AppCall{
				AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList, Params: raw,
			})
			if !ok || err != nil {
				t.Fatalf("channels.list: handled %v, %v", ok, err)
			}
			res := map[string]any{}
			_ = json.Unmarshal(out, &res)
			found := false
			for _, c := range res["channels"].([]any) {
				m := c.(map[string]any)
				if m["id"] != "feishu" {
					continue
				}
				for _, f := range m["features"].([]any) {
					fm := f.(map[string]any)
					if fm["id"] != "persona_cards" {
						continue
					}
					if fm["on"] != false || fm["title"] == "" || fm["title"] == "hub-channels.feature_persona_cards" || fm["description"] == "" {
						t.Fatalf("%s persona_cards setting = %v, want labelled and off", l, fm)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: persona_cards switch missing from channels.list", l)
			}
		})
	}
}

func TestConfigureFeishuAcceptsPersonaCardsSwitch(t *testing.T) {
	needsLarkModule(t)
	w := newBotWorld(t)
	w.pair(t)
	// Start with cards off to verify turning on persona_cards enables cards too.
	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"cards": false}); err != nil {
		t.Fatal(err)
	}
	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"persona_cards": true}); err != nil {
		t.Fatal(err)
	}
	features := personaCardsBotFeatures(t, w)
	if features["persona_cards"] != true || features["cards"] != true || features["all_cards"] != false {
		t.Fatalf("after configure persona_cards=true: %v", features)
	}
	// Turning persona_cards off leaves cards enabled.
	if err := w.h.configureFeishu(w.ctx, nil, map[string]bool{"persona_cards": false}); err != nil {
		t.Fatal(err)
	}
	features = personaCardsBotFeatures(t, w)
	if features["persona_cards"] != false || features["cards"] != true || features["all_cards"] != false {
		t.Fatalf("after configure persona_cards=false: %v", features)
	}
}
