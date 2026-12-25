package codehandoff

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// Two keepers stand for two computers: each has its own data folder and knows the other only by what the test carries
// between them. Every repository is made here.

const testID = wire.CodeHandoffID("ho_0123456789abcdef01234567")

type testDeps struct {
	t       *testing.T
	blocked string
	home    string
	stopped []string
	live    map[string]string // the running sessions and their folders
	busy    bool              // a session is in a turn, so an idle stop leaves it
	alias   map[string]string // earlier ids
	started map[string]string // the folders sessions were started in
	runs    map[string]string // where their programs are, when it is not where the terminal was opened
	stuck   bool              // no session stops
	runtime bool              // starts go to another program than a terminal Agent
}

func (d *testDeps) MayRead(path string) error {
	if d.blocked != "" && strings.HasPrefix(path, d.blocked) {
		return errors.New("off limits")
	}
	return nil
}
func (d *testDeps) StopSession(_ context.Context, id string, onlyIdle bool) error {
	if d.stuck || d.busy && onlyIdle {
		return errors.New("it still runs")
	}
	d.stopped = append(d.stopped, id)
	delete(d.live, id)
	return nil
}
func (d *testDeps) Expand(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(d.home, rest)
	}
	return path
}
func (d *testDeps) SessionFolder(id string) string { return cmp.Or(d.started[id], d.live[id]) }
func (d *testDeps) RunsIn(id string) string        { return cmp.Or(d.runs[id], d.live[id]) }
func (d *testDeps) Live() map[string]string        { return maps.Clone(d.live) }
func (d *testDeps) Terminal(_ context.Context, _, _, agentType string) bool {
	return !d.runtime && agentType != "cursor"
}
func (d *testDeps) CurrentID(id string) string      { return cmp.Or(d.alias[id], id) }
func (d *testDeps) Logf(format string, args ...any) { d.t.Logf(format, args...) }

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	write(t, dir, files)
	runGit(t, dir, "add", "-A", "-f")
	runGit(t, dir, "commit", "-q", "-m", "first")
	return dir
}

type rig struct {
	t            *testing.T
	repo         string
	source, work *Keeper
	workDeps     *testDeps
	grant        wire.CodeHandoffGrant
	clock        time.Time
}

func sample() map[string]string {
	return map[string]string{
		"app/main.txt": "one\n", "app/lib/util.txt": "two\n", "app/old.txt": "gone soon\n", "app/.gitignore": "build/\n",
		"docs/readme.txt": "outside\n", ".githooks/pre-commit": "#!/bin/sh\n",
	}
}

func newRig(t *testing.T, files map[string]string) *rig {
	t.Helper()
	r := &rig{t: t, repo: newRepo(t, files), clock: time.Now()}
	r.workDeps = &testDeps{t: t, live: map[string]string{}}
	r.source, r.work = New(t.TempDir(), &testDeps{t: t}), New(t.TempDir(), r.workDeps)
	for _, k := range []*Keeper{r.source, r.work} {
		k.now = func() time.Time { return r.clock }
	}
	t.Cleanup(func() { _ = openFolders(r.work.base) })
	r.grant = wire.CodeHandoffGrant{ID: testID, TodoID: "todo_1", SourceID: "source", TargetID: "worker", Access: wire.CodeHandoffEdit,
		ExpiresAt: r.clock.Add(time.Hour), MaxBytes: 10 << 20}
	return r
}

func (r *rig) packRequest(dirs ...string) wire.CodeHandoffPackRequest {
	return wire.CodeHandoffPackRequest{Grant: r.grant, Repository: r.repo, Commit: "HEAD", Dirs: dirs}
}

// carry moves a package as the manager does, asking first how much is there; stop ends it after that many pieces.
func (r *rig) carry(from, to *Keeper, pkg *wire.CodeHandoffPackage, stop int) error {
	have, err := to.Receive(r.t.Context(), wire.CodeHandoffReceiveRequest{Grant: r.grant, Size: pkg.Size, SHA256: pkg.SHA256})
	for n := 0; err == nil && have.Have < pkg.Size && n != stop; n++ {
		var c *wire.CodeHandoffChunk
		if c, err = from.Read(r.t.Context(), wire.CodeHandoffReadRequest{ID: pkg.ID, SHA256: pkg.SHA256, Offset: have.Have}); err == nil {
			have, err = to.Receive(r.t.Context(), wire.CodeHandoffReceiveRequest{Grant: r.grant, Size: pkg.Size, SHA256: pkg.SHA256, Offset: have.Have, Data: c.Data})
		}
	}
	return err
}

func must[T any](t *testing.T) func(v T, err error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if got := refusalCode(err); err == nil || got != code {
		t.Fatalf("got error %v (code %q), want code %q", err, got, code)
	}
}

// send gets a copy open on the worker and answers its folder and the package.
func (r *rig) send(dirs ...string) (string, *wire.CodeHandoffPackage) {
	r.t.Helper()
	pkg := must[*wire.CodeHandoffPackage](r.t)(r.source.Pack(r.t.Context(), r.packRequest(dirs...)))
	if err := r.carry(r.source, r.work, pkg, -1); err != nil {
		r.t.Fatal(err)
	}
	opened := must[*wire.CodeHandoffOpened](r.t)(r.work.Open(r.t.Context(), wire.CodeHandoffOpenRequest{Grant: r.grant, SHA256: pkg.SHA256, ManifestDigest: pkg.ManifestDigest}))
	return opened.Path, pkg
}

func (r *rig) apply(pkg *wire.CodeHandoffPackage) (*wire.CodeHandoffApplied, error) {
	if err := r.carry(r.work, r.source, pkg, -1); err != nil {
		return nil, err
	}
	return r.source.Apply(r.t.Context(), wire.CodeHandoffApplyRequest{Grant: r.grant, SHA256: pkg.SHA256, ManifestDigest: pkg.ManifestDigest})
}

func (r *rig) collect() (*wire.CodeHandoffPackage, error) {
	return r.work.Collect(r.t.Context(), wire.CodeHandoffCollectRequest{ID: testID})
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestRoundTrip(t *testing.T) {
	r := newRig(t, sample())
	write(t, r.repo, map[string]string{"app/untracked.txt": "never sent", "app/main.txt": "not committed\n"})
	base := runGit(t, r.repo, "rev-parse", "HEAD")
	status := runGit(t, r.repo, "status", "--porcelain")
	tree, pkg := r.send("app")
	if pkg.Commit != base {
		t.Fatalf("commit %s, want %s", pkg.Commit, base)
	}
	for _, gone := range []string{".git", "app/untracked.txt", "docs", ".githooks"} {
		if exists(filepath.Join(tree, gone)) {
			t.Errorf("%s was sent", gone)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(tree, "app/main.txt")); string(got) != "one\n" {
		t.Errorf("the copy has %q, not the commit's content", got)
	}
	write(t, tree, map[string]string{"app/main.txt": "changed\n", "app/new/file.txt": "new\n"})
	if err := os.Remove(filepath.Join(tree, "app/old.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(tree, "app/lib/util.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	applied := must[*wire.CodeHandoffApplied](t)(r.apply(back))
	if applied.Changed != 4 || applied.Branch != testID.Branch() || applied.BaseMoved {
		t.Fatalf("applied %+v", applied)
	}
	want := "M\tapp/lib/util.txt\nM\tapp/main.txt\nA\tapp/new/file.txt\nD\tapp/old.txt"
	if got := runGit(t, r.repo, "diff", "--name-status", "--no-renames", base, applied.Branch); got != want {
		t.Errorf("the branch changes\n%s\nwant\n%s", got, want)
	}
	if got := runGit(t, r.repo, "rev-parse", applied.Branch+"^"); got != base {
		t.Errorf("the branch is not on top of the commit that was sent")
	}
	if got := runGit(t, r.repo, "status", "--porcelain"); got != status || runGit(t, r.repo, "rev-parse", "HEAD") != base {
		t.Errorf("the owner's work tree changed:\n%s", got)
	}
	again := must[*wire.CodeHandoffApplied](t)(r.apply(back)) // the answer was lost and the manager asks again
	if *again != *applied {
		t.Errorf("a repeated return gave %+v", again)
	}
	purge := wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: back.ContentDigest}
	for _, k := range []*Keeper{r.work, r.source} {
		side := k.sideOf(testID)
		done := must[*wire.CodeHandoffPurged](t)(k.Purge(t.Context(), purge))
		if !done.Deleted || done.Files == 0 || exists(k.dir(side, testID)) || exists(k.manifestPath(side, testID)) {
			t.Errorf("%s: %+v, the folder is there: %v", side, done, exists(k.dir(side, testID)))
		}
		if twice := must[*wire.CodeHandoffPurged](t)(k.Purge(t.Context(), purge)); *twice != *done {
			t.Errorf("a repeated deletion answered %+v, not %+v", twice, done)
		}
	}
	if !exists(filepath.Join(r.repo, "app/untracked.txt")) {
		t.Error("the owner's file is gone")
	}
}

func TestPackRefuses(t *testing.T) {
	key := "-----BEGIN OPENSSH PRIVATE" + " KEY-----\nabc\n"
	token := "gh" + "p_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
	for _, c := range []struct {
		name  string
		files map[string]string
		edit  func(r *rig, q *wire.CodeHandoffPackRequest)
		code  string
	}{
		{"a credential by its name", map[string]string{"app/.env": "A=1"}, nil, wire.CodeHandoffSecret},
		{"a private key inside a file", map[string]string{"app/notes.txt": key}, nil, wire.CodeHandoffSecret},
		{"a token inside a file", map[string]string{"app/notes.txt": "use " + token}, nil, wire.CodeHandoffSecret},
		{"a password in code", map[string]string{"app/c.py": `password = "k3Jx9QpLm2Vt7Rz"`}, nil, wire.CodeHandoffSecret},
		{"a Git LFS file", map[string]string{"app/big.bin": lfsPointer + "v1\noid sha256:0\nsize 1\n"}, nil, wire.CodeHandoffUnsupported},
		{"no folder", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Dirs = nil }, wire.CodeHandoffPath},
		{"a folder that is not there", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Dirs = []string{"nope"} }, wire.CodeHandoffPath},
		{"a folder above", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Dirs = []string{"../x"} }, wire.CodeHandoffPath},
		{"an unknown commit", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Commit = "nope" }, wire.CodeHandoffMismatch},
		{"an option as a commit", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Commit = "--all" }, wire.CodeHandoffMismatch},
		{"over the size", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Grant.MaxBytes = 3 }, wire.CodeHandoffTooLarge},
		{"already expired", nil, func(r *rig, q *wire.CodeHandoffPackRequest) { q.Grant.ExpiresAt = r.clock }, wire.CodeHandoffExpired},
		{"too long", nil, func(r *rig, q *wire.CodeHandoffPackRequest) {
			q.Grant.ExpiresAt = r.clock.Add(wire.CodeHandoffMaxLife + 48*time.Hour)
		}, wire.CodeHandoffDenied},
		{"an access that does not exist", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Grant.Access = "push" }, wire.CodeHandoffDenied},
		{"the same computer", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Grant.TargetID = "source" }, wire.CodeHandoffMismatch},
		{"a path as the id", nil, func(_ *rig, q *wire.CodeHandoffPackRequest) { q.Grant.ID = "../../x" }, wire.CodeHandoffUnknown},
		{"another repository than the Agent's", nil, func(r *rig, q *wire.CodeHandoffPackRequest) { q.Within = newRepo(r.t, sample()) }, wire.CodeHandoffNoAccess},
		{"a folder the node may not read", nil, func(r *rig, _ *wire.CodeHandoffPackRequest) { r.source.deps.(*testDeps).blocked = r.repo }, wire.CodeHandoffNoAccess},
		{"a remote that does not answer", nil, func(r *rig, _ *wire.CodeHandoffPackRequest) {
			runGit(r.t, r.repo, "remote", "add", "origin", filepath.Join(r.t.TempDir(), "missing.git"))
		}, wire.CodeHandoffNoAccess},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := sample()
			for k, v := range c.files {
				files[k] = v
			}
			r := newRig(t, files)
			q := r.packRequest("app")
			if c.edit != nil {
				c.edit(r, &q)
			}
			_, err := r.source.Pack(t.Context(), q)
			wantCode(t, err, c.code)
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "k3Jx9") {
				t.Error("the refusal shows the credential")
			}
			if exists(r.source.dir(sideSource, testID)) {
				t.Error("a refused handoff left files behind")
			}
		})
	}
}

func TestPackLeavesOut(t *testing.T) {
	files := sample()
	files["app/.env"], files["app/.claude/settings.json"], files["app/hooks/run"] = "A=1", "{}", "x"
	r := newRig(t, files)
	runGit(t, r.repo, "config", "core.hooksPath", "app/hooks")
	q := r.packRequest(".")
	q.Exclude = []string{"app/.env"}
	pkg := must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), q))
	want := []string{".githooks/pre-commit", "app/.claude/settings.json", "app/.env", "app/hooks/run"}
	if !slices.Equal(pkg.OmittedNames, want) {
		t.Errorf("left out %v, want %v", pkg.OmittedNames, want)
	}
}

func TestPackSubmoduleAndLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	for name, c := range map[string]struct {
		target string
		code   string
	}{
		"inside": {"lib/util.txt", ""}, "a folder inside": {"lib", ""}, "outside the folders": {"../docs/readme.txt", wire.CodeHandoffUnsupported},
		"above the repository": {"../../../etc/passwd", wire.CodeHandoffUnsupported}, "absolute": {"/etc/passwd", wire.CodeHandoffUnsupported},
		"down and up again": {"lib/../main.txt", wire.CodeHandoffUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, sample())
			if err := os.Symlink(c.target, filepath.Join(r.repo, "app/link")); err != nil {
				t.Fatal(err)
			}
			runGit(t, r.repo, "add", "-A")
			runGit(t, r.repo, "commit", "-q", "-m", "link")
			if c.code != "" {
				_, err := r.source.Pack(t.Context(), r.packRequest("app"))
				wantCode(t, err, c.code)
				return
			}
			tree, _ := r.send("app")
			if got, _ := os.Readlink(filepath.Join(tree, "app/link")); got != c.target {
				t.Errorf("the link leads to %q", got)
			}
			if err := os.Remove(filepath.Join(tree, "app/link")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("main.txt", filepath.Join(tree, "app/link")); err != nil {
				t.Fatal(err)
			}
			_, err := r.collect()
			wantCode(t, err, wire.CodeHandoffUnsupported)
		})
	}
	r, sub := newRig(t, sample()), newRepo(t, sample())
	runGit(t, r.repo, "submodule", "add", "-q", sub, "app/sub")
	runGit(t, r.repo, "commit", "-q", "-m", "submodule")
	_, err := r.source.Pack(t.Context(), r.packRequest("app"))
	wantCode(t, err, wire.CodeHandoffUnsupported)
}

func TestTransferGoesOnAndChecksHashes(t *testing.T) {
	files := sample()
	noise := make([]byte, 3<<20) // three pieces that do not compress
	seed := uint32(1)
	for i := range noise {
		seed = seed*1664525 + 1013904223
		noise[i] = byte(seed >> 24)
	}
	files["app/big.bin"] = string(noise)
	r := newRig(t, files)
	pkg := must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), r.packRequest("app")))
	if err := r.carry(r.source, r.work, pkg, 1); err != nil { // the connection drops after one piece
		t.Fatal(err)
	}
	open := wire.CodeHandoffOpenRequest{Grant: r.grant, SHA256: pkg.SHA256, ManifestDigest: pkg.ManifestDigest}
	_, err := r.work.Open(t.Context(), open)
	wantCode(t, err, wire.CodeHandoffMismatch)
	r.work = New(filepath.Dir(r.work.base), r.workDeps) // the node restarts
	have := must[*wire.CodeHandoffReceived](t)(r.work.Receive(t.Context(), wire.CodeHandoffReceiveRequest{Grant: r.grant, Size: pkg.Size, SHA256: pkg.SHA256}))
	if have.Have != wire.CodeHandoffChunkBytes {
		t.Fatalf("it goes on from %d, want one piece", have.Have)
	}
	if err := r.carry(r.source, r.work, pkg, -1); err != nil {
		t.Fatal(err)
	}
	// One byte wrong on the disk or the wire: nothing is opened and the next transfer starts over.
	incoming := filepath.Join(r.work.dir(sideWork, testID), incomingName)
	raw, _ := os.ReadFile(incoming)
	raw[len(raw)/2] ^= 1
	if err := os.WriteFile(incoming, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = r.work.Open(t.Context(), open)
	wantCode(t, err, wire.CodeHandoffMismatch)
	if exists(incoming) || exists(filepath.Join(r.work.dir(sideWork, testID), treeName)) {
		t.Fatal("a package with a wrong hash stayed")
	}
	if err := r.carry(r.source, r.work, pkg, -1); err != nil {
		t.Fatal(err)
	}
	wrong := open
	wrong.Grant.TodoID = "todo_2"
	_, err = r.work.Open(t.Context(), wrong)
	wantCode(t, err, wire.CodeHandoffMismatch)
	must[*wire.CodeHandoffOpened](t)(r.work.Open(t.Context(), open))
}

// forge writes a return the worker's node would never make and brings it to the source as a real one comes.
func (r *rig) forge(edit func(*wire.CodeHandoffReturn), blobs ...string) error {
	r.t.Helper()
	rec := must[*record](r.t)(r.source.load(sideSource, testID))
	m := must[*wire.CodeHandoffManifest](r.t)(r.source.loadManifest(rec))
	ret := wire.CodeHandoffReturn{Version: 1, Grant: r.grant, Commit: m.Commit, ManifestDigest: rec.ManifestDigest}
	edit(&ret)
	path := filepath.Join(r.t.TempDir(), "forged")
	w := must[*archiveWriter](r.t)(newArchive(path))
	for _, b := range blobs {
		if err := w.blob([]byte(b)); err != nil {
			r.t.Fatal(err)
		}
	}
	size, sum, err := w.finish(ret)
	if err != nil {
		r.t.Fatal(err)
	}
	raw := must[[]byte](r.t)(os.ReadFile(path))
	if _, err := r.source.Receive(r.t.Context(), wire.CodeHandoffReceiveRequest{Grant: r.grant, Size: size, SHA256: sum, Data: raw}); err != nil {
		return err
	}
	_, err = r.source.Apply(r.t.Context(), wire.CodeHandoffApplyRequest{Grant: r.grant, SHA256: sum, ManifestDigest: rec.ManifestDigest})
	return err
}

func TestApplyRefusesForgedReturns(t *testing.T) {
	put := func(op wire.CodeHandoffOp, p string) func(*wire.CodeHandoffReturn) {
		return func(ret *wire.CodeHandoffReturn) {
			f := wire.CodeHandoffFile{Path: p, Mode: modeFile, Size: 1, SHA256: hashBytes([]byte("x"))}
			if op == wire.CodeHandoffDelete {
				f = wire.CodeHandoffFile{Path: p}
			}
			ret.Changes = []wire.CodeHandoffChange{{Op: op, File: f}}
		}
	}
	add := func(p string) func(*wire.CodeHandoffReturn) { return put(wire.CodeHandoffAdd, p) }
	for name, c := range map[string]struct {
		edit func(*wire.CodeHandoffReturn)
		code string
	}{
		"up and out":                {add("app/../../x"), wire.CodeHandoffPath},
		"absolute":                  {add("/tmp/x"), wire.CodeHandoffPath},
		"backslashes":               {add(`app\..\x`), wire.CodeHandoffPath},
		"a drive":                   {add("app/c:x"), wire.CodeHandoffPath},
		"a control character":       {add("app/x\ny"), wire.CodeHandoffPath},
		"outside the folders":       {add("docs/x"), wire.CodeHandoffPath},
		"a folder with that prefix": {add("application/x"), wire.CodeHandoffPath},
		"git's folder":              {add("app/.git/hooks/pre-commit"), wire.CodeHandoffPath},
		"git's folder in capitals":  {add("app/.GIT/config"), wire.CodeHandoffPath},
		"git's folder, short name":  {add("app/GIT~1/config"), wire.CodeHandoffPath},
		"git's folder, a dot more":  {add("app/.git./config"), wire.CodeHandoffPath},
		"git's folder, invisible":   {add("app/.g‌it/config"), wire.CodeHandoffPath},
		"a hook":                    {add("app/.husky/pre-push"), wire.CodeHandoffPath},
		"an Agent's hook":           {add("app/.claude/settings.json"), wire.CodeHandoffPath},
		"the repository's hooks":    {add("app/tools/hooks/pre-commit"), wire.CodeHandoffPath},
		"submodules":                {add("app/.gitmodules"), wire.CodeHandoffPath},
		"another case":              {add("app/MAIN.txt"), wire.CodeHandoffPath},
		"a folder in another case":  {add("app/Lib/new.txt"), wire.CodeHandoffPath},
		"a hook in another case":    {add("app/tools/Hooks/pre-commit"), wire.CodeHandoffPath},
		"settings with a long s":    {add("app/.claude/\u017fettings.json"), wire.CodeHandoffPath},
		"settings, invisible":       {add("app/.claude/set\u200dtings.json"), wire.CodeHandoffPath},
		"a file for a folder":       {add("app/lib"), wire.CodeHandoffPath},
		"below a file":              {add("app/main.txt/x"), wire.CodeHandoffPath},
		"add what is there":         {add("app/main.txt"), wire.CodeHandoffPath},
		"delete what was not sent":  {put(wire.CodeHandoffDelete, "app/nope"), wire.CodeHandoffPath},
		"an unknown step":           {put("rename", "app/x"), wire.CodeHandoffPath},
		"a link": {func(ret *wire.CodeHandoffReturn) {
			add("app/x")(ret)
			ret.Changes[0].File.Mode, ret.Changes[0].File.Target = modeLink, "/etc/passwd"
		}, wire.CodeHandoffUnsupported},
		"a link without its target": {func(ret *wire.CodeHandoffReturn) {
			add("app/x")(ret)
			ret.Changes[0].File.Mode = modeLink
		}, wire.CodeHandoffUnsupported},
		"a wrong hash": {func(ret *wire.CodeHandoffReturn) {
			add("app/x")(ret)
			ret.Changes[0].File.SHA256 = hashBytes([]byte("y"))
		}, wire.CodeHandoffMismatch},
		"a wrong size": {func(ret *wire.CodeHandoffReturn) { add("app/x")(ret); ret.Changes[0].File.Size = 2 }, wire.CodeHandoffMismatch},
		"twice": {func(ret *wire.CodeHandoffReturn) {
			add("app/x")(ret)
			ret.Changes = append(ret.Changes, ret.Changes[0])
		}, wire.CodeHandoffPath},
		"another task":     {func(ret *wire.CodeHandoffReturn) { ret.Grant.TodoID = "todo_2" }, wire.CodeHandoffMismatch},
		"another computer": {func(ret *wire.CodeHandoffReturn) { ret.Grant.TargetID = "other" }, wire.CodeHandoffMismatch},
		"another commit":   {func(ret *wire.CodeHandoffReturn) { ret.Commit = strings.Repeat("0", 40) }, wire.CodeHandoffMismatch},
		"another list":     {func(ret *wire.CodeHandoffReturn) { ret.ManifestDigest = strings.Repeat("0", 64) }, wire.CodeHandoffMismatch},
		"another format":   {func(ret *wire.CodeHandoffReturn) { ret.Version = 2 }, wire.CodeHandoffUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, sample())
			runGit(t, r.repo, "config", "core.hooksPath", "app/tools/hooks")
			refs := runGit(t, r.repo, "for-each-ref")
			must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), r.packRequest("app")))
			wantCode(t, r.forge(c.edit, "x"), c.code)
			if got := runGit(t, r.repo, "for-each-ref"); got != refs {
				t.Errorf("a refused return left a branch: %s", got)
			}
		})
	}
	t.Run("a good one", func(t *testing.T) { // the forging itself works, so the refusals above are the checks'
		r := newRig(t, sample())
		must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), r.packRequest("app")))
		if err := r.forge(add("app/x"), "x"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestApplyWhenTheRepositoryMovedOn(t *testing.T) {
	r := newRig(t, sample())
	tree, pkg := r.send("app")
	write(t, r.repo, map[string]string{"app/main.txt": "someone else\n"})
	runGit(t, r.repo, "commit", "-q", "-am", "second")
	head := runGit(t, r.repo, "rev-parse", "HEAD")
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	applied := must[*wire.CodeHandoffApplied](t)(r.apply(must[*wire.CodeHandoffPackage](t)(r.collect())))
	if !applied.BaseMoved || runGit(t, r.repo, "rev-parse", applied.Branch+"^") != pkg.Commit || runGit(t, r.repo, "rev-parse", "HEAD") != head {
		t.Errorf("applied %+v; the branch must stand on the commit that was sent and HEAD must stay", applied)
	}
}

func TestApplyKeepsABranchThatIsThere(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	runGit(t, r.repo, "branch", testID.Branch())
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	_, err := r.apply(back)
	wantCode(t, err, wire.CodeHandoffMismatch)
	state := must[*wire.CodeHandoffState](t)(r.work.Reopen(t.Context(), wire.CodeHandoffRef{ID: testID}))
	if state.Phase != wire.CodeHandoffActive || !exists(filepath.Join(tree, "app/main.txt")) {
		t.Errorf("after a refused return the copy is %+v", state)
	}
}

func TestApplyRunsNoHook(t *testing.T) {
	r := newRig(t, sample())
	mark := filepath.Join(t.TempDir(), "ran")
	for _, hook := range []string{"reference-transaction", "pre-commit", "post-commit", "post-index-change"} {
		p := filepath.Join(r.repo, ".git/hooks", hook)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho "+hook+" >> '"+mark+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	must[*wire.CodeHandoffApplied](t)(r.apply(must[*wire.CodeHandoffPackage](t)(r.collect())))
	if got, err := os.ReadFile(mark); err == nil {
		t.Errorf("hooks ran: %s", got)
	}
}

func TestReadOnly(t *testing.T) {
	r := newRig(t, sample())
	r.grant.Access = wire.CodeHandoffRead
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/main.txt": "changed anyway\n"})
	_, err := r.collect()
	wantCode(t, err, wire.CodeHandoffDenied)
	if err := r.forge(func(*wire.CodeHandoffReturn) {}); refusalCode(err) != wire.CodeHandoffDenied {
		t.Errorf("the source took a return of a read-only handoff: %v", err)
	}
	write(t, tree, map[string]string{"app/main.txt": "one\n"})
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	if back.Changed != 0 {
		t.Errorf("%d changes", back.Changed)
	}
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: back.ContentDigest}))
}

func (r *rig) admit(method string, params map[string]any) (map[string]any, func(string, bool), error) {
	raw, _ := json.Marshal(params)
	_, out, done, err := r.work.Admit(r.t.Context(), method, raw)
	var got map[string]any
	_ = json.Unmarshal(out, &got)
	return got, done, err
}

func TestAdmitHoldsSessionsToTheGrant(t *testing.T) {
	r := newRig(t, sample())
	r.grant.Access = wire.CodeHandoffRead
	tree, _ := r.send("app")
	for _, mode := range []string{"acceptEdits", "bypassPermissions", "auto", "dontAsk"} {
		_, _, err := r.admit("session.start", map[string]any{"cwd": tree, "permission_mode": mode})
		wantCode(t, err, wire.CodeHandoffDenied)
	}
	_, _, err := r.admit("session.start", map[string]any{"cwd": tree, "permission_mode": "plan", "plan_then": "acceptEdits"})
	wantCode(t, err, wire.CodeHandoffDenied)
	got, _, err := r.admit("session.start", map[string]any{"cwd": filepath.Join(tree, "app"), "Enforce_Readonly": false})
	if err != nil || got["enforce_readonly"] != true || got["permission_mode"] != "plan" || got["Enforce_Readonly"] != nil {
		t.Fatalf("a read-only start goes on with %v, %v", got, err)
	}

	r = newRig(t, sample())
	tree, _ = r.send("app")
	_, _, err = r.admit("session.start", map[string]any{"cwd": tree, "permission_mode": "bypassPermissions"})
	wantCode(t, err, wire.CodeHandoffDenied)
	got, done, err := r.admit("session.start", map[string]any{"cwd": tree})
	if err != nil || got["permission_mode"] != "default" {
		t.Fatalf("an editing start goes on with %v, %v", got, err)
	}
	_, _, err = r.admit("session.start", map[string]any{"cwd": tree}) // while the first comes up
	wantCode(t, err, wire.CodeHandoffDenied)
	done("s1", false)
	_, _, err = r.admit("session.start", map[string]any{"cwd": tree})
	wantCode(t, err, wire.CodeHandoffDenied)
	if _, _, err = r.admit("session.start", map[string]any{"cwd": tree, "resume_session_id": "s1"}); err != nil {
		t.Errorf("its own session does not resume: %v", err)
	}
	for method, params := range map[string]map[string]any{
		"session.modes": {"session_id": "s1", "permission_mode": "bypassPermissions"}, "session.fork": {"session_id": "s1"},
		"assistant.send": {"cwd": tree}, "panes.open": {"cwd": tree},
	} {
		_, _, err = r.admit(method, params)
		wantCode(t, err, wire.CodeHandoffDenied)
	}
	for _, dir := range []string{r.work.base, filepath.Join(r.work.base, recordsDir), filepath.Dir(tree)} {
		if _, _, err = r.admit("session.start", map[string]any{"cwd": dir}); err == nil {
			t.Errorf("a session started in %s", dir)
		}
	}
	if _, _, err = r.admit("session.send", map[string]any{"session_id": "s1", "text": "go on"}); err != nil {
		t.Errorf("a message is refused: %v", err)
	}
	if _, _, err = r.admit("session.start", map[string]any{"cwd": t.TempDir(), "permission_mode": "bypassPermissions"}); err != nil {
		t.Errorf("a session elsewhere is refused: %v", err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(tree, link); err != nil {
			t.Fatal(err)
		}
		_, _, err = r.admit("session.start", map[string]any{"cwd": link, "permission_mode": "bypassPermissions"})
		wantCode(t, err, wire.CodeHandoffDenied)
	}

	r = newRig(t, sample())
	r.grant.Delegate = true
	tree, _ = r.send("app")
	for _, id := range []string{"s1", "s2"} {
		_, done, err := r.admit("session.start", map[string]any{"cwd": tree})
		if err != nil {
			t.Fatalf("a grant that may be passed on refuses session %s: %v", id, err)
		}
		done(id, false)
	}
}

func TestAStartThatFailedGivesItsPlaceBack(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, err := r.admit("session.start", map[string]any{"cwd": tree})
	if err != nil {
		t.Fatal(err)
	}
	done("", true)
	if _, _, err = r.admit("session.start", map[string]any{"cwd": tree}); err != nil {
		t.Errorf("the next start is refused: %v", err)
	}
}

func TestExpiryClosesTheCopyWithoutTheManager(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	write(t, tree, map[string]string{"app/main.txt": "not returned\n"})
	r.clock = r.grant.ExpiresAt.Add(time.Second)
	_, _, err := r.admit("session.send", map[string]any{"session_id": "s1"})
	wantCode(t, err, wire.CodeHandoffExpired)
	if exists(tree) || !slices.Equal(r.workDeps.stopped, []string{"s1"}) {
		t.Errorf("after expiry the copy is open (%v) or its session runs (stopped %v)", exists(tree), r.workDeps.stopped)
	}
	_, err = r.collect()
	wantCode(t, err, wire.CodeHandoffExpired)
	state := must[*wire.CodeHandoffState](t)(r.work.Status(t.Context(), wire.CodeHandoffRef{ID: testID}))
	if state.Phase != wire.CodeHandoffSealed || state.Unreturned != 1 || state.Path != "" {
		t.Errorf("state %+v", state)
	}
	_, err = r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeUnchanged})
	wantCode(t, err, wire.CodeHandoffUnreturned)
	// The work is not lost: whoever sent it can still take it back.
	back := must[*wire.CodeHandoffPackage](t)(r.work.Collect(t.Context(), wire.CodeHandoffCollectRequest{ID: testID, Rescue: true}))
	if applied := must[*wire.CodeHandoffApplied](t)(r.apply(back)); applied.Changed != 1 {
		t.Errorf("rescued %+v", applied)
	}
}

func TestSweepClosesExpiredAndRevoked(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	r.work.Sweep(t.Context())
	if !exists(tree) {
		t.Fatal("a sweep closed a live copy")
	}
	r.clock = r.grant.ExpiresAt.Add(time.Second)
	r.work.Sweep(t.Context())
	if exists(tree) {
		t.Error("an expired copy stayed open")
	}
	done := must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeUnchanged}))
	if !done.Deleted {
		t.Errorf("an unchanged copy was not deleted: %+v", done)
	}

	r = newRig(t, sample())
	tree, _ = r.send("app")
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	_, _, err := r.admit("session.start", map[string]any{"cwd": tree})
	wantCode(t, err, wire.CodeHandoffClosed)
	_, err = r.collect()
	wantCode(t, err, wire.CodeHandoffClosed)
}

func TestPurgeWantsAProof(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	for _, proof := range []wire.CodeHandoffPurgeProof{"", wire.CodeHandoffPurgeDiscard, wire.CodeHandoffPurgeUnchanged, wire.CodeHandoffPurgeReturned} {
		if _, err := r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: proof}); err == nil || !exists(tree) {
			t.Fatalf("an open copy was deleted for %q (%v)", proof, err)
		}
	}
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	rec := must[*record](t)(r.work.load(sideWork, testID))
	frozen := filepath.Join(r.work.dir(sideWork, testID), rec.Tree)
	if err := writable(frozen, true); err != nil { // a program that insists
		t.Fatal(err)
	}
	write(t, frozen, map[string]string{"app/late.txt": "written after the changes were packed\n"})
	_, err := r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: back.ContentDigest})
	wantCode(t, err, wire.CodeHandoffUnreturned)
	must[*wire.CodeHandoffState](t)(r.work.Reopen(t.Context(), wire.CodeHandoffRef{ID: testID}))
	if !exists(filepath.Join(tree, "app/late.txt")) {
		t.Error("the late file is gone")
	}
}

func TestPurgeTouchesOnlyItsOwnFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	outside := t.TempDir()
	write(t, outside, map[string]string{"keep.txt": "mine"})
	r := newRig(t, sample())
	tree, _ := r.send("app")
	if err := os.Symlink(outside, filepath.Join(tree, "app/out")); err != nil {
		t.Fatal(err)
	}
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeDiscard}))
	if !exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("the deletion followed a link")
	}

	// A folder, or a link, that someone put in the place of the recorded one is not Persona's to delete.
	for _, swap := range []func(dir string) error{
		func(dir string) error { return os.Mkdir(dir, 0o700) },
		func(dir string) error { return os.Symlink(outside, dir) },
	} {
		r = newRig(t, sample())
		r.send("app")
		must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
		dir := r.work.dir(sideWork, testID)
		if err := os.Rename(dir, dir+"-moved"); err != nil {
			t.Fatal(err)
		}
		if err := swap(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeDiscard}); err == nil || !exists(dir) || !exists(filepath.Join(outside, "keep.txt")) {
			t.Fatalf("a folder that is not the recorded one was deleted (%v)", err)
		}
	}
	for _, id := range []wire.CodeHandoffID{"", "..", "../work", "ho_../../../../../x"} {
		if _, err := r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: id, Proof: wire.CodeHandoffPurgeDiscard}); err == nil {
			t.Errorf("a deletion of %q went through", id)
		}
	}
}

func TestPurgeGoesOnAfterAStop(t *testing.T) {
	r := newRig(t, sample())
	r.send("app")
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	// The node stops after it decided to delete and removed part of the files.
	rec := must[*record](t)(r.work.load(sideWork, testID))
	rec.Phase, rec.Purged = wire.CodeHandoffPurging, &wire.CodeHandoffPurged{Files: 5, Bytes: 50}
	if err := r.work.save(rec); err != nil {
		t.Fatal(err)
	}
	dir := r.work.dir(sideWork, testID)
	if err := errors.Join(writable(filepath.Join(dir, rec.Tree), true), os.Remove(filepath.Join(dir, rec.Tree, "app/main.txt"))); err != nil {
		t.Fatal(err)
	}
	if state := must[*wire.CodeHandoffState](t)(r.work.Status(t.Context(), wire.CodeHandoffRef{ID: testID})); state.Phase != wire.CodeHandoffPurging {
		t.Fatalf("half a deletion is reported as %s", state.Phase)
	}
	r.work = New(filepath.Dir(r.work.base), r.workDeps)
	r.work.Sweep(t.Context())
	if exists(dir) {
		t.Fatal("the rest stayed")
	}
	done := must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: back.ContentDigest}))
	if !done.Deleted || done.Files != 5 {
		t.Errorf("the finished deletion answers %+v", done)
	}
}

func TestAStopWhileClosingIsHealed(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	// Renamed, and the record was not written any more.
	if err := os.Rename(tree, filepath.Join(filepath.Dir(tree), "frozen-x")); err != nil {
		t.Fatal(err)
	}
	r.work.Sweep(t.Context())
	if got, _ := os.ReadFile(filepath.Join(tree, "app/main.txt")); string(got) != "worker\n" {
		t.Fatalf("the copy is not back in its place: %q", got)
	}
	if back := must[*wire.CodeHandoffPackage](t)(r.collect()); back.Changed != 1 {
		t.Errorf("%d changes after it healed", back.Changed)
	}
}

func TestCollectTellsWhatWouldBeLost(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/build/out.bin": "made here", "app/new.txt": "new\n", "app/.claude/settings.local.json": "{}"})
	_, err := r.collect()
	wantCode(t, err, wire.CodeHandoffIgnoredFiles)
	if !strings.Contains(err.Error(), "app/build/out.bin") || !exists(filepath.Join(tree, "app/build/out.bin")) {
		t.Errorf("the refusal does not name the file, or the copy did not reopen: %v", err)
	}
	back := must[*wire.CodeHandoffPackage](t)(r.work.Collect(t.Context(), wire.CodeHandoffCollectRequest{ID: testID, DropIgnored: true}))
	if back.Changed != 1 {
		t.Errorf("%d changes, want the new file alone", back.Changed)
	}

	r = newRig(t, sample())
	tree, _ = r.send("app")
	runGit(t, tree, "init", "-q")
	_, err = r.collect()
	wantCode(t, err, wire.CodeHandoffPath)
}

func TestSessionEnv(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	env := SessionEnv(filepath.Join(tree, "app"))
	if !slices.Contains(env, "GIT_ALLOW_PROTOCOL=none") || SessionEnv(r.repo) != nil {
		t.Fatalf("the environment is %v in the copy and %v elsewhere", env, SessionEnv(r.repo))
	}
	remote := t.TempDir()
	runGit(t, remote, "init", "-q", "--bare")
	runGit(t, tree, "init", "-q")
	runGit(t, tree, "add", "-A")
	runGit(t, tree, "commit", "-q", "-m", "x")
	cmd := exec.Command("git", "-C", tree, "push", "file://"+remote, "HEAD:refs/heads/x")
	cmd.Env = append(cmd.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("a push from the copy went through: %s", out)
	}
}

func TestLooksRandom(t *testing.T) {
	for text, want := range map[string]bool{
		`password = "your_password_here1"`: false, `api_key: "changeme-1234567"`: false, `token := os.Getenv("AUTH_TOKEN")`: false,
		`password="aaaaaaaaaaaa1"`: false, "AKIAIOSFODNN7EXAMPLE": false, `client_secret = "8f3kQz71LmPw0Xc9"`: true,
		"postgres://app:Zk39fLq81xPw@db/x": true, "postgres://app:password@db/x": false,
	} {
		if got := secretContent([]byte(text)); got != want {
			t.Errorf("secretContent(%q) = %v", text, got)
		}
	}
}

// What an independent review of the first version found, each as the call that got past it.

func (r *rig) refusedStart(what, method string, params map[string]any) {
	r.t.Helper()
	if _, _, err := r.admit(method, params); refusalCode(err) == "" {
		r.t.Errorf("%s: a start went through (%v)", what, err)
	}
}

func TestEveryWayToStartIsHeld(t *testing.T) {
	r := newRig(t, sample())
	r.grant.Access = wire.CodeHandoffRead
	tree, _ := r.send("app")
	r.workDeps.home = filepath.Dir(filepath.Dir(r.work.base))
	home := "~/" + filepath.ToSlash(must[string](t)(filepath.Rel(r.workDeps.home, tree)))
	bypass := map[string]any{"cwd": tree, "permission_mode": "bypassPermissions"}
	r.refusedStart("the work-session method", "session.start.work", bypass)
	r.refusedStart("the backend method", "session.start.backend_workspace", bypass)
	r.refusedStart("a path from the home", "session.start", map[string]any{"cwd": home, "permission_mode": "bypassPermissions"})
	if wd, err := os.Getwd(); err == nil {
		rel := must[string](t)(filepath.Rel(wd, tree))
		r.refusedStart("a relative path", "session.start", map[string]any{"cwd": rel, "permission_mode": "bypassPermissions"})
	}
	for _, mode := range []string{"", "bypassPermissions", "acceptEdits"} { // an Agent run in a pane names none
		if err := r.work.CheckStart(tree, mode); refusalCode(err) != wire.CodeHandoffDenied {
			t.Errorf("mode %q at the last look: %v", mode, err)
		}
	}
	if err := errors.Join(r.work.CheckStart(tree, "plan"), r.work.CheckStart(t.TempDir(), "")); err != nil {
		t.Errorf("a start that fits is refused: %v", err)
	}
	r.workDeps.runtime = true
	r.refusedStart("a program that may ignore read-only", "session.start", map[string]any{"cwd": tree, "permission_mode": "plan"})
	r.workDeps.runtime = false

	raw := json.RawMessage(`{"cwd":` + strconv.Quote(home) + `,"plan_then":"bypassPermissions","Plan_then":"plan","ENFORCE_READONLY":false}`)
	_, out, _, err := r.work.Admit(t.Context(), "session.start.work", raw)
	var got map[string]any
	if err != nil || json.Unmarshal(out, &got) != nil {
		t.Fatal(err)
	}
	if got["cwd"] != tree || got["plan_then"] != "plan" || got["Plan_then"] != nil || got["enforce_readonly"] != true || got["ENFORCE_READONLY"] != nil {
		t.Errorf("two spellings of a field go on as %s", out)
	}
}

func TestASessionWithANewIDIsStillHeld(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, err := r.admit("session.start", map[string]any{"cwd": tree})
	if err != nil {
		t.Fatal(err)
	}
	done("waiting", false)
	r.workDeps.live["thread"] = filepath.Join(tree, "app") // the same Agent, cleared or with its own thread by now
	_, _, err = r.admit("session.modes", map[string]any{"session_id": "thread", "permission_mode": "bypassPermissions"})
	wantCode(t, err, wire.CodeHandoffDenied)
	got, _, err := r.admit("session.start", map[string]any{"resume_session_id": "thread", "cwd": t.TempDir()})
	if err != nil || got["cwd"] != tree || got["permission_mode"] != "default" {
		t.Errorf("its resume goes on as %v, %v", got, err)
	}
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	if !slices.Contains(r.workDeps.stopped, "thread") {
		t.Errorf("closing stopped %v and left the Agent running", r.workDeps.stopped)
	}
}

func TestAnUnknownStartKeepsThePlace(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("", false) // it timed out: a session may be there
	r.refusedStart("right after", "session.start", map[string]any{"cwd": tree})
	r.clock = r.clock.Add(2 * startingFor)
	r.workDeps.live["late"] = tree
	r.refusedStart("the session did come up", "session.start", map[string]any{"cwd": tree})
	delete(r.workDeps.live, "late")
	if _, _, err := r.admit("session.start", map[string]any{"cwd": tree}); err != nil {
		t.Errorf("nothing came up, and the next start is refused: %v", err)
	}
}

func TestReturnClosesTheCopyToItsAgent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the permissions this test looks at")
	}
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	r.workDeps.live["s1"], r.workDeps.busy = tree, true
	agent := must[*os.Root](t)(os.OpenRoot(tree)) // the folder an Agent's process stays in, whatever its name
	defer agent.Close()
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	if f, err := agent.Create("app/late.txt"); err == nil {
		f.Close()
		t.Error("a file was added after the return")
	}
	if f, err := agent.OpenFile("app/main.txt", os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Error("a file could be changed after the return")
	}
	_, _, err := r.admit("session.send", map[string]any{"session_id": "s1"})
	wantCode(t, err, wire.CodeHandoffClosed)
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: back.ContentDigest}))
	r.work.Sweep(t.Context())
	if len(r.workDeps.stopped) != 0 {
		t.Error("the Agent was stopped before it could say that it is done")
	}
	r.workDeps.busy = false
	r.work.Sweep(t.Context())
	if !slices.Equal(r.workDeps.stopped, []string{"s1"}) {
		t.Errorf("after its turn: stopped %v", r.workDeps.stopped)
	}
}

func TestAReopenedCopyCanBeWritten(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	must[*wire.CodeHandoffPackage](t)(r.collect())
	must[*wire.CodeHandoffState](t)(r.work.Reopen(t.Context(), wire.CodeHandoffRef{ID: testID}))
	write(t, tree, map[string]string{"app/main.txt": "again\n", "app/more.txt": "more\n"})
}

func TestAFrozenCopyExpiresAndCanStillBeDeletedOrRescued(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	back := must[*wire.CodeHandoffPackage](t)(r.collect())
	applied := must[*wire.CodeHandoffApplied](t)(r.apply(back))
	r.clock = r.grant.ExpiresAt.Add(time.Second)
	r.work.Sweep(t.Context())
	if state := must[*wire.CodeHandoffState](t)(r.work.Status(t.Context(), wire.CodeHandoffRef{ID: testID})); state.Phase != wire.CodeHandoffSealed {
		t.Fatalf("after its time the copy is %s", state.Phase)
	}
	again := must[*wire.CodeHandoffPackage](t)(r.work.Collect(t.Context(), wire.CodeHandoffCollectRequest{ID: testID, Rescue: true}))
	if same := must[*wire.CodeHandoffApplied](t)(r.apply(again)); *same != *applied {
		t.Errorf("the same changes came back as %+v", same)
	}
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeReturned, ContentDigest: again.ContentDigest}))
}

func TestASessionThatDoesNotStopIsReported(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	r.workDeps.live["s1"], r.workDeps.stuck = tree, true
	seal := wire.CodeHandoffSealRequest{ID: testID}
	if state := must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), seal)); state.Running != 1 || exists(tree) {
		t.Errorf("closed as %+v", state)
	}
	r.workDeps.stuck = false
	if state := must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), seal)); state.Running != 0 {
		t.Errorf("the second call left %+v", state)
	}
}

func TestAnUnreadableFileIsSaid(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("the permission does not hold here")
	}
	r := newRig(t, sample())
	tree, _ := r.send("app")
	if err := os.Chmod(filepath.Join(tree, "app/main.txt"), 0); err != nil {
		t.Fatal(err)
	}
	_, err := r.collect()
	wantCode(t, err, wire.CodeHandoffUnsupported)
}

func TestTheRepositorysOwnConfigurationRunsNothing(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "ran")
	command := "touch '" + mark + "'; false"
	for name, set := range map[string][][2]string{
		"an ssh command":      {{"remote.origin.url", "ssh://git@127.0.0.1:1/x.git"}, {"core.sshCommand", command}},
		"a remote helper":     {{"remote.origin.url", "ext::sh -c " + strings.ReplaceAll(command, " ", "% ")}, {"protocol.ext.allow", "always"}},
		"a credential helper": {{"remote.origin.url", "https://127.0.0.1:1/x.git"}, {"credential.helper", "!" + command}},
		"an upload command":   {{"remote.origin.url", newRepo(t, sample())}, {"remote.origin.uploadpack", command}},
	} {
		r := newRig(t, sample())
		for _, kv := range set {
			runGit(t, r.repo, "config", kv[0], kv[1])
		}
		_, err := r.source.Pack(t.Context(), r.packRequest("app"))
		if name != "an upload command" { // that remote answers without it
			wantCode(t, err, wire.CodeHandoffNoAccess)
		}
		if exists(mark) {
			t.Fatalf("%s ran", name)
		}
	}
}

func TestBareAddress(t *testing.T) {
	for in, want := range map[string]string{"https://me:secret@code.example.com/a/b.git?x=1": "https://code.example.com/a/b.git",
		"git@code.example.com:a/b.git": "code.example.com:a/b.git", "/srv/a.git": "/srv/a.git"} {
		if got := bareAddress(in); got != want {
			t.Errorf("bareAddress(%q) = %q", in, got)
		}
	}
}

func TestAPackageCannotUnpackPastItsLimit(t *testing.T) {
	r := newRig(t, sample())
	r.grant.MaxBytes = 1 << 20
	must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), r.packRequest("app")))
	zeros := strings.Repeat("\x00", 64<<20)
	err := r.forge(func(ret *wire.CodeHandoffReturn) {}, zeros)
	wantCode(t, err, wire.CodeHandoffTooLarge)
}

func TestAnotherPackageAfterTheReturnIsRefused(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/main.txt": "worker\n"})
	must[*wire.CodeHandoffApplied](t)(r.apply(must[*wire.CodeHandoffPackage](t)(r.collect())))
	wantCode(t, r.forge(func(*wire.CodeHandoffReturn) {}), wire.CodeHandoffClosed)
}

func TestExcludedFilesStayUnnamedAndMustMatch(t *testing.T) {
	r := newRig(t, sample())
	q := r.packRequest("app", "app/lib", ".")
	q.Exclude = []string{"Docs"}
	_, err := r.source.Pack(t.Context(), q)
	wantCode(t, err, wire.CodeHandoffPath)
	q.Exclude = []string{"docs"}
	pkg := must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), q))
	if !slices.Equal(pkg.Dirs, []string{"."}) || pkg.Omitted != 2 {
		t.Errorf("packed %v and left out %d", pkg.Dirs, pkg.Omitted)
	}
	if err := r.carry(r.source, r.work, pkg, -1); err != nil {
		t.Fatal(err)
	}
	must[*wire.CodeHandoffOpened](t)(r.work.Open(t.Context(), wire.CodeHandoffOpenRequest{Grant: r.grant, SHA256: pkg.SHA256, ManifestDigest: pkg.ManifestDigest}))
	raw := must[[]byte](t)(os.ReadFile(r.work.manifestPath(sideWork, testID)))
	if strings.Contains(string(raw), "readme.txt") {
		t.Error("the other computer learns the names of what was held back")
	}
	tree := filepath.Join(r.work.dir(sideWork, testID), treeName)
	write(t, tree, map[string]string{"docs/readme.txt": "overwritten"})
	_, err = r.apply(must[*wire.CodeHandoffPackage](t)(r.collect()))
	wantCode(t, err, wire.CodeHandoffPath)
}

func TestAStopBetweenFolderAndRecord(t *testing.T) {
	r := newRig(t, sample())
	pkg := must[*wire.CodeHandoffPackage](t)(r.source.Pack(t.Context(), r.packRequest("app")))
	if err := r.work.prepareBase(); err != nil {
		t.Fatal(err)
	}
	rec := &record{Side: sideWork, Grant: r.grant, Phase: wire.CodeHandoffReceiving, InSize: pkg.Size, InSHA256: pkg.SHA256}
	if err := errors.Join(r.work.save(rec), os.Mkdir(r.work.dir(sideWork, testID), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := r.carry(r.source, r.work, pkg, -1); err != nil {
		t.Errorf("the next try: %v", err)
	}
}

func TestAReadOnlyTaskStaysReadOnlyInAnEditCopy(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	got, done, err := r.admit("session.start", map[string]any{"cwd": tree, "permission_mode": "default", "enforce_readonly": true})
	if err != nil || got["enforce_readonly"] != true {
		t.Fatalf("goes on as %v, %v", got, err)
	}
	done("s1", false)
	r.workDeps.live["s2"] = tree // cleared: the Agent goes on as s2
	r.refusedStart("the old id beside the new", "session.start", map[string]any{"resume_session_id": "s1"})
	r.workDeps.runtime = true
	r.refusedStart("another program", "session.start", map[string]any{"cwd": tree, "resume_session_id": "s1"})
}

func TestClosingLeavesSharedFilesAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no such permission there")
	}
	r := newRig(t, sample())
	tree, _ := r.send("app")
	store := filepath.Join(t.TempDir(), "shared.txt")
	if err := errors.Join(os.WriteFile(store, []byte("shared\n"), 0o644), os.Link(store, filepath.Join(tree, "app/linked.txt"))); err != nil {
		t.Fatal(err)
	}
	must[*wire.CodeHandoffPackage](t)(r.collect())
	if st := must[os.FileInfo](t)(os.Stat(store)); st.Mode().Perm() != 0o644 {
		t.Errorf("a file outside the copy became %v", st.Mode())
	}
}

func TestACommitWithBothSpellings(t *testing.T) {
	files := sample()
	files["app/Data/a.txt"], files["app/data/b.txt"] = "a", "b"
	r := newRig(t, files)
	if runGit(t, r.repo, "ls-files", "app/Data") == "" {
		t.Skip("the file system has one of them")
	}
	tree, _ := r.send("app")
	write(t, tree, map[string]string{"app/Data/a.txt": "A", "app/data/b.txt": "B", "app/data/new.txt": "n"})
	if applied := must[*wire.CodeHandoffApplied](t)(r.apply(must[*wire.CodeHandoffPackage](t)(r.collect()))); applied.Changed != 3 {
		t.Errorf("applied %+v", applied)
	}
}

func TestAnAddressThatDoesNotParseIsNotShown(t *testing.T) {
	r := newRig(t, sample())
	runGit(t, r.repo, "config", "remote.origin.url", "https://me:hunter2%zz@code.example.com/x")
	_, err := r.source.Pack(t.Context(), r.packRequest("app"))
	wantCode(t, err, wire.CodeHandoffNoAccess)
	if strings.Contains(err.Error(), "hunter2") {
		t.Error("the refusal shows the sign-in")
	}
}

func TestAFolderThatCannotBeReadDoesNotKeepTheCopyOpen(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	r.workDeps.live["s1"] = tree
	// What cannot be done to another account's folder, played by a copy that cannot be renamed.
	dir := r.work.dir(sideWork, testID)
	if os.Getuid() == 0 || os.Chmod(dir, 0o500) != nil {
		t.Skip("the permission does not hold here")
	}
	defer os.Chmod(dir, 0o700)
	if _, err := r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}); err == nil {
		t.Fatal("the rename went through")
	}
	if !slices.Equal(r.workDeps.stopped, []string{"s1"}) {
		t.Errorf("stopped %v", r.workDeps.stopped)
	}
	r.refusedStart("after a revocation that got stuck", "session.start", map[string]any{"cwd": tree})
	if err := r.work.CheckStart(tree, "default"); err == nil {
		t.Error("the last look lets a start through")
	}
}

func TestAMessageDoesNotWakeASecondSession(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	if _, _, err := r.admit("session.send", map[string]any{"session_id": "s1"}); err != nil {
		t.Errorf("the one session cannot be woken: %v", err)
	}
	r.workDeps.live["s2"] = tree
	for _, method := range []string{"session.send", "session.source_send"} {
		_, _, err := r.admit(method, map[string]any{"session_id": "s1"})
		wantCode(t, err, wire.CodeHandoffDenied)
	}
	r.workDeps.alias = map[string]string{"s1": "s2"} // the same session after all
	if _, _, err := r.admit("session.source_send", map[string]any{"session_id": "s1"}); err != nil {
		t.Errorf("a message under the earlier id: %v", err)
	}
	r.refusedStart("Cursor by its type", "session.start", map[string]any{"cwd": tree, "launcher": "other", "agent_type": "cursor"})
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	_, _, err := r.admit("session.source_send", map[string]any{"session_id": "s1"})
	wantCode(t, err, wire.CodeHandoffClosed)
}

// letThrough are the calls about a session a closed copy still takes: they read it, end it or name it.
var letThrough = strings.Fields(`session.items session.items_window session.item session.image session.visualization session.input_previews
	session.info session.get session.list session.search session.transcript session.snapshot session.execution session.skills
	session.branches session.branch_subtree session.swarm session.context_detail session.share_projection
	session.echoes session.echo_status session.screen session.screen.before session.watch session.unwatch
	session.seen session.focus session.follow session.unfollow session.start.options session.route_fence
	session.interrupt session.owner_interrupt session.stop session.stop_if_idle session.close session.close_task_terminal
	session.retire session.retire_guarded session.archive session.archive_guarded session.unarchive
	session.rename_tab_if_current start.status checkpoint.list checkpoint.discard
	terminal.unwatch terminal.pace terminal.resize terminal.keepalive terminal.output.grant terminal.output.lease panes.close`)

// sessionMethods are the names in the node's source and the wire packages that a call about a session can have.
func sessionMethods(t *testing.T) []string {
	t.Helper()
	name := regexp.MustCompile(`"((?:session|assistant|codex|claude|terminal|checkpoint|start|agent)\.[a-z_]+(?:\.[a-z_]+)*)"`)
	found := map[string]bool{}
	for _, dir := range []string{"../..", "../../agentexec/termhost", "../../../proto", "../../../nodeproto", "../../../devicewire", "../../../assistantwire"} {
		files := must[[]string](t)(filepath.Glob(filepath.Join(dir, "*.go")))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			for _, m := range name.FindAllStringSubmatch(string(must[[]byte](t)(os.ReadFile(f))), -1) {
				found[m[1]] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// Every method of the node about a session is refused at once when its copy expired or was revoked, unless it only
// reads or ends the session. The names come from the source, so one that is added later is in this test.
func TestEverySessionCallEndsWithTheHandoff(t *testing.T) {
	methods := sessionMethods(t)
	for _, m := range []string{"codex.answer", "codex.owner_answer", "session.queue.send_now", "session.queue.edit", "session.rewind", "session.send",
		"session.send_unseen", "session.send_once", "session.source_send", "session.a2a.send", "session.a2a.wake", "session.keys", "session.modes",
		"session.switch", "session.clear", "session.attach", "session.rename", "session.codex.takeover.prepare", "session.codex.takeover.commit",
		"session.claude.takeover.prepare", "session.claude.takeover.commit", "start.continue", "agent.goal_sync", "checkpoint.restore", "checkpoint.fork",
		"terminal.input", "terminal.click", "terminal.scroll", "terminal.mouse"} {
		if !Held(m) {
			t.Errorf("%s is not held", m)
		}
		if !slices.Contains(methods, m) && !strings.HasPrefix(m, "session.a2a.") {
			t.Errorf("%s was not found in the source: the search is broken", m)
		}
	}
	for name, end := range map[string]struct {
		code string
		do   func(r *rig)
	}{
		"expired": {wire.CodeHandoffExpired, func(r *rig) { r.clock = r.grant.ExpiresAt }},
		"revoked": {wire.CodeHandoffClosed, func(r *rig) {
			must[*wire.CodeHandoffState](r.t)(r.work.Shut(r.t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, sample())
			tree, _ := r.send("app")
			_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
			done("s1", false)
			r.workDeps.live["s1"], r.workDeps.stuck = tree, true // it does not stop, and the sweep has not come by
			end.do(r)
			for _, m := range methods {
				params := map[string]any{"session_id": "s1", "control": map[string]any{"cols": 80}}
				raw, _ := json.Marshal(params)
				_, _, err := r.admit(m, params)
				looked := r.work.AdmitEvent(t.Context(), m, raw)
				if slices.Contains(letThrough, m) {
					if err != nil || looked != nil {
						t.Errorf("%s is refused: %v, %v", m, err, looked)
					}
				} else if refusalCode(err) != end.code || refusalCode(looked) != end.code {
					t.Errorf("%s got %v and %v, want %s", m, err, looked, end.code)
				}
			}
			for _, folder := range []string{"", tree} {
				if err := r.work.CheckSession(map[bool]string{true: "s1"}[folder == ""], folder); err == nil {
					t.Errorf("a late answer goes on (folder %q)", folder)
				}
			}
			if err := r.work.CheckSession("other", t.TempDir()); err != nil {
				t.Errorf("a session elsewhere is held: %v", err)
			}
		})
	}
}

// A caller cannot pick the handoff it is judged by, and an earlier id gets what the session it leads to gets.
func TestTheSessionDecidesNotTheCaller(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("waiting", false)
	r.workDeps.alias = map[string]string{"waiting": "thread", "older": "thread", "stranger": "elsewhere"}
	r.workDeps.live = map[string]string{"thread": tree, "elsewhere": t.TempDir()}
	for _, id := range []string{"waiting", "older", "thread"} {
		if _, _, err := r.admit("session.send", map[string]any{"session_id": id}); err != nil {
			t.Errorf("%s cannot be written to: %v", id, err)
		}
	}
	r.workDeps.live["second"] = tree
	r.workDeps.alias["waiting"] = "gone" // an earlier id of a session that does not run wakes no second one
	_, _, err := r.admit("session.send", map[string]any{"session_id": "waiting"})
	wantCode(t, err, wire.CodeHandoffDenied)
	r.workDeps.alias["waiting"], r.workDeps.stuck = "thread", true

	r.clock = r.grant.ExpiresAt
	for _, id := range []string{"waiting", "older", "thread"} {
		_, _, err := r.admit("session.send", map[string]any{"session_id": id, "cwd": t.TempDir()})
		wantCode(t, err, wire.CodeHandoffExpired)
	}
	if _, _, err := r.admit("session.send", map[string]any{"session_id": "stranger"}); err != nil {
		t.Errorf("a session outside is held: %v", err)
	}
}

func TestASessionOfOneHandoffDoesNotGoOnInAnother(t *testing.T) {
	r := newRig(t, sample())
	first, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": first})
	done("s1", false)
	r.grant.ID = "ho_89abcdef0123456789abcdef"
	second, _ := r.send("app")
	_, _, err := r.admit("session.start", map[string]any{"cwd": second, "resume_session_id": "s1"})
	wantCode(t, err, wire.CodeHandoffDenied)
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	_, _, err = r.admit("codex.answer", map[string]any{"session_id": "s1", "cwd": second}) // the open one does not cover it
	wantCode(t, err, wire.CodeHandoffClosed)
}

func TestATerminalInACopyIsItsAgents(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	r.workDeps.live["s1"], r.workDeps.alias = tree, map[string]string{"pane:p1": "s1"}
	drive := map[string]any{"cols": 80}
	for _, id := range []string{"s1", "pane:p1"} {
		if _, _, err := r.admit("terminal.watch", map[string]any{"session_id": id, "control": drive}); err != nil {
			t.Errorf("the Agent's own terminal %s: %v", id, err)
		}
	}
	delete(r.workDeps.live, "s1") // it quit, and its shell is left
	r.workDeps.live["pane:p2"] = tree
	for _, id := range []string{"s1", "pane:p2"} {
		if _, _, err := r.admit("terminal.watch", map[string]any{"session_id": id}); err != nil {
			t.Errorf("looking at %s: %v", id, err)
		}
	}
	delete(r.workDeps.live, "pane:p2")
	_, _, err := r.admit("terminal.watch", map[string]any{"session_id": "s1", "control": drive})
	wantCode(t, err, wire.CodeHandoffDenied)
	r.workDeps.live["pane:p2"] = tree
	for _, m := range []string{"panes.split", "panes.git"} {
		_, _, err = r.admit(m, map[string]any{"pane": "p2"})
		wantCode(t, err, wire.CodeHandoffDenied)
	}
	for _, m := range []string{"checkpoint.fork", "checkpoint.restore"} {
		_, _, err = r.admit(m, map[string]any{"session_id": "s1"})
		wantCode(t, err, wire.CodeHandoffDenied)
	}
	r.clock, r.workDeps.stuck = r.grant.ExpiresAt, true
	for _, m := range []string{"start.keys", "start.answer"} {
		_, _, err = r.admit(m, map[string]any{"pane": "p2"})
		wantCode(t, err, wire.CodeHandoffExpired)
	}
}

func TestACallThatHalfReadsIsStillHeld(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	r.workDeps.live["s1"] = tree
	raw := json.RawMessage(`{"pane":1,"session_id":"s1","text":"x"}`)
	_, _, _, err := r.work.Admit(t.Context(), "session.codex.takeover.commit", raw)
	wantCode(t, err, wire.CodeHandoffDenied)
	wantCode(t, r.work.AdmitEvent(t.Context(), "terminal.input", raw), wire.CodeHandoffDenied)
	if err := r.work.AdmitEvent(t.Context(), "terminal.input", json.RawMessage(`{"pane":1,"session_id":"s2"}`)); err != nil {
		t.Errorf("a session elsewhere is held: %v", err)
	}
}

func TestASessionThatComesUpAfterTheEndIsStopped(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	r.clock, r.workDeps.live["s1"] = r.grant.ExpiresAt, tree
	done("s1", false)
	if !slices.Equal(r.workDeps.stopped, []string{"s1"}) {
		t.Errorf("stopped %v", r.workDeps.stopped)
	}
}

// An Agent that was still coming up when its copy closed is ended when it is seen, also after the copy is gone.
func TestAnAgentThatCameUpLateIsEnded(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	for i, id := range []string{"late", "later"} {
		r.workDeps.live = map[string]string{id: tree, "elsewhere": t.TempDir()}
		r.work.Sweep(t.Context())
		if len(r.workDeps.stopped) != i+1 || r.workDeps.stopped[i] != id {
			t.Errorf("stopped %v, want %s last", r.workDeps.stopped, id)
		}
		must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeUnchanged}))
	}
}

// The tab a copy left behind is the user's: an Agent started there for other work is neither stopped nor held.
func TestAnAgentOfTheUsersInALeftTabIsLeftAlone(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	r.workDeps.live["own"], r.workDeps.runs = tree, map[string]string{"own": t.TempDir()}
	r.work.Sweep(t.Context())
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeUnchanged}))
	r.work.Sweep(t.Context())
	if len(r.workDeps.stopped) != 0 {
		t.Errorf("stopped %v", r.workDeps.stopped)
	}
	if _, _, err := r.admit("session.send", map[string]any{"session_id": "own"}); err != nil {
		t.Errorf("it is held: %v", err)
	}
}

func TestAReturnUnderWayEndsWithItsTime(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("s1", false)
	must[*wire.CodeHandoffPackage](t)(r.collect())
	if r.work.Ended("s1") || r.work.nextEnd(r.clock) == nil {
		t.Error("a return under way counts as ended, or its end is not waited for")
	}
	r.clock = r.grant.ExpiresAt
	if !r.work.Ended("s1") {
		t.Error("a return whose time ran out does not count as ended")
	}
}

// Some Agents are named by their pane, and the pane's id can come again after the copy is gone.
func TestAnIDThatComesAgainElsewhereIsAnother(t *testing.T) {
	r := newRig(t, sample())
	tree, _ := r.send("app")
	_, done, _ := r.admit("session.start", map[string]any{"cwd": tree})
	done("agy-w1-p1", false)
	r.workDeps.started = map[string]string{"agy-w1-p1": tree}
	r.workDeps.live["agy-w1-p1"] = t.TempDir()
	must[*wire.CodeHandoffState](t)(r.work.Shut(t.Context(), wire.CodeHandoffSealRequest{ID: testID}))
	r.workDeps.live["agy-w1-p1"] = t.TempDir()
	_, _, err := r.admit("session.send", map[string]any{"session_id": "agy-w1-p1"})
	wantCode(t, err, wire.CodeHandoffClosed) // the copy is still there
	must[*wire.CodeHandoffPurged](t)(r.work.Purge(t.Context(), wire.CodeHandoffPurgeRequest{ID: testID, Proof: wire.CodeHandoffPurgeUnchanged}))
	if _, _, err := r.admit("session.send", map[string]any{"session_id": "agy-w1-p1"}); err != nil {
		t.Errorf("another session is held: %v", err)
	}
	delete(r.workDeps.live, "agy-w1-p1")
	_, _, err = r.admit("session.start", map[string]any{"cwd": t.TempDir(), "resume_session_id": "agy-w1-p1"})
	wantCode(t, err, wire.CodeHandoffClosed)
}

func TestTheEndIsNotWaitedOutByTheMinute(t *testing.T) {
	r := newRig(t, sample())
	if r.work.nextEnd(r.clock) != nil {
		t.Error("an end with no copy")
	}
	tree, _ := r.send("app")
	r.workDeps.live["s1"] = tree
	r.work.now = time.Now
	rec := must[*record](t)(r.work.load(sideWork, testID))
	rec.Grant.ExpiresAt = time.Now().Add(100 * time.Millisecond)
	if err := r.work.save(rec); err != nil {
		t.Fatal(err)
	}
	if r.work.nextEnd(rec.Grant.ExpiresAt) != nil {
		t.Error("an end already looked at comes again")
	}
	if r.work.nextEnd(rec.Grant.ExpiresAt.Add(-time.Hour)) == nil {
		t.Error("an end that passed during another look is lost")
	}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); r.work.Watch(ctx) }()
	look := time.NewTicker(20 * time.Millisecond)
	defer look.Stop()
	for ctx.Err() == nil && must[*record](t)(r.work.load(sideWork, testID)).Phase != wire.CodeHandoffSealed {
		select {
		case <-look.C:
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		t.Error("the copy was not closed when its time was over")
	}
	stop()
	<-done
	if !slices.Equal(r.workDeps.stopped, []string{"s1"}) {
		t.Errorf("stopped %v", r.workDeps.stopped)
	}
}
