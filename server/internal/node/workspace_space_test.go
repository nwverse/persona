package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestSpaceWorkspaceSiblingIsolationReuseAndClaudeAccess(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: state}
	req := nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_space123", Slug: "example-space", SpaceDir: space, TargetSubpath: "trips",
		Categories: []string{"health"}, CategoriesKnown: true,
	}
	created, err := n.prepareSpaceWorkspace(context.Background(), req)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := filepath.Join(state, "space-work", "example-space", "todo_space123")
	if created.Path != want {
		t.Fatalf("path = %q, want %q", created.Path, want)
	}
	if strings.HasPrefix(created.Path, space+string(filepath.Separator)) {
		t.Fatalf("managed cwd %q is a descendant of the Space %q", created.Path, space)
	}
	if st, err := os.Stat(created.Path); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("managed dir stat=%v err=%v", st, err)
	}
	if st, err := os.Stat(filepath.Join(space, "trips")); err != nil || !st.IsDir() {
		t.Fatalf("target subdirectory was not created: %v", err)
	}
	if err := n.guardAgentDirectory(context.Background(), created.Path); err != nil {
		t.Fatalf("guard rejected managed space-work dir: %v", err)
	}
	note := filepath.Join(created.Path, "notes.md")
	if err := os.WriteFile(note, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	reused, err := n.prepareSpaceWorkspace(context.Background(), req)
	if err != nil || !reused.Reused || reused.Created {
		t.Fatalf("reuse=%+v err=%v", reused, err)
	}
	if raw, err := os.ReadFile(note); err != nil || string(raw) != "keep" {
		t.Fatalf("reuse disturbed work: %q %v", raw, err)
	}

	settingsPath, dirs, err := n.applySpaceClaudeLaunch(context.Background(), "claude", created.Path, "", nil)
	if err != nil {
		t.Fatalf("Claude Space settings: %v", err)
	}
	if len(dirs) != 1 || dirs[0] != space {
		t.Fatalf("additional dirs = %v, want %q", dirs, space)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	excludes, _ := settings["claudeMdExcludes"].([]any)
	joined := strings.Builder{}
	for _, item := range excludes {
		joined.WriteString(item.(string))
		joined.WriteByte('\n')
	}
	for _, suffix := range []string{"CLAUDE.md", "AGENTS.md", filepath.Join(".claude", "**")} {
		if !strings.Contains(joined.String(), suffix) {
			t.Errorf("claudeMdExcludes lacks %q: %v", suffix, excludes)
		}
	}
	env, _ := settings["env"].(map[string]any)
	if env[categoriesEnv] != "health" {
		t.Errorf("PERSONA_CATEGORIES = %v, want health", env[categoriesEnv])
	}
	fastPath, err := n.claudeFastModeSettings(context.Background(), "claude", settingsPath, created.Path)
	if err != nil {
		t.Fatalf("fast mode settings: %v", err)
	}
	fastRaw, err := os.ReadFile(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	var fast map[string]any
	if err := json.Unmarshal(fastRaw, &fast); err != nil {
		t.Fatal(err)
	}
	if fast["fastMode"] != true || fast["claudeMdExcludes"] == nil || fast["permissions"] == nil || fast["env"] == nil {
		t.Fatalf("fast-mode settings dropped Space isolation: %+v", fast)
	}
}

func TestSpaceWorkspaceRejectsForeignSpaceAndControlSubpaths(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	own := filepath.Join(state, "tracks", "example-space")
	other := filepath.Join(state, "tracks", "other-space")
	for _, dir := range []string{own, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	n := &Node{home: home, dir: state}
	base := nodeproto.SpaceWorkspaceRequest{TodoID: "todo_space123", Slug: "example-space", SpaceDir: own, DryRun: true}
	for _, sub := range []string{".space/history", ".claude/settings.json", "CLAUDE.md", "AGENTS.md", "../private"} {
		req := base
		req.TargetSubpath = sub
		if _, err := n.prepareSpaceWorkspace(context.Background(), req); err == nil {
			t.Errorf("accepted forbidden target subpath %q", sub)
		}
	}
	foreign := base
	foreign.SpaceDir = other
	if _, err := n.prepareSpaceWorkspace(context.Background(), foreign); rpcCode(err) != "cross_space" {
		t.Fatalf("foreign Space error = %v, want cross_space", err)
	}
	for _, invalid := range []string{
		state,
		filepath.Join(state, "tracks"),
		filepath.Join(state, "profiles"),
		filepath.Join(state, "assistant"),
	} {
		if err := os.MkdirAll(invalid, 0o700); err != nil {
			t.Fatal(err)
		}
		foreign.SpaceDir = invalid
		if _, err := n.prepareSpaceWorkspace(context.Background(), foreign); err == nil {
			t.Fatalf("accepted non-Space data root %q", invalid)
		}
	}
}

func TestSpaceLaunchContextIgnoresForgedReceiptOutsideManagedTree(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(filepath.Join(project, scratchMetaDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	fileID, err := workspaceFileID(project)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(spaceWorkspaceReceipt{TodoID: "project", Slug: "example-space", Path: project,
		SpaceDir: filepath.Join(state, "tracks", "example-space"), FileID: fileID})
	if err := os.WriteFile(filepath.Join(project, scratchMetaDirName, "project.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: state}
	settings, dirs, err := n.applySpaceClaudeLaunch(context.Background(), "claude", project, "", nil)
	if err != nil || settings != "" || len(dirs) != 0 {
		t.Fatalf("ordinary project accepted a forged Space receipt: settings=%q dirs=%v err=%v", settings, dirs, err)
	}
}
