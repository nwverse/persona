package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An active agent in a home is no reuse target for new work in that home or below it, and the same path on another
// machine is another directory; a repository on the same machine still names its agent.
func TestReuseHintsSkipHostDirsAndOtherMachines(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.devices = []Device{
		{ID: "box", Name: "box", Home: "/home/me", HomeReal: "/data/home/me", Online: true, Reachable: true},
		{ID: "other", Name: "other", Home: "/home/me", Online: true, Reachable: true},
	}
	todo, err := s.createTodo(ctx, "Rotate host logs", "notes", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ session, cwd string }{{"home0001", "/data/home/me"}, {"repo0001", "/code/app"}} {
		if err := s.linkTodoAgent(ctx, todo.ID, "box", link.session, todo.Title, link.cwd, "claude"); err != nil {
			t.Fatal(err)
		}
	}
	f.setSessions("box",
		proto.Session{SessionID: "home0001", Status: proto.StatusWorking, State: proto.StateWorking},
		proto.Session{SessionID: "repo0001", Status: proto.StatusWorking, State: proto.StateWorking})
	f.setSessions("other")
	for _, tc := range []struct {
		machine, cwd string
		want         []string
	}{
		{machine: "box", cwd: "/data/home/me"},
		{machine: "box", cwd: "~"},
		{machine: "box", cwd: "/data/home/me/src/app"},
		{machine: "other", cwd: "/code/app"},
		{machine: "box", cwd: "/code/app/sub", want: []string{"repo0001"}},
		{machine: "", cwd: "/code/app", want: []string{"repo0001"}},
	} {
		var got []string
		for _, h := range s.reuseHints(ctx, "conv1", tc.machine, tc.cwd, 4) {
			got = append(got, h.sessionID)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("reuseHints(%q, %q) = %v, want %v", tc.machine, tc.cwd, got, tc.want)
		}
	}
}

// The same title in a home stays a suspected overlap for the owner to review, never a confirmed one that dismisses
// the plan, also when the home is kept in Git. The dispatch check still refuses the repeat, so a scheduled round that
// overlaps its running predecessor is still caught; a repository keeps its confirmed overlap.

// An idle Agent in the home is not offered for new work there, nor is one whose checkout is a home kept in Git for a
// folder below it; an idle Agent in the same repository still is.
func TestIdlePlanReuseSkipsHostDirs(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	f.devices = []Device{{ID: "box", Name: "box", Home: "/home/me", Online: true, Reachable: true}}
	f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "idle-home-session", Cwd: "/home/me", Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{MachineID: "box", SessionID: "idle-dotfiles-session", Cwd: "/home/me/.config", Worktree: "/home/me",
			Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{MachineID: "box", SessionID: "idle-repo-session", Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle})
	none := &TaskWorkspace{Mode: workspaceNone}
	space := ""
	for _, tc := range []struct {
		dir  string
		want string
	}{
		{dir: "/home/me"},
		{dir: "~"},
		{dir: "/home/me/notes"},
		{dir: "/code/app", want: "idle-repo-session"},
	} {
		got := s.planDuplicates(ctx, []PlanTask{{Title: "Look around", Machine: "box", Cwd: tc.dir, Workspace: none}}, &space)
		for _, id := range []string{"idle-home-session", "idle-dotfiles-session", "idle-repo-session"} {
			if strings.Contains(got, id) != (id == tc.want) {
				t.Errorf("%s: receipt %q, want only %q", tc.dir, got, tc.want)
			}
		}
	}
}
