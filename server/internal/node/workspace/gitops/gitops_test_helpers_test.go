package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

type emptyAdapterPort struct{}

func (emptyAdapterPort) Available() bool                     { return false }
func (emptyAdapterPort) Infos() []repositorywire.AdapterInfo { return nil }
func (emptyAdapterPort) Call(context.Context, repositorywire.AdapterCallRequest) repositorywire.AdapterCallResponse {
	return repositorywire.AdapterCallResponse{
		Error: &repositorywire.AdapterError{Code: repositorywire.AdapterErrorNotFound, Message: "Repository adapter is not registered."},
	}
}

type testDeps struct {
	home           string
	guard          func(root, path string) error
	adapters       PRAdapterPort
	lookGH         func() (string, error)
	ghMissing      func(error) string
	refuse         func(code, message string) error
	checkpointRefs func(ctx context.Context, root, session string) ([]CheckpointRef, error)
}

func newTestDeps(home string) *testDeps {
	return &testDeps{
		home: home,
		guard: func(root, path string) error {
			return testGuardRepoPath(home, root, path)
		},
	}
}

func (d *testDeps) Home() string { return d.home }

func (d *testDeps) GuardRepoPath(root, path string) error {
	if d.guard != nil {
		return d.guard(root, path)
	}
	return nil
}

func (d *testDeps) Adapters() PRAdapterPort {
	if d.adapters != nil {
		return d.adapters
	}
	return emptyAdapterPort{}
}

func (d *testDeps) LookGH() (string, error) {
	if d.lookGH != nil {
		return d.lookGH()
	}
	return "", os.ErrNotExist
}

func (d *testDeps) GHMissing(err error) string {
	if d.ghMissing != nil {
		return d.ghMissing(err)
	}
	return "gh is not installed"
}

func (d *testDeps) Refuse(code, message string) error {
	if d.refuse != nil {
		return d.refuse(code, message)
	}
	return &rpc.Error{Code: code, Message: message}
}

func (d *testDeps) CheckpointRefs(ctx context.Context, root, session string) ([]CheckpointRef, error) {
	if d.checkpointRefs != nil {
		return d.checkpointRefs(ctx, root, session)
	}
	return nil, nil
}

// testGuardRepoPath enforces the node's off-limits secret path contract in gitops white-box tests without importing
// internal/node.
func testGuardRepoPath(home, root, path string) error {
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, filepath.FromSlash(p))
	}
	p = filepath.Clean(p)
	resolved := localpath.ResolveExisting(p, filepath.EvalSymlinks)
	for _, cand := range []string{p, resolved} {
		base := strings.ToLower(filepath.Base(cand))
		switch base {
		case "id_ed25519", "id_rsa", "id_ecdsa", "id_dsa":
			return localpath.ErrOffLimits
		}
		if home == "" {
			continue
		}
		for _, h := range []string{filepath.Clean(home), localpath.ResolveExisting(home, filepath.EvalSymlinks)} {
			rel, err := filepath.Rel(h, cand)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if rel == ".netrc" ||
				rel == ".aws" || strings.HasPrefix(rel, ".aws/") ||
				rel == ".ssh" || strings.HasPrefix(rel, ".ssh/") ||
				rel == ".persona" || strings.HasPrefix(rel, ".persona/") {
				return localpath.ErrOffLimits
			}
		}
	}
	return nil
}

func testGitEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	return home
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func gitCodeOf(t *testing.T, err error) (string, []string) {
	t.Helper()
	var e *rpc.Error
	if !errors.As(err, &e) {
		t.Fatalf("not an rpc.Error: %v", err)
	}
	var data struct{ Files []string }
	_ = json.Unmarshal(e.Data, &data)
	return e.Code, data.Files
}

func refusalCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

type testPullFixture struct {
	svc   *Service
	deps  *testDeps
	home  string
	seed  string
	local string
}

func newTestPullFixture(t *testing.T) testPullFixture {
	t.Helper()
	base := testGitEnv(t)
	remote, seed, local := filepath.Join(base, "remote.git"), filepath.Join(base, "seed"), filepath.Join(base, "local")
	runTestGit(t, base, "init", "--bare", "--initial-branch=main", remote)
	runTestGit(t, base, "init", "--initial-branch=main", seed)
	runTestGit(t, seed, "remote", "add", "origin", remote)
	deps := newTestDeps(base)
	f := testPullFixture{svc: New(deps), deps: deps, home: base, seed: seed, local: local}
	f.commit(t, seed, "app.txt", "first\n")
	runTestGit(t, seed, "push", "-u", "origin", "main")
	runTestGit(t, base, "clone", remote, local)
	return f
}

func (f testPullFixture) commit(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", "--", name)
	runTestGit(t, dir, "commit", "-m", "Update sample file")
}

func (f testPullFixture) upstreamCommit(t *testing.T) {
	t.Helper()
	f.commit(t, f.seed, "app.txt", "latest\n")
	runTestGit(t, f.seed, "push")
}

type testReviewRepo struct {
	t    *testing.T
	svc  *Service
	deps *testDeps
	home string
	dir  string
}

func newTestReviewRepo(t *testing.T, files map[string]string) *testReviewRepo {
	t.Helper()
	home := testGitEnv(t)
	remote, seed, local := filepath.Join(home, "remote.git"), filepath.Join(home, "seed"), filepath.Join(home, "code", "app")
	runTestGit(t, home, "init", "-q", "--bare", "--initial-branch=main", remote)
	runTestGit(t, home, "init", "-q", "--initial-branch=main", seed)
	deps := newTestDeps(home)
	svc := New(deps)
	s := &testReviewRepo{t: t, svc: svc, deps: deps, home: home, dir: seed}
	for name, body := range files {
		s.write(name, body)
	}
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "Start")
	s.git("remote", "add", "origin", remote)
	s.git("push", "-q", "-u", "origin", "main")
	runTestGit(t, home, "clone", "-q", remote, local)
	return &testReviewRepo{t: t, svc: svc, deps: deps, home: home, dir: local}
}

func (r *testReviewRepo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testReviewRepo) git(args ...string) string {
	r.t.Helper()
	return runTestGit(r.t, r.dir, args...)
}

func (r *testReviewRepo) review(scope, base string, paths ...string) *proto.GitReview {
	r.t.Helper()
	res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{Cwd: r.dir, Scope: scope, Base: base, Paths: paths})
	if err != nil {
		r.t.Fatalf("git.review %s %s: %v", scope, base, err)
	}
	return res
}

func fileOf(t *testing.T, res *proto.GitReview, path string) proto.GitReviewFile {
	t.Helper()
	for _, f := range res.Files {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("%s is not among %v", path, pathsOf(res))
	return proto.GitReviewFile{}
}

func pathsOf(res *proto.GitReview) []string {
	var out []string
	for _, f := range res.Files {
		out = append(out, f.Path)
	}
	return out
}

func reviewLines(n int, word string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(word)
		b.WriteString(" ")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\n")
	}
	return b.String()
}

// fakePRGh points deps.lookGH at a script that answers as gh would: pr view (a PR, or none for branch "lonely"), the
// review threads, create and merge, each call's arguments written down. auth: "out" answers every call as gh does
// when not signed in.
func fakePRGh(t *testing.T, deps *testDeps, auth string, views ...string) (calls func() []string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	view := `{"number":42,"url":"https://github.com/acme/web/pull/42","title":"Fix login","state":"OPEN","isDraft":false,
"baseRefName":"main","headRefName":"fix/login","headRefOid":"0123456789abcdef0123456789abcdef01234567","mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","reviewDecision":"CHANGES_REQUESTED",
"autoMergeRequest":null,"statusCheckRollup":[
 {"name":"test","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://ci.example.com/1"},
 {"name":"lint","status":"COMPLETED","conclusion":"SUCCESS"},
 {"context":"deploy/preview","state":"PENDING","targetUrl":"https://ci.example.com/2"},
 {"name":"rerun","status":"IN_PROGRESS","conclusion":"SUCCESS"}]}`
	if len(views) > 0 {
		view = views[0]
	}
	threads := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[
 {"isResolved":false,"isOutdated":false,"path":"src/login.ts","line":12,"originalLine":10,
  "comments":{"nodes":[{"author":{"login":"reviewer"},"body":"Handle the empty password.","url":"https://github.com/acme/web/pull/42#r1","createdAt":"2026-11-01T10:00:00Z"}]}},
 {"isResolved":true,"isOutdated":false,"path":"src/old.ts","line":3,"originalLine":3,"comments":{"nodes":[]}}]}}}}}`
	if len(views) > 1 {
		threads = views[1]
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + log + `'
if [ '` + auth + `' = out ]; then echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4; fi
case "$1 $2" in
"pr view")
  if [ "$3" = lonely ]; then echo 'no pull requests found for branch "lonely"' >&2; exit 1; fi
  cat <<'EOF'
` + view + `
EOF
  ;;
"api graphql")
  cat <<'EOF'
` + threads + `
EOF
  ;;
"pr create") echo https://github.com/acme/web/pull/43 ;;
"api user") echo contributor ;;
"pr merge") ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`
	gh := fakeexe.WriteMode(t, filepath.Join(dir, "gh"), script, 0o700)
	deps.lookGH = func() (string, error) { return gh, nil }
	return func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}
