package assistant

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestWorkspaceNewExistingSwitchedAndUninstalled(t *testing.T) {
	root, user, cache := filepath.Join(t.TempDir(), ".persona", "tracks"), t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", cache)
	const excerpt = "Check the original before quoting."
	md := []byte("Private reference material.\n<!-- persona:shared example tool:example_read -->\n" + excerpt + "\n<!-- /persona:shared -->\n")
	files := map[string][]byte{"SKILL.md": md}
	rule, _ := assistantskills.OperatingRule("example", md)
	skill := assistantskills.PluginSkill{Name: "lookup", Plugin: "example", Digest: assistantskills.SkillDigest(files), Files: files}
	list := []assistantskills.PluginSkill{skill}
	if need, err := assistantskills.ApplyPlugins(cache, list); err != nil || len(need) != 0 {
		t.Fatal(need, err)
	}
	list[0].Files = nil
	approved := map[string]string{"lookup": rule.Source}
	prepare := func(slug, initial, want string, permission map[string]string, enabled bool) {
		t.Helper()
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, rt := range []string{".claude", ".agents"} {
			if err := assistantskills.Sync(filepath.Join(dir, rt, "skills"), user, assistantskills.Selection{}, t.Logf); err != nil {
				t.Fatal(err)
			}
		}
		workspace := nodeproto.WorkspaceInstructions{WorkspaceLanguage: "en", WorkspaceRules: permission,
			WorkspaceBaseline: prompts.RenderWorkspaceRules("en", []string{"kb_search", "kb_get"})}
		base := "# Space"
		fallback, other := base, ""
		assistantskills.AppendWorkspaceSections(dir, workspace, list, assistantwire.PinnedSkillSelection{}, assistantskills.Selection{}, &base, &fallback, &other)
		if base != fallback || other != "" {
			t.Fatal("fallback mismatch")
		}
		doc, err := PrepareSpaceDir(dir, SpacePrepare{Slug: slug, InitialSpaceMD: initial})
		if err != nil || doc != want {
			t.Fatalf("document %q, error %v", doc, err)
		}
		merged := SpaceInstructions(base, doc)
		if err := WriteAssistantInstructionFiles(dir, merged, merged); err != nil {
			t.Fatal(err)
		}
		for _, otherRuntime := range []bool{true, false} {
			got, ok := ReadPreparedInstructions(dir, otherRuntime)
			if !ok || !strings.HasSuffix(got, want) || strings.Count(got, "meeting transcript") != 1 || strings.Contains(got, "Private reference") ||
				strings.Contains(got, excerpt) != enabled || strings.Count(got, excerpt) > 1 {
				t.Fatalf("wrong instructions in %q: %s", slug, got)
			}
		}
		raw, err := os.ReadFile(filepath.Join(dir, "SPACE.md"))
		if err != nil || string(raw) != want {
			t.Fatal("overwrote an existing document")
		}
	}
	first := "# First\n" + spaceStateBegin + "\n" + spaceStateEnd + "\n"
	prepare("first", first, first, approved, true)
	legacy := "# Personal notes\nKeep this.\n" + spaceStateBegin + "\nPrior decision\n" + spaceStateEnd + "\n"
	if err := os.WriteFile(filepath.Join(root, "first", "SPACE.md"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	prepare("second", "# Second", "# Second", nil, false)
	prepare("first", "unused", legacy, approved, true)
	prepare("first", "unused", legacy, nil, false)
	prepare("second", "unused", "# Second", approved, true)
	list = []assistantskills.PluginSkill{}
	if _, err := assistantskills.ApplyPlugins(cache, list); err != nil {
		t.Fatal(err)
	}
	prepare("second", "unused", "# Second", approved, false)
}
