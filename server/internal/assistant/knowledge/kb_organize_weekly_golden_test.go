package knowledge

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The weekly tidy's first message as the organize lane starts its session (kb_organize_weekly.go): a first round with
// its workflow, for each owner language the hub may answer (none, en, zh-Hans and ja). It is English single-source
// (docs/assistant/prompts.md, "Language migration"): the owner's language changes only its language rule, and none and
// zh-Hans are both Chinese. The round's id has a random part: the golden says <run>. Regenerate after an intended
// change with
//
//	UPDATE_GOLDEN=1 go test ./internal/assistant/knowledge -run Golden
//
// and read the diff. Every name below is a placeholder.
func TestGoldenKBOrganizeWeeklyPrompt(t *testing.T) {
	for _, lang := range organizeGoldenLanguages {
		t.Run(organizeLanguageName(lang), func(t *testing.T) {
			w := newWeeklyRig(t)
			w.f.setOwnerLanguage(lang)
			w.f.mu.Lock()
			w.f.hello.Owner = "Sam"
			w.f.mu.Unlock()
			run := w.began()
			starts := w.pc.called(assistantwire.DeviceSessionStart)
			if len(starts) != 1 {
				t.Fatalf("%d starts", len(starts))
			}
			prompt, _ := starts[0]["prompt"].(string)
			if !strings.Contains(prompt, run.ID) {
				t.Fatalf("the prompt does not name its round %s:\n%s", run.ID, prompt)
			}
			organizeGolden(t, "kb_organize_weekly.first", lang, strings.ReplaceAll(prompt, run.ID, "<run>"))
		})
	}
}
