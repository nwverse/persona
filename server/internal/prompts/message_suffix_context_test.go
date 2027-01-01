package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestMessageAttachmentAndUnsupportedSuffixesAreStructured(t *testing.T) {
	const question = "Inspect alpha-gateway"
	const filePath = "/tmp/example-node/alpha-gateway/notes.txt"

	t.Run("bot attachments", func(t *testing.T) {
		rendered := RenderBotMessage(BotMessage{
			Language: "English",
			Text:     question,
			Files:    []string{filePath},
		})
		if !strings.Contains(rendered, `<persona-context kind="skill-instructions">`) ||
			!strings.Contains(rendered, "</persona-context>") {
			t.Fatalf("attachment suffix is not wrapped in a context block:\n%s", rendered)
		}
		if got := compat.StripSystemEnvelope(rendered); got != question {
			t.Fatalf("cleaned bot message = %q, want %q\nrendered:\n%s", got, question, rendered)
		}
	})

	t.Run("channel attachments and unsupported items", func(t *testing.T) {
		rendered := RenderChannelMessage(ChannelMessage{
			Language:    "English",
			Name:        "WeChat",
			Text:        question,
			Files:       []string{filePath},
			Unsupported: []string{"a video"},
		})
		for _, marker := range []string{
			`<persona-context kind="skill-instructions">`,
			`<persona-context kind="skill-instructions">`,
			"</persona-context>",
		} {
			if !strings.Contains(rendered, marker) {
				t.Fatalf("rendered channel message misses %q:\n%s", marker, rendered)
			}
		}
		if got := compat.StripSystemEnvelope(rendered); got != question {
			t.Fatalf("cleaned channel message = %q, want %q\nrendered:\n%s", got, question, rendered)
		}
	})

	t.Run("public mention attachments and unsupported items", func(t *testing.T) {
		for _, language := range []string{"English", "日本語", ""} {
			rendered := RenderChannelMessage(ChannelMessage{
				Public:      true,
				Language:    language,
				Name:        "Example Chat",
				Text:        question,
				Files:       []string{filePath},
				Unsupported: []string{"a video"},
			})
			for _, marker := range []string{
				`<persona-context kind="skill-instructions">`,
				`<persona-context kind="skill-instructions">`,
				"</persona-context>",
			} {
				if !strings.Contains(rendered, marker) {
					t.Fatalf("language %q mention misses %q:\n%s", language, marker, rendered)
				}
			}
			if got := compat.StripSystemEnvelope(rendered); got != question {
				t.Fatalf("language %q cleaned mention = %q, want %q\nrendered:\n%s", language, got, question, rendered)
			}
		}
	})
}
