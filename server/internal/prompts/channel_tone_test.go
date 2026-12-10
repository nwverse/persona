package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A public mention's tone card is one context block of its own right after the public caution, in every language; an
// empty one adds no byte, and a private message never shows one.
func TestChannelMentionToneCard(t *testing.T) {
	for lang, language := range map[string]string{"en": "English", "ja": "日本語", "zh-Hans": ""} {
		t.Run(lang, func(t *testing.T) {
			m := ChannelMessage{Persona: true, Name: "Example Chat", Owner: "Alex", Plain: true, Public: true, Language: language,
				Chat: "Release chat", Text: "What changed?"}
			plain := RenderChannelMessage(m)
			m.ToneCard = RenderToneCard(toneCardFixture(lang, true))
			got := RenderChannelMessage(m)
			path := filepath.Join("testdata", "channel_mention_message.tone."+lang+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("differs from %s:\n%s", path, got)
			}
			caution, rest, _ := strings.Cut(got, "</persona-context>\n")
			block, after, ok := strings.Cut(rest, "</persona-context>\n")
			if !ok || !strings.HasPrefix(block, `<persona-context kind="context" title="`) || !strings.HasSuffix(block, "\n"+m.ToneCard+"\n") ||
				caution+"</persona-context>\n"+after != plain || strings.Contains(caution, "tone-card") {
				t.Fatalf("the card is not one block right after the public caution:\n%s", got)
			}
			m.Public = false
			if private := RenderChannelMessage(m); strings.Contains(private, "tone-card") {
				t.Fatalf("a private message shows the card:\n%s", private)
			}
		})
	}
}
