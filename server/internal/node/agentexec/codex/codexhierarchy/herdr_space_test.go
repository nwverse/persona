package codexhierarchy_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssociateHerdrSpacesUniqueMatchAndSubdirectories(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	nonGitRoot := filepath.Join(realBase, "plain-docs")
	nonGitSub := filepath.Join(nonGitRoot, "notes", "2026")
	gitRoot := filepath.Join(realBase, "alpha-repo")
	gitSub := filepath.Join(gitRoot, "pkg", "api")
	for _, dir := range []string{nonGitSub, gitSub, filepath.Join(gitRoot, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkedRoot := filepath.Join(realBase, "plain-link")
	if err := os.Symlink(nonGitRoot, linkedRoot); err != nil {
		t.Fatal(err)
	}

	spaces := []codexhierarchy.HerdrSpace{
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-plain", "Plain", nonGitRoot, "w-parent", 3),
		codexhierarchy.NewHerdrSpace(host.HerdrCore, "hc-alpha", "Alpha", gitRoot, "", 2),
		// Non-Herdr host spaces and dir: groups must be ignored.
		codexhierarchy.NewHerdrSpace(host.Orca, "orca-plain", "OrcaPlain", nonGitRoot, "", 9),
		codexhierarchy.NewHerdrSpace(host.HerdrCore, "dir:"+nonGitRoot, "dir-group", nonGitRoot, "", 8),
	}

	list := []proto.Session{
		{
			SessionID:    "root-plain",
			Agent:        "codex",
			SourceKind:   "codex_app_server",
			Status:       proto.StatusWorking,
			Cwd:          filepath.Join(linkedRoot, "notes", "2026"),
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
		{
			SessionID:       "child-plain",
			Agent:           "codex",
			SourceKind:      "codex_app_server",
			Status:          proto.StatusDone,
			IsSubagent:      true,
			ParentSessionID: "root-plain",
			Cwd:             nonGitSub,
			Capabilities:    &proto.SessionCapabilities{Read: true},
		},
		{
			SessionID:       "grandchild-plain",
			Agent:           "codex",
			SourceKind:      "codex_app_server",
			Status:          proto.StatusOffline,
			IsSubagent:      true,
			ParentSessionID: "child-plain",
			Cwd:             nonGitSub,
			Capabilities:    &proto.SessionCapabilities{Read: true},
		},
		{
			SessionID:    "root-git",
			Agent:        "codex",
			SourceKind:   "codex_app_server",
			Status:       proto.StatusDone,
			Cwd:          gitSub,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
	}

	codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, nil)

	rootPlain := list[0]
	if rootPlain.SpaceKind != host.Herdr || rootPlain.SpaceID != "w-plain" || rootPlain.SpaceName != "Plain" ||
		rootPlain.SpaceIndex != 3 || rootPlain.ParentSpaceID != "w-parent" || rootPlain.SpaceRole != proto.SessionSpaceOrdinary {
		t.Fatalf("plain root placement = %+v", rootPlain)
	}
	if rootPlain.PaneID != "" || rootPlain.WorkspaceID != "" || rootPlain.Capabilities.Terminal {
		t.Fatalf("plain root gained terminal placement or capability: pane=%q ws=%q caps=%+v",
			rootPlain.PaneID, rootPlain.WorkspaceID, rootPlain.Capabilities)
	}
	for _, child := range []proto.Session{list[1], list[2]} {
		if child.SpaceKind != host.Herdr || child.SpaceID != "w-plain" || child.SpaceName != "Plain" ||
			child.SpaceIndex != 3 || child.ParentSpaceID != "w-parent" || child.RootSessionID != "root-plain" {
			t.Fatalf("delegated child did not inherit root placement: %+v", child)
		}
	}
	rootGit := list[3]
	if rootGit.SpaceKind != host.HerdrCore || rootGit.SpaceID != "hc-alpha" || rootGit.SpaceName != "Alpha" || rootGit.SpaceIndex != 2 {
		t.Fatalf("git root placement = %+v", rootGit)
	}
}

func TestAssociateHerdrSpacesAmbiguousExplicitOfflineExitedAndHomeGuard(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	ambigDir := filepath.Join(realBase, "shared")
	uniqueDir := filepath.Join(realBase, "unique")
	homeSub := filepath.Join(realBase, "other-project")
	for _, dir := range []string{ambigDir, uniqueDir, homeSub} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	spaces := []codexhierarchy.HerdrSpace{
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-home", "~", realBase, "", 1),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-a", "Task A", ambigDir, "", 2),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-b", "Task B", ambigDir, "", 3),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-u", "Unique", uniqueDir, "", 4),
	}

	exited := map[string]bool{"exited-working": true}
	list := []proto.Session{
		// Ambiguous: two Herdr spaces share ambigDir.
		{SessionID: "ambig", Agent: "codex", Status: proto.StatusWorking, Cwd: ambigDir},
		// Explicit terminal/workspace placement must be preserved.
		{SessionID: "explicit-space", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir, SpaceKind: "codex_app", SpaceID: "codex-project:/other", SpaceName: "Other"},
		{SessionID: "explicit-pane", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir, PaneID: "w9:p1", WorkspaceID: "w9"},
		// Offline/interrupted must never be associated.
		{SessionID: "offline", Agent: "codex", Status: proto.StatusOffline, Cwd: uniqueDir},
		{SessionID: "interrupted", Agent: "codex", Status: proto.StatusInterrupted, Cwd: uniqueDir},
		// Exited thread (even transiently working from phone message) must NEVER be associated.
		{SessionID: "exited-working", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir},
		{SessionID: "exited-child", Agent: "codex", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "exited-working", Cwd: uniqueDir},
		// Home directory workspace must not swallow subdirectories of other projects,
		// but exact home cwd still matches.
		{SessionID: "under-home", Agent: "codex", Status: proto.StatusWorking, Cwd: homeSub},
		{SessionID: "at-home", Agent: "codex", Status: proto.StatusWorking, Cwd: realBase},
	}

	codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, func(id string) bool { return exited[id] })

	for _, idx := range []int{0, 3, 4, 5, 6, 7} {
		if list[idx].SpaceID != "" {
			t.Errorf("%s unexpectedly placed into %q", list[idx].SessionID, list[idx].SpaceID)
		}
	}
	if list[1].SpaceID != "codex-project:/other" || list[1].SpaceKind != "codex_app" {
		t.Errorf("explicit space overwritten: %+v", list[1])
	}
	if list[2].SpaceID != "" || list[2].PaneID != "w9:p1" || list[2].WorkspaceID != "w9" {
		t.Errorf("explicit pane modified: %+v", list[2])
	}
	if list[8].SpaceID != "w-home" || list[8].SpaceIndex != 1 {
		t.Errorf("exact home cwd did not match home workspace: %+v", list[8])
	}
}
