package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceRejectsUnmarkedOrAmbiguousRules(t *testing.T) {
	const begin = "<!-- persona:shared example gate:read -->\n"
	const end = "\n<!-- /persona:shared -->"
	for _, text := range []string{"unmarked", begin + "unterminated", begin + end, begin + "x" + end + end, begin + begin + "x" + end,
		begin + "<!-- hidden -->" + end, begin + strings.Repeat("x", 2049) + end, begin + "x\u202ey" + end, begin + "</persona-context>" + end,
		"prefix" + begin + "x" + end, strings.Replace(begin, "example", "other", 1) + "x" + end} {
		if rule, _ := OperatingRule("example", []byte(text)); rule != nil {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestWorkspaceRequiresBothManagedCopies(t *testing.T) {
	cache, dir, user := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", cache)
	raw := []byte("<!-- persona:shared example gate:check -->\nRead once.\n<!-- /persona:shared -->\n")
	files := map[string][]byte{"SKILL.md": raw, "scripts/read": []byte("example")}
	s := PluginSkill{Name: "check", Plugin: "example", Files: files, Digest: SkillDigest(files)}
	r, _ := OperatingRule(s.Plugin, raw)
	approved := map[string]string{s.Name: r.Source}
	list := []PluginSkill{s}
	if _, err := ApplyPlugins(cache, list); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []string{".claude", ".agents"} {
		if err := Sync(filepath.Join(dir, rt, "skills"), user, Selection{}, t.Logf); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		if got := WorkspaceSections(dir, "en", list, approved); strings.Contains(got, "Read once.") != want {
			t.Fatalf("unexpected section %q", got)
		}
	}
	check(true)
	approved[s.Name] = "stale"
	check(false)
	approved[s.Name] = r.Source
	list[0].Plugin = "different"
	check(false)
	list[0] = s
	at := filepath.Join(dir, ".agents", "skills", s.Name)
	if err := os.WriteFile(filepath.Join(at, "scripts/read"), []byte("edit"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.RemoveAll(at); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.Symlink(filepath.Join(cache, s.Name), at); err != nil {
		t.Skip(err)
	}
	check(false)
}
