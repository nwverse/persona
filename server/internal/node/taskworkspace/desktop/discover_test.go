package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/proto"
)

const testProjectSpace = "codex-project:"

func TestDesktopWorkspacesWithoutTerminalOrSessions(t *testing.T) {
	home := physicalTempDir(t)
	root := filepath.Join(home, "code", "app")
	other := filepath.Join(home, "code", "other")
	for _, dir := range []string{root, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	codex := &fakeCodexSources{
		home: filepath.Join(home, ".codex"), readable: true,
		projects: map[string]appdb.CodexAppProject{
			"first": appdb.NewCodexAppProject("Renamed project", []string{root}),
			"multi": appdb.NewCodexAppProject("Two directories", []string{other, root, other}),
			"empty": appdb.NewCodexAppProject("No directory yet", nil),
		},
		order: []string{"empty", "first", "multi"},
	}
	svc := newTestService(home, false, false, codex, nil)
	got, sources, errs := svc.Workspaces()
	if sources != 1 || len(errs) != 0 || len(got) != 4 {
		t.Fatalf("desktop-only catalog = %+v, sources=%d errors=%+v", got, sources, errs)
	}
	if empty := got[0]; empty.Title != "No directory yet" || empty.Index != 1 || empty.Cwd != "" || empty.Available {
		t.Fatalf("empty project = %+v", empty)
	}
	first := got[1]
	if first.Title != "Renamed project" || first.Source != "codex_app" || first.SourceID != first.ProjectID ||
		first.Cwd != root || !first.Online || !first.Available || first.Index != 2 {
		t.Fatalf("saved project = %+v", first)
	}
	if got[2].ProjectID != got[3].ProjectID || got[2].ID == got[3].ID {
		t.Fatalf("multi-root identity = %+v", got[2:])
	}
}

func TestDesktopWorkspacesRespectScopeAndBlockedDirectories(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "private")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	codex := &fakeCodexSources{
		home: filepath.Join(home, ".codex"), readable: true,
		projects: map[string]appdb.CodexAppProject{
			"p": appdb.NewCodexAppProject("Project", []string{root}),
		},
		order: []string{"p"},
	}
	ports := &fakeDesktopPorts{blocked: map[string]bool{}, launchers: map[string]launcherResult{}}
	scoped := newTestService(home, true, false, codex, ports)
	if projects, sources, errs := scoped.Workspaces(); len(projects) != 0 || sources != 0 || len(errs) != 0 {
		t.Fatalf("scoped node discovered desktop projects: %+v %d %+v", projects, sources, errs)
	}
	ports.blocked[root] = true
	svc := newTestService(home, false, false, codex, ports)
	projects, sources, errs := svc.Workspaces()
	if len(projects) != 0 || sources != 1 || len(errs) != 0 {
		t.Fatalf("blocked directory listed: %+v %d %+v", projects, sources, errs)
	}
}

func TestMissingCodexProjectsIsNotAnEmptySuccessfulSource(t *testing.T) {
	home := physicalTempDir(t)
	codex := &fakeCodexSources{home: filepath.Join(home, ".codex"), readable: true}
	codex.projects = nil
	svc := newTestService(home, false, false, codex, nil)
	rows, sources, failures := svc.Workspaces()
	if len(rows) != 0 || sources != 0 || len(failures) != 0 {
		t.Fatalf("missing saved project source = %+v, sources=%d failures=%+v", rows, sources, failures)
	}
}

func TestClaudeDesktopProjectRootUsesGitSharedDirectory(t *testing.T) {
	home := physicalTempDir(t)
	root := filepath.Join(home, "project")
	linked := filepath.Join(home, "linked")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init")
	runGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Initial")
	runGit(t, root, "worktree", "add", "--detach", linked)
	index := claudeDesktopIndexWithAbout(testSID_A, linked)
	ports := &fakeDesktopPorts{launchers: map[string]launcherResult{}}
	svc := newTestService(home, false, true, nil, ports)
	s := proto.Session{SessionID: testSID_A, Agent: "claude", Cwd: linked}
	svc.DecorateSession(&s, index, map[string]string{})
	if s.RepoRoot != root || s.SpaceID != testProjectSpace+realPathOf(root) || s.SpaceName != "project" || s.Cwd != linked {
		t.Fatalf("linked desktop session = %+v", s)
	}
}

func TestClaudeDesktopOriginalProjectCatalogSource(t *testing.T) {
	home := physicalTempDir(t)
	original := filepath.Join(home, "app")
	running := filepath.Join(home, "worktree")
	for _, dir := range []string{original, running} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, desktop := useDesktopDirs(t)
	entry := filepath.Join(desktop, "claude-code-sessions", "account", "org", "local_"+testSID_A+".json")
	desktopCatalogJSON(t, entry, map[string]any{"sessionId": "local_" + testSID_A, "cliSessionId": testSID_A,
		"title": "Saved title", "cwd": running, "originCwd": original})

	svc := newTestService(home, false, true, nil, nil)
	projects, sources, errs := svc.Workspaces()
	if sources != 1 || len(projects) != 1 || len(errs) != 0 {
		t.Fatalf("Claude catalog = %+v, %d, %+v", projects, sources, errs)
	}
	workspace := projects[0]
	wantSpaceID := testProjectSpace + realPathOf(original)
	if workspace.Source != proto.SourceClaudeDesktop || workspace.SourceID != wantSpaceID ||
		workspace.Cwd != realPathOf(original) || workspace.Title != "app" || !workspace.Available {
		t.Fatalf("Claude project = %+v", workspace)
	}
}

func TestClaudeDesktopDirectoryProjectsExcludeHomeAndAncestors(t *testing.T) {
	home := physicalTempDir(t)
	root := filepath.Join(home, "project")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	_, desktopDir := useDesktopDirs(t)
	index := claudeDesktopIndexEmpty()
	n := newTestService(home, false, true, nil, nil)
	for _, cwd := range []string{home, filepath.Dir(home), root} {
		id := newUUIDForTest(t)
		index.About[id] = aboutWithCwd(cwd)
		desktopCatalogJSON(t, filepath.Join(desktopDir, "claude-code-sessions", "account", "org", "local_"+id+".json"),
			map[string]any{"cliSessionId": id, "cwd": cwd})
		s := proto.Session{SessionID: id, Agent: "claude", Cwd: cwd}
		n.DecorateSession(&s, index, map[string]string{})
		if cwd == root {
			if s.SpaceKind != proto.SourceClaudeDesktop || s.SpaceID != testProjectSpace+root {
				t.Errorf("project directory placement = %+v", s)
			}
		} else if s.SpaceKind != "" || s.SpaceID != "" {
			t.Errorf("home or ancestor became a project: %+v", s)
		}
	}
	rows, sources, errs := n.Workspaces()
	if len(rows) != 1 || sources != 1 || len(errs) != 0 || rows[0].SourceID != testProjectSpace+root || rows[0].Cwd != root {
		t.Fatalf("directory catalog should omit home and ancestors: %+v, %d, %+v", rows, sources, errs)
	}
}

func TestClaudeDesktopDecorationPreservesOwnedSpaces(t *testing.T) {
	home := physicalTempDir(t)
	environment := desktopEnvironmentID("profile", "account", "saved")
	index := claudeDesktopIndexWithEnvironment(testSID_A, home, environment)
	svc := newTestService(home, false, true, nil, nil)
	for _, row := range []proto.Session{
		{SessionID: testSID_A, Agent: "claude", SourceKind: proto.SourceClaudeDesktop, Cwd: home, SpaceKind: "herdr", SpaceID: "w1", SpaceName: "Release"},
		{SessionID: testSID_A, Agent: "claude", SourceKind: proto.SourceClaudeDesktop, Cwd: home, Assistant: true},
	} {
		before := row
		svc.DecorateSession(&row, index, map[string]string{})
		if row.SpaceKind != before.SpaceKind || row.SpaceID != before.SpaceID || row.SpaceName != before.SpaceName {
			t.Errorf("desktop index changed an owned space: %+v, before %+v", row, before)
		}
	}
	// An explicitly saved environment is still a project when its folder is home.
	row := proto.Session{SessionID: testSID_A, Agent: "claude", Cwd: home}
	svc.DecorateSession(&row, index, map[string]string{})
	if row.SpaceKind != proto.SourceClaudeDesktop || row.SpaceID != environment || row.SpaceName != "Saved environment" {
		t.Fatalf("explicit environment lost its identity: %+v", row)
	}
}

func TestDecorateTerminalOwnedSessionUntouched(t *testing.T) {
	home := physicalTempDir(t)
	index := claudeDesktopIndexWithAbout(testSID_A, home)
	svc := newTestService(home, false, true, nil, nil)
	row := proto.Session{SessionID: testSID_A, Agent: "claude", PaneID: "w1:p1", SpaceID: "terminal", Cwd: home}
	svc.DecorateSession(&row, index, map[string]string{})
	if row.SpaceID != "terminal" || row.SourceKind != "" {
		t.Fatalf("desktop index took a terminal-owned session: %+v", row)
	}
}

func desktopEnvironmentFixture(id, name, cwd string, additional ...string) map[string]any {
	return map[string]any{"id": id, "name": name, "createdAt": 1, "lastUsedAt": 2,
		"target": map[string]any{"kind": "local", "cwd": cwd, "additionalFolders": additional}, "settings": map[string]any{}}
}

func TestClaudeNativeEnvironmentsWithoutSessions(t *testing.T) {
	home := physicalTempDir(t)
	profile, _ := useDesktopDirs(t)
	root, other := filepath.Join(home, "source"), filepath.Join(home, "assets")
	for _, dir := range []string{root, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	desktopCatalogJSON(t, filepath.Join(profile, "ccd-session-presets.json"), map[string]any{
		"byAccount": map[string]any{"account": map[string]any{"presets": []any{
			desktopEnvironmentFixture("first", "Product research", root),
			desktopEnvironmentFixture("second", "Release work", root, other),
		}}},
	})
	svc := newTestService(home, false, true, nil, nil)
	rows, sources, errs := svc.Workspaces()
	if len(rows) != 3 || sources != 1 || len(errs) != 0 {
		t.Fatalf("saved environments without sessions = %+v, %d, %+v", rows, sources, errs)
	}
	if a, b, c := rows[0], rows[1], rows[2]; a.Title != "Product research" || b.Title != "Release work" || c.Title != b.Title ||
		a.SourceID == b.SourceID || b.SourceID != c.SourceID || b.ID == c.ID ||
		a.SourceID != desktopEnvironmentID(profile, "account", "first") || a.SourceID != a.ProjectID ||
		a.Cwd != root || b.Cwd != root || c.Cwd != other || !a.Available || !c.Available {
		t.Fatalf("native names and root identities = %+v", rows)
	}
	scoped := newTestService(home, true, true, nil, nil)
	if rows, sources, _ := scoped.Workspaces(); len(rows) != 0 || sources != 0 {
		t.Fatal("scoped node discovered native desktop environments")
	}
}

func TestClaudeNativeEnvironmentAndDirectorySessionKeepDistinctProjects(t *testing.T) {
	home := physicalTempDir(t)
	root := filepath.Join(home, "project")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	profile, _ := useDesktopDirs(t)
	desktopCatalogJSON(t, filepath.Join(profile, "ccd-session-presets.json"), map[string]any{
		"byAccount": map[string]any{"account": map[string]any{"presets": []any{
			desktopEnvironmentFixture("saved", "Saved environment", root),
		}}},
	})
	for id, environment := range map[string]string{testSID_A: "saved", testSID_B: ""} {
		desktopCatalogJSON(t, filepath.Join(profile, "claude-code-sessions", "account", "org", "local_"+id+".json"),
			map[string]any{"cliSessionId": id, "cwd": root, "startedFromEnvironmentId": environment})
	}
	svc := newTestService(home, false, true, nil, nil)
	rows, _, errs := svc.Workspaces()
	if len(rows) != 2 || len(errs) != 0 {
		t.Fatalf("saved environment must not hide an unbound directory project: %+v, %+v", rows, errs)
	}
	index := readIndex(home)
	for id, project := range map[string]string{
		testSID_A: desktopEnvironmentID(profile, "account", "saved"),
		testSID_B: testProjectSpace + root,
	} {
		s := proto.Session{SessionID: id, Agent: "claude", Cwd: root}
		svc.DecorateSession(&s, index, map[string]string{})
		if s.SpaceID != project {
			t.Fatalf("session %s acquired another project's identity: %+v, want %q", id, s, project)
		}
		found := false
		for _, row := range rows {
			if row.Source == s.SpaceKind && row.SourceID == s.SpaceID && row.Cwd == root {
				found = true
			}
		}
		if !found {
			t.Errorf("session %s has no exact catalog project: %+v, catalog %+v", id, s, rows)
		}
	}
}

func TestClaudeNativeEnvironmentFailureKeepsSessionDiscovery(t *testing.T) {
	home := physicalTempDir(t)
	profile, _ := useDesktopDirs(t)
	root := filepath.Join(home, "project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(profile, "claude-code-sessions", "account", "org", "local_"+testSID_A+".json")
	desktopCatalogJSON(t, entry, map[string]any{"cliSessionId": testSID_A, "cwd": root, "startedFromEnvironmentId": true})
	if err := os.WriteFile(filepath.Join(profile, "ccd-session-presets.json"), []byte(`{"byAccount":`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newTestService(home, false, true, nil, nil)
	rows, sources, errs := svc.Workspaces()
	if len(rows) != 1 || sources != 1 || len(errs) != 1 || rows[0].Cwd != root || rows[0].SourceID != testProjectSpace+realPathOf(root) {
		t.Fatalf("corrupt mirror must preserve directory discovery: %+v, %d, %+v", rows, sources, errs)
	}
	if !readIndex(home).Visible[testSID_A] {
		t.Fatal("invalid optional environment membership hid a readable session")
	}
}
