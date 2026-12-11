package node

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// All paths here are synthetic: home is a name that does not exist, and the caches' readers are fakes that fail the
// test if they run, so nothing below touches a real folder (#29180).
const fakeHome = "/nonexistent-home/example"

func TestInPersonalFolder(t *testing.T) {
	for _, tc := range []struct {
		goos, path string
		want       bool
	}{
		{"darwin", fakeHome + "/Documents/project", true},
		{"darwin", fakeHome + "/Downloads", true},
		{"darwin", fakeHome + "/Desktop/a/b", true},
		{"darwin", fakeHome + "/documents/project", true}, // case-insensitive volume
		{"darwin", fakeHome + "/DocumentsArchive/project", false},
		{"darwin", fakeHome + "/src/project", false},
		{"darwin", fakeHome, false},
		{"darwin", "/nonexistent-home/other/Documents/x", false},
		{"darwin", fakeHome + "/../other/Documents", false},
		{"darwin", "Documents/project", false},
		{"linux", fakeHome + "/Documents/project", false},
		{"windows", fakeHome + "/Documents/project", false},
	} {
		if got := inPersonalFolder(tc.goos, fakeHome, tc.path); got != tc.want {
			t.Errorf("inPersonalFolder(%q, %q) = %v, want %v", tc.goos, tc.path, got, tc.want)
		}
	}
	if inPersonalFolder("darwin", "", fakeHome+"/Documents") {
		t.Error("no home: nothing is a personal folder")
	}
}

// withFakeGitCaches replaces both git caches with ones whose reader counts its calls.
func withFakeGitCaches(t *testing.T) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	read := func(cwd string) gitPlace {
		reads.Add(1)
		return gitPlace{root: cwd, worktree: cwd, branch: "main"}
	}
	swap(t, &gitPlaces, newGitPlaceCache(read))
	swap(t, &physicalDirs, newGitPlaceCache(read))
	return &reads
}

func TestOfflinePersonalFolderRowStartsNoRead(t *testing.T) {
	swap(t, &listGOOS, "darwin")
	reads := withFakeGitCaches(t)
	n := &Node{home: fakeHome}
	for _, cwd := range []string{"~/Documents/project", fakeHome + "/Downloads/x", fakeHome + "/Desktop"} {
		for _, status := range []string{proto.StatusOffline, proto.StatusInterrupted} {
			s := proto.Session{SessionID: "s", Cwd: cwd, Status: status, RepoRoot: "kept-by-host"}
			filled := false
			n.enrichListedWorkspace(&s, false, func() { filled = true })
			if filled {
				t.Fatalf("%s %s: optional enrichment ran", status, cwd)
			}
			if s.Cwd != cwd || s.RepoRoot != "kept-by-host" || s.WorkspaceCwd != "" {
				t.Fatalf("%s %s: row changed: %+v", status, cwd, s)
			}
		}
	}
	time.Sleep(20 * time.Millisecond) // a background read would have started by now
	if got := reads.Load(); got != 0 {
		t.Fatalf("cache readers ran %d times", got)
	}
	if len(gitPlaces.entries) != 0 || len(physicalDirs.entries) != 0 {
		t.Fatal("a cache entry was created")
	}
}

// What an earlier read left (a live session in the same folder) still labels the offline row.
func TestOfflinePersonalFolderRowUsesCachedLabels(t *testing.T) {
	swap(t, &listGOOS, "darwin")
	reads := withFakeGitCaches(t)
	cwd := fakeHome + "/Documents/project"
	gitPlaces.entries[cwd] = &gitPlaceEntry{place: gitPlace{root: cwd, worktree: cwd, branch: "feature"}, at: time.Now().Add(-time.Hour)}
	n := &Node{home: fakeHome}
	n.workspaceDirs.entries = map[string]workspaceDirectoryEntry{cwd: {cwd: cwd, at: time.Now().Add(-time.Hour)}}

	s := proto.Session{SessionID: "s", Cwd: cwd, Status: proto.StatusOffline}
	n.enrichListedWorkspace(&s, false, func() { t.Fatal("optional enrichment ran") })
	if s.WorkspaceCwd != cwd || s.RepoRoot != cwd || s.Worktree != cwd || s.Branch != "feature" {
		t.Fatalf("cached labels not applied: %+v", s)
	}
	time.Sleep(20 * time.Millisecond)
	if got := reads.Load(); got != 0 {
		t.Fatalf("a stale entry was refreshed (%d reads)", got)
	}
}

func TestListedWorkspaceEnrichedOutsideTheRule(t *testing.T) {
	for _, tc := range []struct {
		name, goos, cwd, status string
		live                    bool
	}{
		{"live row", "darwin", fakeHome + "/Documents/p", proto.StatusOffline, true},
		{"working row", "darwin", fakeHome + "/Documents/p", proto.StatusWorking, false},
		{"idle row", "darwin", fakeHome + "/Documents/p", proto.StatusIdle, false},
		{"ordinary folder", "darwin", fakeHome + "/src/p", proto.StatusOffline, false},
		{"other platform", "linux", fakeHome + "/Documents/p", proto.StatusOffline, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			swap(t, &listGOOS, tc.goos)
			n := &Node{home: fakeHome}
			s := proto.Session{SessionID: "s", Cwd: tc.cwd, Status: tc.status}
			filled := false
			n.enrichListedWorkspace(&s, tc.live, func() { filled = true })
			if !filled {
				t.Fatal("enrichment skipped")
			}
		})
	}
}
