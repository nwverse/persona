package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuestSettingsIgnoreThePrivateProfileAdditions(t *testing.T) {
	g := newGuests(t, nil)
	home := os.Getenv("HOME")
	cwd := g.prepared(".persona/guest", "")
	profile := filepath.Join(g.data(), "profiles", "claude")
	skillTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"skillOverrides":{"lark-doc":"off"}}`)
	_, run := g.begins(map[string]any{"cwd": cwd, "guest": map[string]any{"tools": []string{"lark_agent_reply"}}})
	if got := run.env("CLAUDE_CONFIG_DIR"); got != profile {
		t.Fatalf("guest profile %q, want %q", got, profile)
	}
	var got struct {
		Excludes []string `json:"claudeMdExcludes"`
		Skills   any      `json:"skillOverrides"`
	}
	if err := json.Unmarshal([]byte(readFileString(t, run.flag("--settings"))), &got); err != nil {
		t.Fatal(err)
	}
	alone := map[string]any{}
	nodekit.ApplyGuestIsolation(alone, assistantguest.InstructionExcludes(cwd, home, profile, false))
	if want := alone["claudeMdExcludes"].([]string); !slices.Equal(got.Excludes, want) {
		t.Errorf("guest excludes %v, want %v", got.Excludes, want)
	}
	if got.Skills != nil {
		t.Errorf("guest skill switches %v", got.Skills)
	}
}

func TestSkillCatalogMatchesThePrivateProfileSettings(t *testing.T) {
	g := newGuests(t, nil)
	cwd := startAssistantDir()
	profile := filepath.Join(g.data(), "profiles", "claude")
	for _, name := range []string{"lark-doc", "worklog"} {
		skillTestFile(t, filepath.Join(cwd, ".claude", "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nInstructions\n")
	}
	for _, name := range []string{"notes", "explicit"} {
		skillTestFile(t, filepath.Join(profile, "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nInstructions\n")
	}
	skillTestFile(t, filepath.Join(os.Getenv("HOME"), ".claude", "settings.json"), `{"skillOverrides":{"lark-doc":"off","notes":"off","explicit":"off"}}`)
	skillTestFile(t, filepath.Join(profile, "settings.json"), `{"skillOverrides":{"explicit":"on"}}`)
	var catalog assistantskills.Catalog
	res := g.call("skills.list", map[string]any{"catalog": true, "skill_owner": "helper", "machine_id": "box", "cwd": cwd, "launcher": "claude", "config_dir": profile})
	if err := json.Unmarshal([]byte(res.result), &catalog); err != nil {
		t.Fatalf("catalog %+v: %v", res, err)
	}
	var listed []string
	for _, e := range catalog.Skills {
		listed = append(listed, e.Name)
	}
	slices.Sort(listed)
	if !slices.Equal(listed, []string{"explicit", "worklog"}) {
		t.Errorf("catalog %v", listed)
	}
	_, run := g.begins(map[string]any{"cwd": cwd, "config_dir": profile})
	overrides, _ := run.settings(t)["skillOverrides"].(map[string]any)
	for _, name := range []string{"lark-doc", "notes", "explicit", "worklog"} {
		if hidden := overrides[name] == "off"; hidden == slices.Contains(listed, name) {
			t.Errorf("skill %s: listed %v, switched %v", name, slices.Contains(listed, name), overrides[name])
		}
	}
}

func TestAssistantStartInAPrivateProfileExcludesTheHomeInstructions(t *testing.T) {
	g := newGuests(t, nil)
	for _, tt := range []struct {
		configDir string
		private   bool
	}{{"", true}, {"default", false}} {
		_, run := g.begins(map[string]any{"cwd": startAssistantDir(), "config_dir": tt.configDir})
		excludes, _ := run.settings(t)["claudeMdExcludes"].([]any)
		if excluded := slices.Contains(excludes, any(filepath.Join(os.Getenv("HOME"), ".claude", "CLAUDE.md"))); excluded != tt.private {
			t.Errorf("config_dir %q: ~/.claude/CLAUDE.md excluded %v, want %v (%v)", tt.configDir, excluded, tt.private, excludes)
		}
	}
}

// With no reference, a relative cwd must not engage skill catalog validation.
func TestSkillMentionsEarlyReturnBeforeCatalogFacts(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	in := map[string]any{"cwd": "relative/cwd", "launcher": "claude", "text": "plain prose"}
	n.must("assistant.content", in)
	in["text"] = `<persona-context kind="skill" ref="scope-x"></persona-context>`
	if got := n.call("assistant.content", in); got.code != "skill_unavailable" {
		t.Fatalf("skill mention did not reach catalog validation: %+v", got)
	}
}

// Compute the expected ID from the local file, since the wire catalog
// deliberately omits the resolved path that participates in binding.
func checkProfileSkillID(t *testing.T, id, file, owner, cwd, profile, session string) {
	t.Helper()
	scope := []string{owner, "box", cwd, "claude", "", profile, modelswitch.CatalogFingerprintBytes(proto.ManagedLauncher{}, false)}
	if session != "" {
		scope = append(scope, session)
	}
	raw, _ := json.Marshal(scope)
	want := assistantskills.Bind(string(raw), []assistantskills.Entry{{Name: "review", Path: file, Source: "project · ."}})[0].ID
	if id != want {
		t.Fatalf("skill id = %s, want %s for normalized profile %q", id, want, profile)
	}
}

func TestEmptyLauncherAndNormalizedConfigDirBindScope(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	cwd := t.TempDir()
	file := reviewSkill(t, filepath.Join(cwd, ".claude"))
	const asked = "~/persona-skill-profile"
	in := map[string]any{"catalog": true, "skill_owner": "helper", "machine_id": "box", "cwd": cwd, "config_dir": asked}
	id, text := reviewSelection(t, n.call("skills.list", in))
	checkProfileSkillID(t, id, file, "helper", cwd, filepath.Join(os.Getenv("HOME"), "persona-skill-profile"), "")
	in["text"] = text
	n.must("assistant.content", in)
	n.must("assistant.send", in)
	n.until("the normalized skill selection", func() bool { return startUserWrites(t) == 1 })
	checkSkillInstructions(t, readFileString(t, filepath.Join(os.Getenv("HOME"), "stdin")), file, id)
}

func inspectProfileSkill(t *testing.T, n *testNode, in assistantwire.SkillInspectRequest) assistantwire.SkillInspection {
	t.Helper()
	var got assistantwire.SkillInspection
	res := n.call(assistantwire.DeviceSkillInspect, in)
	if err := json.Unmarshal([]byte(res.result), &got); err != nil {
		t.Fatalf("inspection %+v: %v", res, err)
	}
	return got
}

func TestInspectSkillRPCRejectsBeforeCatalogLookup(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	in := assistantwire.SkillInspectRequest{Scope: assistantwire.SkillInspectCLI, Owner: "helper", Cwd: t.TempDir(), Launcher: "claude", ConfigDir: "relative", Name: "review"}
	for _, tc := range []struct {
		file string
		want assistantwire.SkillInspectStatus
	}{{"references/../SKILL.md", assistantwire.SkillInspectNotFound}, {assistantwire.SkillInspectEntry, assistantwire.SkillInspectUnavailable}} {
		in.File = tc.file
		got := inspectProfileSkill(t, n, in)
		if got.Status != tc.want || got.Files == nil || len(got.Files) != 0 {
			t.Errorf("inspect %q = %+v, want %s and an empty file list", tc.file, got, tc.want)
		}
	}
}

func checkProfileRefusal(t *testing.T, got reply) {
	t.Helper()
	if got.code != "skill_unavailable" || !strings.Contains(got.data, `"delivered":"none"`) {
		t.Fatalf("profile refusal: %+v", got)
	}
}

func TestSessionSkillCatalogBindsSelectedProfile(t *testing.T) {
	paneNode := func(t *testing.T, profile string) (*testNode, *terminal, string) {
		n, h, cwd := claudeTerminalWithState(t, proto.StatusIdle, map[string]any{claudeID: map[string]any{"launcher": "claude", "config_dir": profile}})
		installStartClaude(t, startClaudeScript)
		return n, h, cwd
	}
	n, h, cwd := paneNode(t, "~/review-profile")
	file := reviewSkill(t, filepath.Join(cwd, ".claude"))
	id, text := reviewSelection(t, n.ask("session.skills", claudeID, map[string]any{"skill_owner": skillOwner}))
	checkProfileSkillID(t, id, file, skillOwner, cwd, filepath.Join(os.Getenv("HOME"), "review-profile"), claudeID)
	h.setBeforeAnswer(func(method string, raw json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, text)); err != nil {
				t.Error(err)
			}
		}
	})
	read(t, n.ask(send, claudeID, map[string]any{"skill_owner": skillOwner, "text": text}), delivered)
	writes := h.typedMethods("agent.prompt")
	if len(writes) != 1 {
		t.Fatalf("pane received %d prompts", len(writes))
	}
	checkSkillInstructions(t, writes[0], file, id)
	t.Run("invalid recorded profile", func(t *testing.T) {
		bad, h, cwd := paneNode(t, "relative")
		reviewSkill(t, filepath.Join(cwd, ".claude"))
		checkProfileRefusal(t, bad.ask("session.skills", claudeID, map[string]any{"skill_owner": skillOwner}))
		checkProfileRefusal(t, bad.ask(send, claudeID, map[string]any{"skill_owner": skillOwner, "text": text}))
		if len(h.typedMethods("agent.prompt")) != 0 {
			t.Fatal("invalid profile reached the pane")
		}
	})
}

func TestSessionSkillCatalogChecksLiveGuestDirectory(t *testing.T) {
	n := startNodeWith(t, nil, map[string]any{claudeID: map[string]any{"launcher": "claude", "cwd": t.TempDir(), "config_dir": t.TempDir()}})
	h := n.listenTerminal()
	cwd := filepath.Join(n.data(), "guest", "example")
	reviewSkill(t, filepath.Join(cwd, ".claude"))
	if !sessionassistant.ExtensionGuestDir(cwd, []string{n.data()}, sessionassistant.DefaultPathResolver()) {
		t.Fatal("fixture is outside the guest directory")
	}
	h.configureClaude(claudeID, proto.StatusIdle, cwd)
	n.configure()
	n.untilRow("live guest pane", claudeID, func(row proto.Session) bool { return row.PaneID == pane && row.Cwd == cwd })
	checkProfileRefusal(t, n.ask("session.skills", claudeID, map[string]any{"skill_owner": skillOwner}))
}

func preparedAgy(t *testing.T) (*testNode, string) {
	t.Helper()
	quietSkills(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	n := startNode(t, nil)
	n.configure()
	n.connect(plugin{id: "agy", caps: map[string]bool{"start": true, "send": true, "assistant": true}})
	cwd := n.prepares(".persona/assistant", nil)
	// Prepare installs both CLI trees. Move the runtime tree aside so the
	// catalog request has to sync it before it can discover any skills.
	if err := os.Rename(filepath.Join(cwd, ".agents", "skills"), filepath.Join(cwd, "prepared-skills")); err != nil {
		t.Fatal(err)
	}
	return n, cwd
}

func TestAgyBranchSyncsSkillsWithoutClaudeProfileFacts(t *testing.T) {
	n, cwd := preparedAgy(t)
	path := filepath.Join(cwd, ".agents", "skills")
	// A Claude-only policy would refuse discovery if it were consulted here.
	skillTestFile(t, filepath.Join(cwd, ".claude", "settings.json"), `{"strictPluginOnlyCustomization":true}`)
	skillTestFile(t, filepath.Join(os.Getenv("HOME"), ".claude", "settings.json"), `{"skillOverrides":{"views":"off"}}`)
	got := inspectProfileSkill(t, n, assistantwire.SkillInspectRequest{Scope: assistantwire.SkillInspectCLI, Owner: "owner", Cwd: cwd, Launcher: "agy", Name: "review", File: assistantwire.SkillInspectEntry})
	if got.Status != assistantwire.SkillInspectNotFound {
		t.Fatalf("read-only inspection: %+v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only inspection synced skills: %v", err)
	}
	res := n.call("skills.list", map[string]any{"catalog": true, "skill_owner": "owner", "machine_id": "box", "cwd": cwd, "launcher": "agy"})
	var catalog assistantskills.Catalog
	if err := json.Unmarshal([]byte(res.result), &catalog); err != nil || len(catalog.Skills) == 0 {
		t.Fatalf("Agy discovery after sync: %+v, %v", res, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("runtime skills were not synced before discovery: %v", err)
	}
}

func TestSkillCatalogRefusesBeforeAgySync(t *testing.T) {
	n, cwd := preparedAgy(t)
	for _, tc := range []struct{ owner, profile string }{{"", ""}, {"owner", "default"}} {
		if got := n.call("skills.list", map[string]any{"catalog": true, "skill_owner": tc.owner, "machine_id": "box", "cwd": cwd, "launcher": "agy", "config_dir": tc.profile}); got.result != "" {
			t.Errorf("invalid catalog accepted: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", "skills")); !os.IsNotExist(err) {
			t.Fatalf("invalid catalog provisioned skills: %v", err)
		}
	}
}

func TestSkillCatalogUsesAgySessionOwnerWithoutLauncher(t *testing.T) {
	const id = "agy-11111111-2222-3333-4444-555555555555"
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(data string) { saved[id] = map[string]any{"cwd": filepath.Join(data, "assistant")} })
	n.configure()
	cwd := startAssistantDir()
	agy := n.connect(plugin{id: "agy", caps: map[string]bool{"start": true, "send": true, "assistant": true}})
	agy.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "cwd": cwd, "status": "idle"}}})
	n.untilRow("Agy session listed", id, func(row proto.Session) bool { return row.SessionID == id })
	file := reviewSkill(t, filepath.Join(cwd, ".agents"))
	ref, text := reviewSelection(t, n.ask("skills.list", id, map[string]any{"catalog": true, "skill_owner": "helper", "machine_id": "box", "cwd": cwd}))
	n.must(send, map[string]any{"session_id": id, "origin_known": true, "skill_owner": "helper", "text": text})
	sent := agy.asked(send)
	if len(sent) != 1 {
		t.Fatalf("runtime received %d messages", len(sent))
	}
	var body struct{ Context string }
	if err := json.Unmarshal([]byte(sent[0]), &body); err != nil {
		t.Fatal(err)
	}
	checkSkillInstructions(t, body.Context, file, ref)
}
