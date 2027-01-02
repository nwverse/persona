package codexhierarchy_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testProjectSpace = "codex-project:"
	testDirSpace     = "dir:"
	testCodexAppKind = "codex_app"
)

func testSpaceFolder(s *proto.Session) string {
	if s.Assistant || s.SpaceID == "" {
		return ""
	}
	dir, project := strings.CutPrefix(s.SpaceID, testProjectSpace)
	if !project {
		engine := s.SourceInstanceID == proto.EnginePaseo ||
			s.SourceInstanceID == proto.EngineT3Code ||
			s.SourceInstanceID == proto.EngineCindy
		if s.SourceKind != proto.SourceRuntime || engine {
			return ""
		}
	}
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

func runtimeSession(runtimeID, dir, repoRoot string) proto.Session {
	return proto.Session{
		SourceKind:       proto.SourceRuntime,
		SourceInstanceID: runtimeID,
		SpaceKind:        runtimeID,
		SpaceID:          dir,
		SpaceName:        filepath.Base(dir),
		Cwd:              dir,
		RepoRoot:         repoRoot,
	}
}

func TestPlaceInFoldersWorktreeMergesWithMainRepo(t *testing.T) {
	const (
		mainRepo = "/home/user/repos/app"
		wtDir    = "/home/user/workspace/task-wt-1"
	)
	dirs := map[string]string{
		mainRepo: mainRepo,
		wtDir:    wtDir,
	}
	physical := func(p string) string { return dirs[p] }

	list := []proto.Session{
		runtimeSession("antigravity-desktop", mainRepo, mainRepo),
		runtimeSession("antigravity-desktop", wtDir, mainRepo),
		runtimeSession("agy", wtDir, mainRepo),
		runtimeSession("opencode", wtDir, mainRepo),
		runtimeSession("dsh", wtDir, mainRepo),
		{
			SpaceKind: proto.SourceClaudeDesktop,
			SpaceID:   testProjectSpace + wtDir,
			SpaceName: "task-wt-1",
			Cwd:       wtDir,
			RepoRoot:  mainRepo,
		},
	}

	codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
		physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

	wantID := testProjectSpace + mainRepo
	for i, s := range list {
		if s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 || s.ParentSpaceID != "" {
			t.Errorf("row %d (%s): got (%q, %q, #%d, parent=%q), want (%q, %q, #0, \"\")",
				i, s.SpaceKind, s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, wantID, "app")
		}
	}
}

func TestPlaceInFoldersWorktreeJoinsMainRepoTerminalWorkspace(t *testing.T) {
	const (
		mainRepo = "/home/user/repos/app"
		wtDir    = "/home/user/workspace/task-wt-1"
	)
	dirs := map[string]string{
		mainRepo: mainRepo,
		wtDir:    wtDir,
	}
	physical := func(p string) string { return dirs[p] }

	workspaces := []codexhierarchy.FolderWorkspace{
		codexhierarchy.NewFolderWorkspace(host.Herdr, host.Space{ID: "w1", Label: "app", Number: 1, Cwd: mainRepo}),
	}
	list := []proto.Session{
		runtimeSession("antigravity-desktop", wtDir, mainRepo),
		{
			SpaceKind: proto.SourceClaudeDesktop,
			SpaceID:   testProjectSpace + wtDir,
			SpaceName: "task-wt-1",
			Cwd:       wtDir,
			RepoRoot:  mainRepo,
		},
	}

	codexhierarchy.PlaceInFolders(list, workspaces, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
		physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

	for i, s := range list {
		if s.SpaceID != "w1" || s.SpaceName != "app" || s.SpaceIndex != 1 || s.ParentSpaceID != "" {
			t.Errorf("row %d: got (%q, %q, #%d, parent=%q), want (w1, app, #1, \"\")",
				i, s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID)
		}
	}
}

func TestPlaceInFoldersPreservesExplicitWorktreeWorkspaceAndNonFolderRows(t *testing.T) {
	const (
		mainRepo  = "/home/user/repos/app"
		herdrWT   = "/home/user/workspace/task-wt-1"
		orcaWT    = "/home/user/workspace/task-wt-2"
		otherWT   = "/home/user/workspace/task-wt-3"
		orcaMain  = "app::" + mainRepo
		orcaChild = "app::" + orcaWT
	)
	dirs := map[string]string{
		mainRepo: mainRepo,
		herdrWT:  herdrWT,
		orcaWT:   orcaWT,
		otherWT:  otherWT,
	}
	physical := func(p string) string { return dirs[p] }

	workspaces := []codexhierarchy.FolderWorkspace{
		codexhierarchy.NewFolderWorkspace(host.Herdr, host.Space{ID: "w1", Label: "app", Number: 1, Cwd: mainRepo}),
		codexhierarchy.NewFolderWorkspace(host.Herdr, host.Space{ID: "w5", Label: "wt-ws", Number: 5, Cwd: herdrWT}),
		codexhierarchy.NewFolderWorkspace(host.Orca, host.Space{ID: orcaChild, Label: "task-wt-2", Number: 2, Cwd: orcaWT, ParentID: orcaMain}),
	}
	list := []proto.Session{
		// 0: runtime row in worktree owned by explicit herdr workspace -> stays in w5
		runtimeSession("antigravity-desktop", herdrWT, mainRepo),
		// 1: runtime row in worktree owned by explicit Orca worktree workspace -> stays in orcaChild
		runtimeSession("agy", orcaWT, mainRepo),
		// 2: explicit terminal session in worktree -> untouched (spaceFolder == "")
		{SpaceKind: host.Herdr, SpaceID: "w5", SpaceName: "wt-ws", SpaceIndex: 5, Cwd: otherWT, RepoRoot: mainRepo},
		// 3-5: engine runtime sessions with RepoRoot -> untouched
		runtimeSession(proto.EnginePaseo, otherWT, mainRepo),
		runtimeSession(proto.EngineT3Code, otherWT, mainRepo),
		runtimeSession(proto.EngineCindy, otherWT, mainRepo),
		// 6: assistant session with RepoRoot -> untouched
		{
			SourceKind:       proto.SourceRuntime,
			SourceInstanceID: "agy",
			SpaceKind:        "agy",
			SpaceID:          otherWT,
			SpaceName:        "task-wt-3",
			Cwd:              otherWT,
			RepoRoot:         mainRepo,
			Assistant:        true,
		},
	}

	codexhierarchy.PlaceInFolders(list, workspaces, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
		physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

	if s := list[0]; s.SpaceID != "w5" || s.SpaceName != "wt-ws" || s.SpaceIndex != 5 || s.ParentSpaceID != "" {
		t.Errorf("herdr-owned worktree: got (%q, %q, #%d, parent=%q), want (w5, wt-ws, #5, \"\")",
			s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID)
	}
	if s := list[1]; s.SpaceID != orcaChild || s.SpaceName != "task-wt-2" || s.SpaceIndex != 2 || s.ParentSpaceID != orcaMain {
		t.Errorf("orca-owned worktree: got (%q, %q, #%d, parent=%q), want (%q, task-wt-2, #2, %q)",
			s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, orcaChild, orcaMain)
	}
	if s := list[2]; s.SpaceID != "w5" || s.SpaceName != "wt-ws" || s.SpaceIndex != 5 {
		t.Errorf("terminal row mutated: (%q, %q, #%d)", s.SpaceID, s.SpaceName, s.SpaceIndex)
	}
	for _, idx := range []int{3, 4, 5, 6} {
		s := list[idx]
		if s.SpaceID != otherWT || s.SpaceName != "task-wt-3" {
			t.Errorf("non-folder row %d (%s, assistant=%v) mutated: (%q, %q)",
				idx, s.SpaceKind, s.Assistant, s.SpaceID, s.SpaceName)
		}
	}
}

func TestPlaceInFoldersCodexAppOwnershipNotPollutedByWorktree(t *testing.T) {
	const (
		mainRepo = "/home/user/repos/app"
		wtDir    = "/home/user/workspace/task-wt-1"
	)
	dirs := map[string]string{
		mainRepo: mainRepo,
		wtDir:    wtDir,
	}
	physical := func(p string) string { return dirs[p] }

	t.Run("worktree codex app row before main repo does not overwrite main custom name or index", func(t *testing.T) {
		list := []proto.Session{
			// Listed FIRST with lower SpaceIndex (1 < 2) to prove redirected rows never populate owns.
			{
				SpaceKind:  testCodexAppKind,
				SpaceID:    testProjectSpace + wtDir,
				SpaceName:  "task-wt-1",
				SpaceIndex: 1,
				Cwd:        wtDir,
				RepoRoot:   mainRepo,
			},
			{
				SpaceKind:  testCodexAppKind,
				SpaceID:    testProjectSpace + mainRepo,
				SpaceName:  "My App",
				SpaceIndex: 2,
				Cwd:        mainRepo,
				RepoRoot:   mainRepo,
			},
			runtimeSession("antigravity-desktop", wtDir, mainRepo),
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainRepo
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "My App" || s.SpaceIndex != 2 {
				t.Errorf("row %d: got (%q, %q, #%d), want (%q, %q, #2)",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "My App")
			}
		}
	})

	t.Run("worktree-only codex app row uses main repo basename rather than worktree name", func(t *testing.T) {
		list := []proto.Session{
			{
				SpaceKind:  testCodexAppKind,
				SpaceID:    testProjectSpace + wtDir,
				SpaceName:  "Worktree Custom",
				SpaceIndex: 3,
				Cwd:        wtDir,
				RepoRoot:   mainRepo,
			},
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainRepo
		if s := list[0]; s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 {
			t.Errorf("worktree-only codex row: got (%q, %q, #%d), want (%q, %q, #0)",
				s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "app")
		}
	})
}

func TestPlaceInFoldersSymlinksResolveToPhysicalRepoRoot(t *testing.T) {
	const (
		physMain = "/vol/user/repos/app"
		linkMain = "/home/user/repos/app"
		physWT   = "/vol/user/workspace/task-wt-1"
		linkWT   = "/home/user/workspace/task-wt-1"
	)
	dirs := map[string]string{
		physMain: physMain,
		linkMain: physMain,
		physWT:   physWT,
		linkWT:   physWT,
	}
	physical := func(p string) string { return dirs[p] }

	list := []proto.Session{
		// Main repo reached through symlink with custom Codex App name: physical repoDir == origDir so NOT redirected.
		{
			SpaceKind:  testCodexAppKind,
			SpaceID:    testProjectSpace + linkMain,
			SpaceName:  "Symlink App",
			SpaceIndex: 4,
			Cwd:        linkMain,
			RepoRoot:   physMain,
		},
		// Worktree reached through symlink with symlink RepoRoot.
		runtimeSession("antigravity-desktop", linkWT, linkMain),
		// Worktree by physical path with physical RepoRoot.
		runtimeSession("agy", physWT, physMain),
	}

	codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
		physical, nil, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

	wantID := testProjectSpace + physMain
	for i, s := range list {
		if s.SpaceID != wantID || s.SpaceName != "Symlink App" || s.SpaceIndex != 4 {
			t.Errorf("row %d: got (%q, %q, #%d), want (%q, %q, #4)",
				i, s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "Symlink App")
		}
	}
}

func TestPlaceInFoldersFailClosedBoundaries(t *testing.T) {
	const (
		mainRepo    = "/home/user/repos/app"
		quietMain   = "/home/user/Documents/secret-app"
		quietWT     = "/home/user/Documents/secret-wt"
		liveWT      = "/home/user/workspace/task-wt-1"
		deletedWT   = "/home/user/workspace/deleted-wt"
		deletedBare = "/home/user/workspace/gone"
	)
	dirs := map[string]string{
		mainRepo: mainRepo,
		liveWT:   liveWT,
		// quietMain, quietWT, deletedWT, deletedBare intentionally absent -> rowDir returns "".
	}
	rowDir := func(_ *proto.Session, folder string) string { return dirs[folder] }

	list := []proto.Session{
		// 0: empty RepoRoot -> stays in liveWT's own space
		runtimeSession("antigravity-desktop", liveWT, ""),
		// 1: relative RepoRoot -> fail-closed, stays in liveWT's own space
		runtimeSession("antigravity-desktop", liveWT, "../repos/app"),
		// 2: unresolvable / quiet personal-folder RepoRoot -> fail-closed, stays in liveWT's own space
		runtimeSession("antigravity-desktop", liveWT, quietMain),
		// 3: offline quiet personal folder worktree & RepoRoot (both return "") -> untouched
		{
			SpaceKind: testCodexAppKind,
			SpaceID:   testProjectSpace + quietWT,
			SpaceName: "secret-wt",
			Cwd:       quietWT,
			RepoRoot:  quietMain,
			Status:    proto.StatusOffline,
		},
		// 4: deleted worktree with live RepoRoot -> merges into mainRepo without polluting owns
		{
			SpaceKind:  testCodexAppKind,
			SpaceID:    testProjectSpace + deletedWT,
			SpaceName:  "deleted-wt",
			SpaceIndex: 1,
			Cwd:        deletedWT,
			RepoRoot:   mainRepo,
		},
		// 5: deleted non-git folder with empty RepoRoot -> untouched
		runtimeSession("agy", deletedBare, ""),
	}

	codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
		func(p string) string { return dirs[p] }, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

	want := []struct {
		id, name string
		index    int32
	}{
		{testProjectSpace + liveWT, "task-wt-1", 0},
		{testProjectSpace + liveWT, "task-wt-1", 0},
		{testProjectSpace + liveWT, "task-wt-1", 0},
		{testProjectSpace + quietWT, "secret-wt", 0},
		{testProjectSpace + mainRepo, "app", 0},
		{deletedBare, "gone", 0},
	}
	for i, w := range want {
		s := list[i]
		if s.SpaceID != w.id || s.SpaceName != w.name || s.SpaceIndex != w.index {
			t.Errorf("row %d: got (%q, %q, #%d), want (%q, %q, #%d)",
				i, s.SpaceID, s.SpaceName, s.SpaceIndex, w.id, w.name, w.index)
		}
	}
}

func TestPlaceInFoldersMainCheckoutSubdirectoriesAndLinkedWorktrees(t *testing.T) {
	const (
		mainRepo          = "/home/user/repos/app"
		mainSubdir        = "/home/user/repos/app/packages/ui"
		deletedMainSubdir = "/home/user/repos/app/packages/deleted-ui"
		extWT             = "/home/user/workspace/task-wt-1"
		extWTSubdir       = "/home/user/workspace/task-wt-1/packages/ui"
		nestedWT          = "/home/user/repos/app/.worktrees/wt-1"
		prefixSiblingWT   = "/home/user/repos/app-wt"
		deletedExtWT      = "/home/user/workspace/deleted-wt"
		quietWT           = "/home/user/Documents/secret-wt"
	)
	dirs := map[string]string{
		mainRepo:        mainRepo,
		mainSubdir:      mainSubdir,
		extWT:           extWT,
		extWTSubdir:     extWTSubdir,
		nestedWT:        nestedWT,
		prefixSiblingWT: prefixSiblingWT,
		// deletedMainSubdir, deletedExtWT, quietWT intentionally absent -> rowDir returns "".
	}
	physical := func(p string) string { return dirs[p] }
	rowDir := func(_ *proto.Session, folder string) string { return dirs[folder] }

	t.Run("main checkout subdirectories stay in their own spaces", func(t *testing.T) {
		withWorktree := runtimeSession("antigravity-desktop", mainSubdir, mainRepo)
		withWorktree.Worktree = mainRepo

		withoutWorktree := runtimeSession("agy", mainSubdir, mainRepo)

		list := []proto.Session{
			withWorktree,
			withoutWorktree,
			{
				SpaceKind: proto.SourceClaudeDesktop,
				SpaceID:   testProjectSpace + mainSubdir,
				SpaceName: "ui",
				Cwd:       mainSubdir,
				RepoRoot:  mainRepo,
				Worktree:  mainRepo,
			},
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainSubdir
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "ui" || s.SpaceIndex != 0 {
				t.Errorf("row %d: got (%q, %q, #%d), want (%q, %q, #0)",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "ui")
			}
		}
	})

	t.Run("deleted main checkout subdirectories stay untouched", func(t *testing.T) {
		deletedWithWT := runtimeSession("antigravity-desktop", deletedMainSubdir, mainRepo)
		deletedWithWT.Worktree = mainRepo

		deletedWithoutWT := runtimeSession("agy", deletedMainSubdir, mainRepo)

		deletedDesktopWithWT := proto.Session{
			SpaceKind: testCodexAppKind,
			SpaceID:   testProjectSpace + deletedMainSubdir,
			SpaceName: "deleted-ui",
			Cwd:       deletedMainSubdir,
			RepoRoot:  mainRepo,
			Worktree:  mainRepo,
		}

		list := []proto.Session{deletedWithWT, deletedWithoutWT, deletedDesktopWithWT}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		want := []struct{ id, name string }{
			{deletedMainSubdir, "deleted-ui"},
			{deletedMainSubdir, "deleted-ui"},
			{testProjectSpace + deletedMainSubdir, "deleted-ui"},
		}
		for i, w := range want {
			s := list[i]
			if s.SpaceID != w.id || s.SpaceName != w.name {
				t.Errorf("row %d: got (%q, %q), want (%q, %q)", i, s.SpaceID, s.SpaceName, w.id, w.name)
			}
		}
	})

	t.Run("external worktree subdirectories merge into main repo", func(t *testing.T) {
		withWT := runtimeSession("antigravity-desktop", extWTSubdir, mainRepo)
		withWT.Worktree = extWT

		withoutWT := runtimeSession("agy", extWTSubdir, mainRepo)

		list := []proto.Session{withWT, withoutWT}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainRepo
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 {
				t.Errorf("row %d: got (%q, %q, #%d), want (%q, %q, #0)",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "app")
			}
		}
	})

	t.Run("nested linked worktree inside main repo merges into main repo", func(t *testing.T) {
		nested := runtimeSession("antigravity-desktop", nestedWT, mainRepo)
		nested.Worktree = nestedWT

		list := []proto.Session{nested}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainRepo
		if s := list[0]; s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 {
			t.Errorf("nested worktree: got (%q, %q, #%d), want (%q, %q, #0)",
				s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "app")
		}
	})

	t.Run("prefix-sibling external worktree merges into main repo", func(t *testing.T) {
		sibling := runtimeSession("agy", prefixSiblingWT, mainRepo)

		list := []proto.Session{sibling}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + mainRepo
		if s := list[0]; s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 {
			t.Errorf("prefix-sibling worktree: got (%q, %q, #%d), want (%q, %q, #0)",
				s.SpaceID, s.SpaceName, s.SpaceIndex, wantID, "app")
		}
	})

	t.Run("worktree edge boundaries: deleted worktree merges, quiet or relative worktree fails closed", func(t *testing.T) {
		deletedWTWithField := runtimeSession("antigravity-desktop", deletedExtWT, mainRepo)
		deletedWTWithField.Worktree = deletedExtWT

		liveWithQuietWT := runtimeSession("antigravity-desktop", extWT, mainRepo)
		liveWithQuietWT.Worktree = quietWT

		liveWithRelativeWT := runtimeSession("antigravity-desktop", extWT, mainRepo)
		liveWithRelativeWT.Worktree = "../workspace/task-wt-1"

		list := []proto.Session{deletedWTWithField, liveWithQuietWT, liveWithRelativeWT}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			physical, rowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		want := []struct{ id, name string }{
			{testProjectSpace + mainRepo, "app"},
			{testProjectSpace + extWT, "task-wt-1"},
			{testProjectSpace + extWT, "task-wt-1"},
		}
		for i, w := range want {
			s := list[i]
			if s.SpaceID != w.id || s.SpaceName != w.name {
				t.Errorf("row %d: got (%q, %q), want (%q, %q)", i, s.SpaceID, s.SpaceName, w.id, w.name)
			}
		}
	})

	t.Run("windows-style drive root and backslash keys honor separator boundaries", func(t *testing.T) {
		const (
			winDriveRoot    = "/win/c"
			winDriveSub     = "/win/c/sub"
			winOtherDrive   = "/win/d/sub"
			winApp          = "/win/c/repos/app"
			winAppSub       = "/win/c/repos/app/packages/ui"
			winAppSiblingWT = "/win/c/repos/app-wt"
		)
		winDirs := map[string]string{
			winDriveRoot:    winDriveRoot,
			winDriveSub:     winDriveSub,
			winOtherDrive:   winOtherDrive,
			winApp:          winApp,
			winAppSub:       winAppSub,
			winAppSiblingWT: winAppSiblingWT,
		}
		winKeys := map[string]string{
			winDriveRoot:    `c:\`,
			winDriveSub:     `c:\sub`,
			winOtherDrive:   `d:\sub`,
			winApp:          `c:\repos\app\`,
			winAppSub:       `c:\repos\app\packages\ui`,
			winAppSiblingWT: `c:\repos\app-wt`,
		}
		winPhysical := func(p string) string { return winDirs[p] }
		winFolderKey := func(p string) string { return winKeys[p] }

		list := []proto.Session{
			// 0: subdir under Windows drive root repo -> stays in own space
			runtimeSession("agy", winDriveSub, winDriveRoot),
			// 1: different drive from drive root repo -> merges into drive root repo
			runtimeSession("agy", winOtherDrive, winDriveRoot),
			// 2: subdir under backslash repo root with trailing slash -> stays in own space
			runtimeSession("agy", winAppSub, winApp),
			// 3: prefix sibling on Windows paths -> merges into winApp
			runtimeSession("agy", winAppSiblingWT, winApp),
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			winPhysical, nil, testSpaceFolder, winFolderKey, orcahost.StandsForFolder)

		want := []struct{ id, name string }{
			{testProjectSpace + winDriveSub, "sub"},
			{testProjectSpace + winDriveRoot, "c"},
			{testProjectSpace + winAppSub, "ui"},
			{testProjectSpace + winApp, "app"},
		}
		for i, w := range want {
			s := list[i]
			if s.SpaceID != w.id || s.SpaceName != w.name {
				t.Errorf("row %d: got (%q, %q), want (%q, %q)", i, s.SpaceID, s.SpaceName, w.id, w.name)
			}
		}
	})
}

func TestPlaceInFoldersAncestorFoldersContainingRepoRoot(t *testing.T) {
	const (
		parentDir       = "/home/user/code"
		childApp        = "/home/user/code/app"
		childDocs       = "/home/user/code/docs"
		extWT           = "/home/user/workspace/task-wt-1"
		prefixSiblingWT = "/home/user/code-wt"
	)
	liveDirs := map[string]string{
		parentDir:       parentDir,
		childApp:        childApp,
		childDocs:       childDocs,
		extWT:           extWT,
		prefixSiblingWT: prefixSiblingWT,
	}
	livePhysical := func(p string) string { return liveDirs[p] }
	liveRowDir := func(_ *proto.Session, folder string) string { return liveDirs[folder] }

	t.Run("live ancestor folder without worktree stays in own space", func(t *testing.T) {
		list := []proto.Session{
			runtimeSession("agy", parentDir, childApp),
			{
				SpaceKind: proto.SourceClaudeDesktop,
				SpaceID:   testProjectSpace + parentDir,
				SpaceName: "code",
				Cwd:       parentDir,
				RepoRoot:  childApp,
			},
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			livePhysical, liveRowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + parentDir
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "code" || s.SpaceIndex != 0 || s.ParentSpaceID != "" {
				t.Errorf("row %d: got (%q, %q, #%d, parent=%q), want (%q, %q, #0, \"\")",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, wantID, "code")
			}
		}
	})

	t.Run("live ancestor folder with worktree stays in own space", func(t *testing.T) {
		withWT := runtimeSession("antigravity-desktop", parentDir, childApp)
		withWT.Worktree = extWT
		list := []proto.Session{withWT}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			livePhysical, liveRowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + parentDir
		if s := list[0]; s.SpaceID != wantID || s.SpaceName != "code" || s.SpaceIndex != 0 || s.ParentSpaceID != "" {
			t.Errorf("ancestor with worktree: got (%q, %q, #%d, parent=%q), want (%q, %q, #0, \"\")",
				s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, wantID, "code")
		}
	})

	t.Run("deleted ancestor folder stays untouched", func(t *testing.T) {
		deletedDirs := map[string]string{
			childApp: childApp,
			extWT:    extWT,
			// parentDir intentionally absent -> origDir == "".
		}
		deletedPhysical := func(p string) string { return deletedDirs[p] }
		deletedRowDir := func(_ *proto.Session, folder string) string { return deletedDirs[folder] }

		withWT := runtimeSession("antigravity-desktop", parentDir, childApp)
		withWT.Worktree = extWT
		list := []proto.Session{
			runtimeSession("agy", parentDir, childApp),
			{
				SpaceKind: testCodexAppKind,
				SpaceID:   testProjectSpace + parentDir,
				SpaceName: "code",
				Cwd:       parentDir,
				RepoRoot:  childApp,
			},
			withWT,
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			deletedPhysical, deletedRowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		want := []struct{ id, name string }{
			{parentDir, "code"},
			{testProjectSpace + parentDir, "code"},
			{parentDir, "code"},
		}
		for i, w := range want {
			s := list[i]
			if s.SpaceID != w.id || s.SpaceName != w.name {
				t.Errorf("row %d: got (%q, %q), want (%q, %q)", i, s.SpaceID, s.SpaceName, w.id, w.name)
			}
		}
	})

	t.Run("multiple child repos under same ancestor folder remain merged in ancestor space", func(t *testing.T) {
		list := []proto.Session{
			runtimeSession("antigravity-desktop", parentDir, childApp),
			runtimeSession("agy", parentDir, childDocs),
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			livePhysical, liveRowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + parentDir
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "code" || s.SpaceIndex != 0 || s.ParentSpaceID != "" {
				t.Errorf("row %d: got (%q, %q, #%d, parent=%q), want (%q, %q, #0, \"\")",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, wantID, "code")
			}
		}
	})

	t.Run("prefix-sibling external worktree still redirects to child repo", func(t *testing.T) {
		withWT := runtimeSession("antigravity-desktop", prefixSiblingWT, childApp)
		withWT.Worktree = prefixSiblingWT
		list := []proto.Session{
			runtimeSession("agy", prefixSiblingWT, childApp),
			withWT,
		}

		codexhierarchy.PlaceInFolders(list, nil, host.Herdr, testProjectSpace, testDirSpace, testCodexAppKind,
			livePhysical, liveRowDir, testSpaceFolder, localpath.FolderKey, orcahost.StandsForFolder)

		wantID := testProjectSpace + childApp
		for i, s := range list {
			if s.SpaceID != wantID || s.SpaceName != "app" || s.SpaceIndex != 0 || s.ParentSpaceID != "" {
				t.Errorf("row %d: got (%q, %q, #%d, parent=%q), want (%q, %q, #0, \"\")",
					i, s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID, wantID, "app")
			}
		}
	})
}
