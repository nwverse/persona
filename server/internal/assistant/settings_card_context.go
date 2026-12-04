package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A setting's approval card says, under the change itself, which setting it is, why the assistant asks and in whose
// words, and whether it can be undone (docs/assistant/assistant.md "Setting cards"). It goes in the card's Summary,
// the text every client already shows, so an app that predates it shows it too. persona_settings takes the reason and
// the owner's words as optional inputs (reason, user_quote); a card without them says no reason was given.

// settingContextMost is the most of a reason or a quote a card shows, in characters.
const settingContextMost = 300

type settingCardContextKey struct{}

type settingCardContext struct{ reason, quote string }

// withSettingCardContext is ctx carrying what persona_settings was told about why it changes a setting.
func withSettingCardContext(ctx context.Context, reason, quote string) context.Context {
	return context.WithValue(ctx, settingCardContextKey{}, settingCardContext{reason: cleanContextLine(reason), quote: cleanContextLine(quote)})
}

// cleanContextLine is s on one line, trimmed and cut to settingContextMost characters.
func cleanContextLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > settingContextMost {
		s = string(r[:settingContextMost]) + "…"
	}
	return s
}

// settingCardContextText is what a setting's card shows under the change, in l: the setting (title and key), the reason
// and the owner's words when given (never on a sensitive setting's card: they could carry what it redacts), and
// whether it can be undone. It starts with a blank line.
func settingCardContextText(ctx context.Context, l i18n.Lang, title, key string, class proto.DecisionClass, sensitive bool) string {
	c, _ := ctx.Value(settingCardContextKey{}).(settingCardContext)
	lines := []string{i18n.T(l, "assistant-settings_tool.card_context_setting", i18n.Args{"title": title, "key": key})}
	switch {
	case sensitive:
	case c.reason == "" && c.quote == "":
		lines = append(lines, i18n.T(l, "assistant-settings_tool.card_context_no_reason"))
	default:
		if c.reason != "" {
			lines = append(lines, i18n.T(l, "assistant-settings_tool.card_context_reason", i18n.Args{"reason": c.reason}))
		}
		if c.quote != "" {
			lines = append(lines, i18n.T(l, "assistant-settings_tool.card_context_quote", i18n.Args{"quote": c.quote}))
		}
	}
	undo := "assistant-settings_tool.card_context_undo"
	if class == proto.DecisionIrreversible {
		undo = "assistant-settings_tool.card_context_no_undo"
	}
	lines = append(lines, i18n.T(l, undo))
	return "\n\n" + strings.Join(lines, "\n")
}
