package sessioncache_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

func TestBuildCatalogMergesWorktreeSpaceAndKeepsExplicitWorkspaceSeparate(t *testing.T) {
	const (
		machineID = "m1"
		mainRepo  = "/home/user/repos/app"
		wtMerged  = "/home/user/workspace/task-wt-1"
		wtOwned   = "/home/user/workspace/task-wt-2"
		projSpace = "codex-project:" + mainRepo
	)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	sessions := []proto.Session{
		{
			SessionID: "s-main",
			Agent:     "antigravity-desktop",
			Title:     "Main checkout",
			Cwd:       mainRepo,
			RepoRoot:  mainRepo,
			Worktree:  mainRepo,
			Branch:    "main",
			SpaceID:   projSpace,
			SpaceName: "app",
			State:     proto.StateIdle,
			UpdatedAt: now.Add(-2 * time.Minute),
		},
		{
			SessionID: "s-wt-merged",
			Agent:     "antigravity-desktop",
			Title:     "External worktree merged",
			Cwd:       wtMerged,
			RepoRoot:  mainRepo,
			Worktree:  wtMerged,
			Branch:    "feature/task-1",
			SpaceID:   projSpace,
			SpaceName: "app",
			State:     proto.StateNeedsYou,
			UpdatedAt: now.Add(-time.Minute),
		},
		{
			SessionID: "s-wt-explicit",
			Agent:     "claude",
			Title:     "Explicit worktree workspace",
			Cwd:       wtOwned,
			RepoRoot:  mainRepo,
			Worktree:  wtOwned,
			Branch:    "feature/task-2",
			SpaceID:   "w5",
			SpaceName: "wt-ws",
			State:     proto.StateIdle,
			UpdatedAt: now,
		},
	}

	var index sessionlist.Index
	items := make([]sessionlist.Item, 0, len(sessions))
	spaceRows := make([]sessioncache.SpaceRow, 0, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("marshal %s: %v", s.SessionID, err)
		}
		items = append(items, sessionlist.IndexedRow(
			machineID,
			sessionlist.ListID(machineID, s.SessionID),
			s,
			false, "", "", "",
			proto.SessionChildren{},
			raw,
			sessionlist.Item{},
		))
		spaceRows = append(spaceRows, sessioncache.SpaceRow{
			MachineID:    machineID,
			SpaceID:      s.SpaceID,
			WorkspaceID:  s.WorkspaceID,
			SpaceName:    s.SpaceName,
			SpaceRole:    s.SpaceRole,
			WorkspaceCwd: s.WorkspaceCwd,
			Cwd:          s.Cwd,
		})
	}
	index.Replace(machineID, items)

	counts, err := index.PlaceCounts(sessionlist.Options{})
	if err != nil {
		t.Fatalf("PlaceCounts: %v", err)
	}
	attrs := sessioncache.CollectSpaceAttrs(spaceRows, counts.Group)
	catalog := sessioncache.BuildCatalog(counts, func(string) bool { return true }, map[sessionlist.Place]string{}, attrs)

	if catalog.Total != 3 {
		t.Fatalf("catalog.Total = %d, want 3", catalog.Total)
	}
	if len(catalog.Projects) != 1 {
		t.Fatalf("len(catalog.Projects) = %d, want 1 (%+v)", len(catalog.Projects), catalog.Projects)
	}
	proj := catalog.Projects[0]
	if proj.Name != "app" || proj.Total != 3 || proj.NeedsYou != 1 || len(proj.Places) != 1 || proj.Places[0].Path != mainRepo {
		t.Fatalf("unexpected project: %+v", proj)
	}

	if len(catalog.Spaces) != 2 {
		t.Fatalf("len(catalog.Spaces) = %d, want 2 (%+v)", len(catalog.Spaces), catalog.Spaces)
	}
	merged := catalog.Spaces[0]
	if merged.MachineID != machineID || merged.ID != projSpace || merged.Name != "app" || merged.Total != 2 || merged.NeedsYou != 1 {
		t.Fatalf("merged space = %+v, want (machine=%q, id=%q, name=%q, total=2, needs_you=1)",
			merged, machineID, projSpace, "app")
	}
	explicit := catalog.Spaces[1]
	if explicit.MachineID != machineID || explicit.ID != "w5" || explicit.Name != "wt-ws" || explicit.Total != 1 || explicit.NeedsYou != 0 {
		t.Fatalf("explicit workspace = %+v, want (machine=%q, id=%q, name=%q, total=1, needs_you=0)",
			explicit, machineID, "w5", "wt-ws")
	}
}
