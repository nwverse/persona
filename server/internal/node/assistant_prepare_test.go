//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/secgate"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

func TestAssistantPreparePerDirectory(t *testing.T) {
	installTestToolPath(t, filepath.Join(t.TempDir(), "tools"))
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, custom := range []bool{false, true} {
		name := "default data directory"
		if custom {
			name = "custom data directory"
		}
		t.Run(name, func(t *testing.T) {
			n, _ := testNode(t)
			n.dir, n.bin, n.logger = filepath.Join(n.home, ".persona"), "/opt/example/personad", log.New(io.Discard, "", 0)
			if custom {
				n.dir = t.TempDir()
			}
			if err := os.MkdirAll(n.dir, 0o700); err != nil { // a node's state directory is there before anything is prepared in it
				t.Fatal(err)
			}
			const firstDir, secondDir = ".persona/assistant", ".persona/managers/second/assistant"
			first := prepareAssistantForTest(t, n, firstDir, []string{"example"}, map[string]string{"shared": "example"})
			second := prepareAssistantForTest(t, n, secondDir, []string{"other"}, map[string]string{"shared": "other"})
			if toolgate.AssistantBin(n.dir, n.home, first) != filepath.Join(n.dir, "assistant-bin") {
				t.Fatal("the default assistant's command directory changed")
			}
			if toolgate.AssistantBin(n.dir, n.home, first) == toolgate.AssistantBin(n.dir, n.home, second) {
				t.Fatal("the assistants share a command directory")
			}
			check := func(cwd, connector string) {
				t.Helper()
				if got := n.preparations.Selection(cwd).Connectors; !slices.Equal(got, []string{connector}) {
					t.Fatalf("connectors for %s: %v", cwd, got)
				}
				if got := n.preparations.ConnectorCLIs(cwd); len(got) != 1 || got["shared"] != connector {
					t.Fatalf("command lines for %s: %v", cwd, got)
				}
				b, err := os.ReadFile(filepath.Join(toolgate.AssistantBin(n.dir, n.home, cwd), "shared"))
				if err != nil || !strings.Contains(string(b), " tool --cli "+connector+" ") {
					t.Fatalf("wrapper for %s: %q, %v", cwd, b, err)
				}
			}
			// A later sync and process launch must still use the first directory's prepare.
			n.preparations.Sync(first, n.dir, n.home, n.bin, n.logger)
			for _, cwd := range []string{first, second} {
				env, release := n.commandLaunch().Process(cwd, "")
				release()
				wantPath := toolgate.AssistantBin(n.dir, n.home, cwd) + string(os.PathListSeparator) + os.Getenv("PATH")
				if secgate.OpGuardActive(n.dir) {
					wantPath = toolgate.AssistantBin(n.dir, n.home, cwd) + string(os.PathListSeparator) + secgate.PrependPathList(os.Getenv("PATH"), secgate.OpGuardBinDir(n.dir))
				}
				if !slices.Contains(env, "PERSONA_ASSISTANT_BIN="+toolgate.AssistantBin(n.dir, n.home, cwd)) ||
					!slices.Contains(env, "PATH="+wantPath) {
					t.Fatalf("the process does not use its own command directory: %v", env)
				}
			}
			check(first, "example")
			check(second, "other")
			// Callers receive snapshots, not the map's mutable slices and maps.
			n.preparations.Selection(first).Connectors[0] = "changed"
			n.preparations.ConnectorCLIs(first)["shared"] = "changed"
			check(first, "example")
			prepareAssistantForTest(t, n, firstDir, nil, nil)
			if n.preparations.MayCall(first, "example_list") || len(n.preparations.ConnectorCLIs(first)) != 0 {
				t.Fatal("signed-out connectors remain available")
			}
			if _, err := os.Stat(filepath.Join(toolgate.AssistantBin(n.dir, n.home, first), "shared")); !os.IsNotExist(err) {
				t.Fatalf("signed-out command remains: %v", err)
			}
			check(second, "other")
		})
	}
}

func TestAssistantPrepareSymlinkDirectory(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNodeBeforePrepareHome(t)
	n.dir, n.bin, n.logger = filepath.Join(n.home, "state"), "/opt/example/personad", log.New(io.Discard, "", 0)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(n.dir, filepath.Join(n.home, ".persona")); err != nil {
		t.Fatal(err)
	}
	cwd := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, map[string]string{"ex": "example"})
	real := filepath.Join(n.dir, "assistant")
	if !n.preparations.MayCall(real, "example_list") || n.preparations.ConnectorCLIs(real)["ex"] != "example" || toolgate.AssistantBin(n.dir, n.home, real) != toolgate.AssistantBin(n.dir, n.home, cwd) {
		t.Fatal("the resolved session directory lost its prepare state or command path")
	}
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	if n.preparations.MayCall(cwd, "example_list") || len(n.preparations.ConnectorCLIs(cwd)) != 0 {
		t.Fatal("preparing through the alias did not replace the same directory's state")
	}
}

func TestAssistantPrepareScopesSkillConsumers(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	old := assistantskills.Requires
	assistantskills.Requires = map[string]string{"persona-views": "example"}
	t.Cleanup(func() { assistantskills.Requires = old })
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	first := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, nil)
	second := prepareAssistantForTest(t, n, ".persona/managers/second/assistant", nil, nil)
	for _, cwd := range []string{first, second} {
		checkSkill := func(root string) {
			t.Helper()
			_, err := os.Stat(filepath.Join(cwd, root, "skills", "persona-views", "SKILL.md"))
			if cwd == first && err != nil || cwd == second && !os.IsNotExist(err) {
				t.Fatalf("skill presence for %s/%s: %v", cwd, root, err)
			}
		}
		nodeassistant.AssistantRuntimeSkills(runtimeSkillDeps{n}, cwd)
		checkSkill(".agents")
		n.preparations.Sync(cwd, n.dir, n.home, n.bin, n.logger)
		checkSkill(".agents")
		checkSkill(".claude")
		_, release := n.commandLaunch().Process(cwd, "")
		release()
		checkSkill(".claude")
	}
	for _, cwd := range []string{"", first, second, filepath.Join(n.dir, "unprepared")} {
		params, _ := json.Marshal(map[string]any{"cwd": cwd})
		out, err := n.handle(context.Background(), "skills.list", params)
		if err != nil {
			t.Fatal(err)
		}
		skills := out.(map[string]any)["skills"].([]assistantskills.Skill)
		hasSkill := slices.ContainsFunc(skills, func(s assistantskills.Skill) bool { return s.Name == "persona-views" })
		if hasSkill != (cwd == "" || cwd == first) {
			t.Fatalf("skills.list for %q: %v", cwd, skills)
		}
	}
}

func TestViewsGuideRuntimeReplacementRestoresFullInstructions(t *testing.T) {
	user := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full instructions", "views_guide_md": "short instructions"})
	out, err := n.handle(t.Context(), "assistant.prepare", params)
	if err != nil {
		t.Fatal(err)
	}
	cwd := out.(map[string]any)["cwd"].(string)
	assertInstructions := func(want string) {
		t.Helper()
		for _, nonClaude := range []bool{false, true} {
			got, ok := nodeassistant.ReadPreparedInstructions(cwd, nonClaude)
			if !ok || got != want {
				t.Fatalf("prepared (nonClaude=%v): %q (%v); want %q", nonClaude, got, ok, want)
			}
		}
	}
	assertInstructions("short instructions")

	personal := filepath.Join(user, "persona-views")
	if err := os.MkdirAll(personal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(personal, "SKILL.md"), []byte("incomplete personal guide"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A restart drops only the in-memory prepare map. The same gate used before every runtime send must recognize
	// the managed directory from its on-disk mode and restore the saved full text.
	n.preparations = toolgate.Preparations{}
	if !n.assistantInstructionDirectoryPrepared(cwd) {
		t.Fatal("the on-disk instruction mode did not restore the managed fallback identity")
	}
	nodeassistant.AssistantRuntimeSkillsForSend(runtimeSkillDeps{n}, cwd)
	assertInstructions("full instructions")

	// Rediscovery alone must not switch a running directory back to compact text.
	if err := os.RemoveAll(personal); err != nil {
		t.Fatal(err)
	}
	nodeassistant.AssistantRuntimeSkills(runtimeSkillDeps{n}, cwd)
	nodeassistant.AssistantRuntimeSkills(runtimeSkillDeps{n}, cwd)
	if !assistantskills.ViewsGuideReady(cwd) {
		t.Fatal("the managed guide was not rediscovered")
	}
	assertInstructions("full instructions")
	if _, err := n.handle(t.Context(), "assistant.prepare", params); err != nil {
		t.Fatal(err)
	}
	assertInstructions("short instructions")

	ordinary := t.TempDir()
	for name, text := range map[string]string{nodeassistant.AssistantInstructionMode: nodeassistant.AssistantInstructionModeViews, nodeassistant.AssistantInstructionFallback: "user text"} {
		if err := os.WriteFile(filepath.Join(ordinary, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n.assistantInstructionDirectoryPrepared(ordinary) {
		t.Fatal("lookalike files made an ordinary user task directory eligible for Persona's fallback")
	}
}

func TestWorkGuideSurvivesNodeRestart(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	for _, guide := range []string{"read the guide", ""} {
		params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full", "work_guide_md": guide})
		out, err := n.handle(t.Context(), "assistant.prepare", params)
		if err != nil {
			t.Fatal(err)
		}
		cwd := out.(map[string]any)["cwd"].(string)
		n.preparations = toolgate.Preparations{}
		args := n.codexAssistantArgs("test", false)
		if index := slices.Index(args, "mcp_tool_list_changed"); index < 1 || args[index-1] != "--enable" {
			t.Fatal("wrong Codex discovery mode", args)
		}
		_, release, _ := n.commandLaunch().Pending(cwd, "resumed")
		release()
		for _, runtime := range []string{".claude", ".agents"} {
			dir := filepath.Join(cwd, runtime, "skills")
			_, err := os.Stat(filepath.Join(dir, "persona-work", "references", "record.md"))
			if guide != "" && err != nil || guide == "" && !os.IsNotExist(err) {
				t.Fatalf("guide=%q resumed %s: %v", guide, runtime, err)
			}
		}
	}
}

func TestWorkGuidePrepareAppliesFeatureChanges(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	params := map[string]any{"dir": ".persona/assistant", "claude_md": "full", "work_guide_md": "compact"}
	for _, announce := range []bool{true, false} {
		if announce {
			params["work_guide_features"] = map[string]bool{"tasks_kernel": true, "personal_todos": true, "task_workspace": true}
		} else {
			delete(params, "work_guide_features") // prepare from an older manager
		}
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		cwd := out.(map[string]any)["cwd"].(string)
		n.preparations = toolgate.Preparations{}
		nodeassistant.AssistantRuntimeSkills(runtimeSkillDeps{n}, cwd)
		for _, runtime := range []string{".claude", ".agents"} {
			dir := filepath.Join(cwd, runtime, "skills", "persona-work", "references")
			for file, tools := range map[string][]string{"record.md": {"personal_todo_create"}, "progress.md": {"task_gates", "workspace_task_trace"}} {
				body, err := os.ReadFile(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				for _, tool := range tools {
					if strings.Contains(string(body), tool) != announce {
						t.Errorf("%s/%s presence of %s did not match the manager's announcement (%t)", runtime, file, tool, announce)
					}
				}
			}
		}
	}
}
