package prompts

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The weekly tidy's first message (kb_organize_weekly.go), byte for byte for the three languages the lane passes ("" is
// Chinese): a first round with its workflow, and a later round without one. It is English single-source: the language
// changes only its language rule. Regenerate after an intended change with
//
//	UPDATE_GOLDEN=1 go test ./internal/prompts -run KBOrganizeWeekly
//
// and read the diff. Every name below is a placeholder.

func kbOrganizeWeekly(lang string, first, serial bool) KBOrganizeWeekly {
	return KBOrganizeWeekly{Language: lang, Owner: "Sam", Run: "w20261213-0a1b2c", First: first, Serial: serial,
		Topics: []string{"shed", "beds", "greenhouse"}, SerialTopics: 2, MaxAgents: 12, MaxOps: 200, MaxMerges: 10,
		Minutes: 40, Model: "sonnet", List: "ops.json", Marker: "KB-ORGANIZE-OPS"}
}

func TestKBOrganizeWeeklyGoldens(t *testing.T) {
	for _, lang := range []struct{ name, language string }{{"zh-Hans", ""}, {"en", "English"}, {"ja", "日本語"}} {
		t.Run(lang.name, func(t *testing.T) {
			for name, got := range map[string]string{
				"kb_organize_weekly.first":  RenderKBOrganizeWeekly(kbOrganizeWeekly(lang.language, true, false)),
				"kb_organize_weekly.serial": RenderKBOrganizeWeekly(kbOrganizeWeekly(lang.language, false, true)),
			} {
				path := filepath.Join("testdata", name+"."+lang.name+".golden")
				if os.Getenv("UPDATE_GOLDEN") == "1" {
					if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%s: %v (UPDATE_GOLDEN=1 writes it)", name, err)
				}
				if got != string(want) {
					t.Errorf("%s differs from %s\n--- got ---\n%s", name, path, got)
				}
			}
		})
	}
}

// What the first message promises the lane, in every language: the files it is given, the list it writes and every
// entry's shape the lane reads, the count line, the round's topics and limits; with a workflow, the drafters' tier in
// the script, the one reviewer with one vote on fixed material and "unsure" left to the user; without one, no workflow
// and the first topics only. The notes are data.
func TestKBOrganizeWeeklyKeepsItsContract(t *testing.T) {
	for language, name := range map[string]string{"": "Simplified Chinese", "English": "English", "日本語": "日本語"} {
		first := RenderKBOrganizeWeekly(kbOrganizeWeekly(language, true, false))
		serial := RenderKBOrganizeWeekly(kbOrganizeWeekly(language, false, true))
		for _, p := range []string{first, serial} {
			rule := "in the language of the topic names around it, or in " + name + " when they mix languages; write every one line, every \"why\" and your summary in " + name + "."
			if !strings.Contains(p, rule) {
				t.Errorf("%q: the prompt does not say %q", language, rule)
			}
			if words := strings.ReplaceAll(p, language, ""); strings.ContainsFunc(words, func(r rune) bool { return r >= 0x3000 && r <= 0x9fff }) {
				t.Errorf("%q: the prompt is not English apart from the language's name:\n%s", language, p)
			}
			for _, want := range []string{"catalog.json", "topics/<slug>.json", "candidates.json", "proposals.json", "ops.json",
				`"run":"w20261213-0a1b2c"`, "`KB-ORGANIZE-OPS: <", `"op":"new_group"`, `"op":"attach"`, `"op":"move_points"`,
				`"op":"rename_path"`, `"op":"fold_path"`, `"op":"merge"`, `"review":"same|unsure"`, `"under"`, `"why"`,
				"shed", "greenhouse", "200", "10", "40", "parent_by", "`unsure`"} {
				if !strings.Contains(p, want) {
					t.Errorf("%q: the prompt lacks %q", language, want)
				}
			}
			if strings.Contains(p, "{{") || strings.Contains(p, "<no value>") {
				t.Errorf("%q: an open action: %s", language, p)
			}
		}
		for _, want := range []string{"model: 'sonnet'", "Workflow", "`not_same`", strconv.Itoa(12), strconv.Itoa(3)} {
			if !strings.Contains(first, want) {
				t.Errorf("%q: the workflow prompt lacks %q", language, want)
			}
		}
		if strings.Contains(serial, "model: 'sonnet'") || strings.Contains(serial, "`not_same`") || !strings.Contains(serial, "2") {
			t.Errorf("%q: the serial prompt still has the workflow, or not its topic limit:\n%s", language, serial)
		}
	}
	// Only the first round's prompt speaks of the user's one confirmation; only a later one of left_out.
	if f := RenderKBOrganizeWeekly(kbOrganizeWeekly("English", true, false)); !strings.Contains(f, "confirms it once") || strings.Contains(f, "left_out") {
		t.Errorf("the first round's prompt:\n%s", f)
	}
	if l := RenderKBOrganizeWeekly(kbOrganizeWeekly("English", false, false)); strings.Contains(l, "confirms it once") || !strings.Contains(l, "left_out") {
		t.Errorf("a later round's prompt:\n%s", l)
	}
}
