// Test-only overlay in the writer. The hub decoder feeds the actual Go renderers,
// not a reimplementation. As in the shared contract, the host supplies the clock,
// the layout escape function and the localized status suffixes.
package summarywriter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
)

func TestNativeMeetingMarkdown(t *testing.T) {
	dir := os.Getenv("PERSONA_MEETING_TEST_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "decoded.json"))
	if err != nil {
		t.Fatal(err)
	}
	var docs []minutesDoc
	if err := json.Unmarshal(data, &docs); err != nil {
		t.Fatal(err)
	}
	results := make([]string, len(docs))
	for i := range docs {
		m := toAlgoMinutes(&docs[i])
		clock := func(at float64) string {
			return m.Start.Add(time.Duration(at * float64(time.Second))).Format("[15:04:05] ")
		}
		escape := func(s string) string { return s }
		if m.Overview != nil {
			escape = minutesalgo.EscapeStars
		}
		words := minuteLabelTable[langCode(m.Language)]
		opts := minutesRenderOptions(m.Language, clock, escape, func(p minutesalgo.StoredPosition) string {
			// An empty roster still resolves sure claims to localized numbers.
			// The who-only corpus uses the original layout's escaping.
			if p.Speaker != "" || len(p.Also) != 0 {
				return positionWho(p, &docwriter.Speakers{}, words)
			}
			if p.Who == "" {
				return ""
			}
			return words.whoF(escape(p.Who))
		})
		// The separate speaker-rewrite path uses full-width parentheses even in English.
		// RenderOptions takes already-localized suffixes; the fixture uses the locale's parentheses.
		opts.Debate.Labels.StatusOpen = words.whoF(words.debateOpen)
		opts.Debate.Labels.StatusSettled = words.whoF(words.debateSettled)
		if m.Overview == nil {
			results[i] = minutesalgo.RenderMinutes(m, opts)
		} else {
			results[i] = minutesalgo.RenderOverview(m, opts)
		}
	}
	data, err = json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rendered.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
