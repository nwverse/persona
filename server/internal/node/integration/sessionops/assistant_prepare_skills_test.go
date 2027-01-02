package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	assistantskills "github.com/nwverse/persona/server/internal/assistantskills"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func skillsList(t *testing.T, n *testNode, cwd string) []assistantskills.Skill {
	t.Helper()
	rep := n.call("skills.list", map[string]any{"cwd": cwd})
	if rep.result == "" {
		t.Fatalf("skills.list failed: %+v", rep)
	}
	var out struct {
		Skills []assistantskills.Skill `json:"skills"`
	}
	if err := json.Unmarshal([]byte(rep.result), &out); err != nil {
		t.Fatalf("skills.list decode %s: %v", rep.result, err)
	}
	return out.Skills
}

func TestAssistantPrepareSettingsSkill(t *testing.T) {
	n := prepareGuidesNode(t)
	const mainDir, otherDir = ".persona/assistant", ".persona/managers/other/assistant"
	main := prepareGuides(t, n, map[string]any{"dir": mainDir, "claude_md": "# Example"})
	other := prepareGuides(t, n, map[string]any{"dir": otherDir, "claude_md": "# Example"})
	prepareMain := func(flag any) {
		t.Helper()
		prepareGuides(t, n, map[string]any{"dir": mainDir, "claude_md": "# Example", "settings_v2": flag})
	}
	check := func(cwd string, want bool) {
		t.Helper()
		skills := skillsList(t, n, cwd)
		listed := slices.ContainsFunc(skills, func(skill assistantskills.Skill) bool {
			return skill.Name == "persona-settings" && skill.Source == "builtin"
		})
		if listed != want {
			t.Fatalf("skills.list for %s: built-in persona-settings listed=%t, want %t", cwd, listed, want)
		}
		for _, root := range []string{".claude", ".agents"} {
			at := filepath.Join(cwd, root, "skills", "persona-settings")
			if !want {
				if _, err := os.Lstat(at); !os.IsNotExist(err) {
					t.Fatalf("disabled guide remains at %s: %v", at, err)
				}
				continue
			}
			if _, err := os.Stat(filepath.Join(at, "references", "preferences.md")); err != nil {
				t.Fatalf("settings guide is missing at %s: %v", at, err)
			}
		}
	}
	check(main, true)
	prepareMain(false)
	check(main, false)
	check(other, true)
	prepareMain(true)
	check(main, true)
	prepareMain(false)
	prepareMain(nil)
	check(main, true)
}

func TestSkillsListPreparedDirectoryFallback(t *testing.T) {
	old := assistantskills.Requires
	assistantskills.Requires = map[string]string{"persona-views": "example"}
	t.Cleanup(func() { assistantskills.Requires = old })
	const defaultDir = ".persona/assistant"
	const otherDir = ".persona/managers/other/assistant"
	const thirdDir = ".persona/managers/third/assistant"
	for _, tc := range []struct {
		name     string
		prepared map[string]bool // directory → example connector signed in
		cwd      string
		want     bool
	}{
		{name: "nothing prepared"},
		{name: "only non-default prepared", prepared: map[string]bool{otherDir: true}, want: true},
		{name: "only non-default signed out", prepared: map[string]bool{otherDir: false}},
		{name: "only default prepared", prepared: map[string]bool{defaultDir: true}, want: true},
		{name: "default preferred", prepared: map[string]bool{defaultDir: true, otherDir: false}, want: true},
		{name: "prepared empty default preferred", prepared: map[string]bool{defaultDir: false, otherDir: true}},
		{name: "multiple non-default directories", prepared: map[string]bool{otherDir: true, thirdDir: true}},
		{name: "explicit non-default", prepared: map[string]bool{defaultDir: false, otherDir: true}, cwd: otherDir, want: true},
		{name: "explicit unprepared default", prepared: map[string]bool{otherDir: true}, cwd: defaultDir},
		{name: "explicit unprepared directory", prepared: map[string]bool{otherDir: true}, cwd: thirdDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := prepareGuidesNode(t)
			for dir, signedIn := range tc.prepared {
				var connectors []string
				if signedIn {
					connectors = []string{"example"}
				}
				prepareGuides(t, n, map[string]any{
					"dir": dir, "claude_md": "# Example", "connectors": connectors, "clis": nil,
				})
			}
			cwd := ""
			if tc.cwd != "" {
				cwd = assistantguest.AssistantDirOf(guidesDataDir(), os.Getenv("HOME"), tc.cwd)
			}
			skills := skillsList(t, n, cwd)
			hasViews := slices.ContainsFunc(skills, func(s assistantskills.Skill) bool { return s.Name == "persona-views" })
			if hasViews != tc.want {
				t.Fatalf("skills.list: %v, want connector skill present: %v", skills, tc.want)
			}
		})
	}
}

func TestWorkGuidePrepareAndRollback(t *testing.T) {
	n := prepareGuidesNode(t)
	other := prepareGuides(t, n, map[string]any{"dir": ".persona/assistant", "claude_md": "# Example"})
	for _, guide := range []string{"", "short instructions", ""} {
		cwd := prepareGuides(t, n, map[string]any{
			"dir": ".persona/managers/second/assistant", "claude_md": "full instructions", "work_guide_md": guide,
		})
		syncGuidesRuntimeSkills(t, n, cwd)
		for _, nonClaude := range []bool{false, true} {
			want := "full instructions"
			if guide != "" {
				want = guide
			}
			got, ok := nodeassistant.ReadPreparedInstructions(cwd, nonClaude)
			if !ok || got != want {
				t.Fatalf("prepared (nonClaude=%v): %q (%v)", nonClaude, got, ok)
			}
		}
		claude := filepath.Join(cwd, ".claude", "skills", "persona-work")
		codex := filepath.Join(cwd, ".agents", "skills", "persona-work")
		if guide != "" {
			target, err := os.Readlink(codex)
			if err != nil || filepath.Clean(filepath.Join(filepath.Dir(codex), target)) != claude {
				t.Fatalf("expected a link to the canonical guide, got %q, %v", target, err)
			}
		} else if _, err := os.Lstat(codex); !os.IsNotExist(err) {
			t.Fatalf("guide link after rollback: %v", err)
		}
		for _, root := range []string{".claude", ".agents"} {
			for _, dir := range []string{cwd, other} {
				path := filepath.Join(dir, root, "skills", "persona-work", "references", "delegate.md")
				_, err := os.Stat(path)
				if guide != "" && dir == cwd {
					if err != nil {
						t.Fatal(err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("unexpected guide at %s: %v", path, err)
				}
			}
		}
	}
}

func TestViewsGuidePrepareAndLegacyFallback(t *testing.T) {
	n := prepareGuidesNode(t)
	for _, tc := range []struct {
		name, full, work, views, want string
	}{
		{name: "old manager", full: "full views", want: "full views"},
		{name: "views ready", full: "full views", views: "short views", want: "short views"},
		{name: "both guides ready", full: "full both", work: "short work with full views", views: "short both", want: "short both"},
		{name: "old manager with work guide", full: "full both", work: "short work with full views", want: "short work with full views"},
		{name: "views only after rollback", full: "full both", views: "short views", want: "short views"},
		{name: "old manager after rollback", full: "full both", want: "full both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := prepareGuides(t, n, map[string]any{
				"dir": ".persona/assistant", "claude_md": tc.full, "work_guide_md": tc.work, "views_guide_md": tc.views,
			})
			for _, nonClaude := range []bool{false, true} {
				got, ok := nodeassistant.ReadPreparedInstructions(cwd, nonClaude)
				if !ok || got != tc.want {
					t.Fatalf("prepared (nonClaude=%v): %q (%v); want %q", nonClaude, got, ok, tc.want)
				}
			}
		})
	}
}

func TestViewsGuidePrepareKeepsFullInstructionsForALocalSkillCollision(t *testing.T) {
	n := prepareGuidesNode(t)
	custom := filepath.Join(guidesDataDir(), "assistant", ".agents", "skills", "persona-views", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(custom), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(custom, []byte("custom"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepareGuides(t, n, map[string]any{"dir": ".persona/assistant", "claude_md": "full instructions", "views_guide_md": "short instructions"})
	if got, err := os.ReadFile(custom); err != nil || string(got) != "custom" {
		t.Fatalf("%s: %q, %v", custom, got, err)
	}
	if got, ok := nodeassistant.ReadPreparedInstructions(filepath.Join(guidesDataDir(), "assistant"), true); !ok || got != "full instructions" {
		t.Fatalf("prepared agents: %q (%v)", got, ok)
	}
}

func TestWorkGuidePrepareWithLocalCodexSkill(t *testing.T) {
	n := prepareGuidesNode(t)
	cwd := prepareGuides(t, n, map[string]any{"dir": ".persona/assistant", "claude_md": "# Example"})
	at := filepath.Join(cwd, ".agents", "skills", "persona-work")
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(at, "SKILL.md")
	if err := os.WriteFile(custom, []byte("custom"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepareGuides(t, n, map[string]any{
		"dir": ".persona/assistant", "claude_md": "full instructions", "work_guide_md": "short instructions",
	})
	if got, err := os.ReadFile(custom); err != nil || string(got) != "custom" {
		t.Fatalf("%s: %q, %v", custom, got, err)
	}
	if got, ok := nodeassistant.ReadPreparedInstructions(cwd, true); !ok || got != "full instructions" {
		t.Fatalf("prepared agents: %q (%v)", got, ok)
	}
}

func TestAssistantSettingsSkillDefaultCapability(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	rep := n.call("node.info", map[string]any{})
	if rep.result == "" {
		t.Fatalf("node.info failed: %+v", rep)
	}
	var info struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal([]byte(rep.result), &info); err != nil {
		t.Fatalf("node.info decode %s: %v", rep.result, err)
	}
	const capability = "assistant_settings_skill_default"
	if !slices.Contains(info.Capabilities, capability) || slices.Contains(nodeproto.Required, capability) {
		t.Fatalf("node.info must advertise %q as optional", capability)
	}
}
