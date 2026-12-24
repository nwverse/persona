package codehandoff

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

const (
	gitStep    = 2 * time.Minute
	remoteStep = 30 * time.Second
)

// quiet are the options every command here runs with: no hook and no file system monitor, objects as they are in the
// repository (no replacement, no fetch of a missing one), and written ones flushed to the disk.
var quiet = []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.excludesFile=" + os.DevNull, "-c", "core.fsync=all", "-c", "core.fsyncMethod=fsync"}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := localws.GitCmd(ctx, dir, append(append([]string(nil), quiet...), args...)...)
	// A GIT_DIR, GIT_INDEX_FILE and the like from the node's own start would point the command somewhere else.
	kept := cmd.Env[:0:0]
	for _, kv := range cmd.Env {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_REPLACE_REF_BASE":
			continue
		}
		kept = append(kept, kv)
	}
	cmd.Env = append(kept, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_LITERAL_PATHSPECS=1")
	return cmd
}

// git runs one command and returns what it printed. Its own error text stays out of the error: it can name a remote's
// address.
func git(ctx context.Context, dir string, in io.Reader, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitStep)
	defer cancel()
	cmd := gitCmd(ctx, dir, args...)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Env = in, &out, append(cmd.Env, env...)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.String(), nil
}

func gitLine(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := git(ctx, dir, nil, nil, args...)
	return strings.TrimSpace(out), err
}

// repo is a repository's work tree on this computer.
type repo struct {
	root   string // the top of the work tree, links followed
	common string // its Git folder, shared by its worktrees
	hooks  string // the repository's own hooks folder relative to root, "" when it has none in the tree
}

func openRepo(ctx context.Context, dir string) (*repo, error) {
	if !filepath.IsAbs(dir) {
		return nil, refuse(wire.CodeHandoffNoAccess, "the repository's folder must be an absolute path")
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, refuse(wire.CodeHandoffNoAccess, "%s cannot be read on this computer", dir)
	}
	// Git refuses a repository of another account here (safe.directory), which is this check's too.
	out, err := gitLine(ctx, real, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	root, common, ok := strings.Cut(out, "\n")
	if err != nil || !ok {
		return nil, refuse(wire.CodeHandoffNoAccess, "%s is not in a Git work tree this computer's Persona account can use", dir)
	}
	r := &repo{root: filepath.FromSlash(root), common: filepath.FromSlash(common)}
	if r.root, err = filepath.EvalSymlinks(r.root); err != nil {
		return nil, err
	}
	if r.common, err = filepath.EvalSymlinks(r.common); err != nil {
		return nil, err
	}
	r.hooks = r.hooksFolder(ctx)
	return r, nil
}

// hooksFolder is core.hooksPath when it is in the work tree: files there run on the owner's computer.
func (r *repo) hooksFolder(ctx context.Context) string {
	cmd := localws.GitCmd(ctx, r.root, "config", "--type=path", "--get", "core.hooksPath")
	out, err := cmd.Output()
	p := strings.TrimSpace(string(out))
	if err != nil || p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if p, err = filepath.Rel(r.root, p); err != nil {
			return ""
		}
	}
	p = filepath.ToSlash(filepath.Clean(p))
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

// remoteForms are the addresses a repository's remote may have here: https, http, ssh, "host:path" and a folder. A remote
// helper ("ext::…") or an option would run a command.
var remoteForms = lazyre.New(`^(?:https?|ssh|file)://[!-~]+$|^/[!-~]*$|^(?:[A-Za-z0-9_.-]+@)?[A-Za-z0-9][A-Za-z0-9_.-]*:[!-9;-~][!-~]*$`)

// canRead proves that this computer may read the repository now: the remote answers with the sign-in the account has.
// Git runs outside the repository, so nothing its own configuration names (an ssh command, a credential helper) runs
// here before anyone was asked. It answers the address without a sign-in, "" for a repository that has no remote and so
// belongs to this account alone; the owner's card says which.
func (r *repo) canRead(ctx context.Context) (remote string, err error) {
	out, err := gitLine(ctx, r.root, "remote")
	if err != nil {
		return "", err
	}
	names := strings.Fields(out)
	if len(names) == 0 {
		return "", nil
	}
	name := names[0]
	if slices.Contains(names, "origin") {
		name = "origin"
	}
	address, err := gitLine(ctx, r.root, "config", "--get", "remote."+name+".url")
	if _, bad := url.Parse(address); err != nil || !remoteForms.MatchString(address) || strings.ContainsAny(address, "`<>()") || strings.Contains(address, "://") && bad != nil {
		return "", refuse(wire.CodeHandoffNoAccess, "the remote %q has an address Persona does not use", name)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteStep)
	defer cancel()
	cmd := gitCmd(ctx, os.TempDir(), "ls-remote", "--quiet", "--", address, "HEAD")
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(os.TempDir()), "GIT_DIR="+os.DevNull, "GIT_ALLOW_PROTOCOL=https:http:ssh:file")
	cmd.Stdout = io.Discard
	if err := cmd.Run(); err != nil {
		return "", refuse(wire.CodeHandoffNoAccess, "the repository's remote %q did not let this computer read it; sign in there or try again when it answers", name)
	}
	return bareAddress(address), nil
}

// bareAddress is a remote's address without what may be a sign-in.
func bareAddress(address string) string {
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		return u.String()
	}
	if at := strings.IndexByte(address, '@'); at >= 0 && at < strings.IndexByte(address, ':') {
		return address[at+1:]
	}
	return address
}

func (r *repo) commit(ctx context.Context, rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", refuse(wire.CodeHandoffMismatch, "name the commit to send")
	}
	id, err := gitLine(ctx, r.root, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil || len(id) != 40 && len(id) != 64 {
		return "", refuse(wire.CodeHandoffMismatch, "the repository has no commit %q", rev)
	}
	return id, nil
}

type treeEntry struct {
	mode, object, path string
	size               int64
}

func (r *repo) list(ctx context.Context, commit string) ([]treeEntry, error) {
	out, err := git(ctx, r.root, nil, nil, "ls-tree", "-r", "-z", "-l", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var list []treeEntry
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		meta, p, ok := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 {
			return nil, errors.New("git ls-tree answered in a form Persona does not know")
		}
		size, _ := strconv.ParseInt(f[3], 10, 64) // "-" for a submodule
		list = append(list, treeEntry{mode: f[0], object: f[2], path: p, size: size})
	}
	return list, nil
}

// objects reads blobs through one git process.
type objects struct {
	cancel context.CancelFunc
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
}

func (r *repo) objects(ctx context.Context) (*objects, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := gitCmd(ctx, r.root, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	return &objects{cancel: cancel, cmd: cmd, in: in, out: bufio.NewReaderSize(out, 64<<10)}, nil
}

func (o *objects) close() {
	o.in.Close()
	o.cancel()
	_ = o.cmd.Wait()
}

// blob reads one object, at most limit bytes.
func (o *objects) blob(id string, limit int64) ([]byte, error) {
	if _, err := io.WriteString(o.in, id+"\n"); err != nil {
		return nil, err
	}
	head, err := o.out.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(head)
	if len(f) != 3 || f[1] != "blob" {
		return nil, refuse(wire.CodeHandoffUnsupported, "the repository does not hold every file of that commit (a partial clone)")
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil || size > limit {
		return nil, refuse(wire.CodeHandoffTooLarge, "a file is over the size limit")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(o.out, data); err != nil {
		return nil, err
	}
	if _, err := o.out.Discard(1); err != nil {
		return nil, err
	}
	return data, nil
}
