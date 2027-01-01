package local

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func workspaceGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = taskworkspace.GitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func workspaceRemote(t *testing.T, branch string) string {
	t.Helper()
	dir := workspaceTemp(t)
	workspaceGit(t, dir, "init", "-b", branch)
	workspaceGit(t, dir, "config", "user.name", "Example")
	workspaceGit(t, dir, "config", "user.email", "me@example.com")
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, dir, "add", ".")
	workspaceGit(t, dir, "commit", "-m", "Initial")
	return dir
}

func workspacePlan(t *testing.T, home string, layout repository.Layout, urls ...string) workspacenaming.Plan {
	t.Helper()
	rows := []repository.PreparationRepository{}
	for i, url := range urls {
		id := []string{"web", "api"}[i]
		identity, _ := repository.Parse("https://github.com/example/"+id, "")
		rows = append(rows, repository.PreparationRepository{RepoID: id, RequestedRef: repository.RequestedRef{Kind: "default"}, SourceSnapshot: repository.SourceSnapshot{Identity: identity, CloneURL: url}})
	}
	source := workspacenaming.Source{Manager: "example", TodoID: "todo_example", MachineID: "node_example", Title: "Example", PlannedAt: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC), Timezone: "UTC", Rules: workspacenaming.Defaults(), Layout: layout, Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "example", TodoID: "todo_example", Repositories: rows}}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: home, PersonaHome: filepath.Join(home, ".persona")})
	if preview.Plan == nil {
		t.Fatal(preview)
	}
	return *preview.Plan
}

func workspaceTemp(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func runPullGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := Git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func testRepoIdentity(t *testing.T, name string) repository.Identity {
	t.Helper()
	id, err := repository.Parse("https://github.com/example/"+name, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type testHost struct{}

func (testHost) RealPath(path string) (string, error) { return realPath(path), nil }
func (testHost) OffLimits(string) error               { return nil }
func (testHost) OffLimitsResolved(string) error       { return nil }
func (testHost) GuardRepoPath(string, string) error   { return nil }
func (testHost) GitIdentity(context.Context, string) (proto.RepositoryIdentity, error) {
	return proto.RepositoryIdentity{}, nil
}
func (testHost) AgentRunningIn(string) (string, string, bool)            { return "", "", false }
func (testHost) WorkspacePaneCwds() []string                             { return nil }
func (testHost) WorkspaceAgent(string) (string, string)                  { return "", "" }
func (testHost) Refresh(context.Context) error                           { return nil }
func (testHost) RuntimeSessions() []proto.Session                        { return nil }
func (testHost) Sessions(context.Context, bool) []proto.Session          { return nil }
func (testHost) AgentCwd(context.Context, string, string) (string, bool) { return "", false }
func (testHost) LocalStatus(context.Context, string) (proto.WorktreeStatus, error) {
	return proto.WorktreeStatus{}, nil
}
func (testHost) RemoveWorktree(context.Context, string) (proto.WorktreeRemoved, error) {
	return proto.WorktreeRemoved{}, nil
}
func (testHost) WorktreeOpened(context.Context, host.Host, *host.Created) {}

func bindTestHost(s *Service, h any) *Service {
	if p, ok := h.(PathGuard); ok {
		s.paths = p
	}
	if o, ok := h.(SessionObserver); ok {
		s.sessions = o
	}
	if w, ok := h.(WorktreeOps); ok {
		s.worktrees = w
	}
	if st, ok := h.(SessionStarter); ok {
		s.starter = st
	}
	if b, ok := h.(interface {
		ProcessBusy(context.Context, string) (bool, error)
	}); ok {
		s.processBusy = b.ProcessBusy
	} else {
		s.processBusy = nil
	}
	return s
}

func newTestService(state *State, home, dir string, logger *log.Logger, sessionScoped bool, h any) *Service {
	svc := &Service{state: state, home: home, dir: dir, logger: logger, sessionScoped: sessionScoped}
	return bindTestHost(svc, h)
}

func testService(s *Service) *Service {
	if s.state == nil {
		s.state = new(State)
	}
	return bindTestHost(s, testHost{})
}

func removeTestTree(t *testing.T, n *Service, dir string, deleteBranch, force bool) (proto.WorktreeRemoved, error) {
	t.Helper()
	repo, err := RepoAt(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	st := proto.WorktreeStatus{Path: dir, Branch: repo.branch}
	ReadStatus(t.Context(), &st, true)
	return n.RemoveCheckout(t.Context(), st, deleteBranch, force, nil)
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	return path
}
