//go:build !windows

// Package integration runs code handoffs between two real nodes: each is a process of its own with its own home, joined
// to a real devices manager over 127.0.0.1. The repository is made here and served by a Git server on 127.0.0.1 that
// wants a sign-in, which only the source computer has.
//
//persona:layer testkit
package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodecmd"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const nodeEnv = "PERSONA_CODE_HANDOFF_TEST_NODE"

func TestMain(m *testing.M) {
	if os.Getenv(nodeEnv) != "" { // this process is one of the two computers
		ctx, stop := context.WithCancel(context.Background())
		if _, err := nodecmd.Run(ctx, stop, []string{"node"}, nodecmd.Build{Version: "test", Program: "persona-node"}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(dbtest.Main(m))
}

// computer is one node process and the connection the manager dials.
type computer struct {
	t     *testing.T
	id    string
	home  string
	addr  string
	bin   string // the only programs its node finds
	mu    sync.Mutex
	conns []net.Conn
	down  bool
	// cut ends the connection after this many bytes to the node (0: never).
	cut int64
}

func newComputer(t *testing.T, id string) *computer {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &computer{t: t, id: id, home: home, bin: filepath.Join(home, "test-bin")}
	// Git and a shell alone: a terminal engine or an Agent of this machine must not be started by a test.
	if err := os.Mkdir(c.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"git", "sh", "uname", "ps"} {
		if path, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(path, filepath.Join(c.bin, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.addr = l.Addr().String()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var nodes sync.WaitGroup
		defer nodes.Wait()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			nodes.Go(func() { c.serve(conn) })
		}
	}()
	t.Cleanup(func() {
		l.Close()
		c.disconnect(true)
		<-done
		_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error { // a closed copy has no permissions
			if d != nil && d.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	return c
}

// serve runs a node for one connection. Its environment is its own: a home, a path and nothing of this machine's.
func (c *computer) serve(conn net.Conn) {
	defer conn.Close()
	exe, err := os.Executable()
	if err != nil {
		c.t.Error(err)
		return
	}
	cmd := exec.Command(exe)
	cmd.Env = []string{nodeEnv + "=1", "HOME=" + c.home, "PERSONA_HOME=" + filepath.Join(c.home, ".persona"), "PATH=" + c.bin,
		"TMPDIR=" + c.home, "LANG=C", "SHELL=/bin/sh", "GIT_CONFIG_NOSYSTEM=1", "XDG_RUNTIME_DIR=" + c.home, "GOCOVERDIR=" + c.home}
	cmd.Dir = c.home
	in, err := cmd.StdinPipe()
	if err != nil {
		c.t.Error(err)
		return
	}
	cmd.Stdout = conn
	log, err := os.OpenFile(filepath.Join(c.home, "node.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		c.t.Error(err)
		return
	}
	defer log.Close()
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		c.t.Error(err)
		return
	}
	buf := make([]byte, 64<<10)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if _, err := in.Write(buf[:n]); err != nil {
				break
			}
			c.mu.Lock()
			if c.cut > 0 {
				if c.cut -= int64(n); c.cut <= 0 {
					c.cut, err = 0, net.ErrClosed
				}
			}
			c.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	conn.Close()
	in.Close()
	stopped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-stopped
	}
}

func (c *computer) dial(ctx context.Context) (net.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return nil, errors.New("the computer is off")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", c.addr)
	if err == nil {
		c.conns = append(c.conns, conn)
	}
	return conn, err
}

func (c *computer) disconnect(stay bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down = stay
	for _, conn := range c.conns {
		conn.Close()
	}
	c.conns = nil
}

// memory is a store without a database, for a run that has none.
type memory struct {
	mu   sync.Mutex
	rows map[string]db.CodeHandoff
}

func (m *memory) Setting(context.Context, string, any) (bool, error)     { return false, nil }
func (m *memory) PutSetting(context.Context, string, any) error          { return nil }
func (m *memory) TakeSetting(context.Context, string, any) (bool, error) { return false, nil }
func (m *memory) AddCodeHandoff(_ context.Context, h db.CodeHandoff) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h.Revision, h.CreatedAt, h.UpdatedAt = 1, time.Now(), time.Now()
	m.rows[h.ID] = h
	return nil
}
func (m *memory) UpdateCodeHandoff(_ context.Context, h db.CodeHandoff) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, ok := m.rows[h.ID]
	if !ok || was.Revision != h.Revision {
		return false, nil
	}
	was.Phase, was.Detail, was.Revision, was.UpdatedAt = h.Phase, h.Detail, h.Revision+1, time.Now()
	m.rows[h.ID] = was
	return true, nil
}
func (m *memory) CodeHandoff(_ context.Context, id string) (db.CodeHandoff, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.rows[id]
	return h, ok, nil
}
func (m *memory) CodeHandoffs(context.Context, int) ([]db.CodeHandoff, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.CodeHandoff
	for _, h := range m.rows {
		out = append(out, h)
	}
	return out, nil
}

func newMemory() *memory { return &memory{rows: map[string]db.CodeHandoff{}} }

// onPostgres keeps the handoffs in the real table and no settings: both nodes run on this machine and so have one
// machine id, which a manager that remembers it would take for one computer.
type onPostgres struct {
	*memory
	db *db.DB
}

func (s onPostgres) AddCodeHandoff(ctx context.Context, h db.CodeHandoff) error {
	return s.db.AddCodeHandoff(ctx, h)
}
func (s onPostgres) UpdateCodeHandoff(ctx context.Context, h db.CodeHandoff) (bool, error) {
	return s.db.UpdateCodeHandoff(ctx, h)
}
func (s onPostgres) CodeHandoff(ctx context.Context, id string) (db.CodeHandoff, bool, error) {
	return s.db.CodeHandoff(ctx, id)
}
func (s onPostgres) CodeHandoffs(ctx context.Context, limit int) ([]db.CodeHandoff, error) {
	return s.db.CodeHandoffs(ctx, limit)
}

func newStore(t *testing.T) devices.Store {
	if url := os.Getenv(dbtest.Env); url != "" {
		store, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		return onPostgres{newMemory(), store}
	}
	return newMemory()
}

type noHub struct{}

func (noHub) Call(context.Context, string, any, any) error { return nil }
func (noHub) Notify(string, any) error                     { return nil }

type fleet struct {
	t              *testing.T
	d              *devices.Devices
	source, worker *computer
	repo           string
	remote         string // the repository's address, without a sign-in
	asked          []devicewire.CodeHandoffView
	allow          bool
	store          devices.Store
	stop           func()
}

const user, password = "synthetic", "synthetic-sign-in"

func git(t *testing.T, c *computer, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"HOME=" + c.home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LANG=C"}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f *fleet) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := git(f.t, f.source, dir, args...)
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func put(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func newFleet(t *testing.T) *fleet {
	t.Helper()
	path, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git is not installed")
	}
	backend := filepath.Join(strings.TrimSpace(string(path)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend is not installed")
	}
	f := &fleet{t: t, source: newComputer(t, "source"), worker: newComputer(t, "worker"), allow: true}

	served := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != user || p != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="synthetic"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + served, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=" + user}}).ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.remote = server.URL + "/project.git"
	put(t, f.source.home, map[string]string{
		".gitconfig":       "[user]\n\tname = Test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n[credential]\n\thelper = store\n",
		".git-credentials": strings.Replace(server.URL, "://", "://"+user+":"+password+"@", 1) + "\n",
	})
	f.repo = filepath.Join(f.source.home, "project")
	put(t, f.repo, map[string]string{"app/main.txt": "one\n", "app/lib/util.txt": "two\n", "docs/private.txt": "not for the worker\n", "app/.gitignore": "build/\n"})
	f.git(f.repo, "init", "-q")
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "first")
	f.git(served, "clone", "-q", "--bare", f.repo, "project.git")
	f.git(filepath.Join(served, "project.git"), "config", "http.receivepack", "true")
	f.git(f.repo, "remote", "add", "origin", f.remote)

	f.store = newStore(t)
	f.start()
	return f
}

// start runs a manager and waits for both computers.
func (f *fleet) start() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.d = devices.New(devices.Options{Hub: noHub{}, Store: f.store, Logf: func(format string, args ...any) {
		if s := fmt.Sprintf(format, args...); strings.Contains(s, "code handoff") {
			f.t.Log(s)
		}
	}, DialNode: func(id string) func(context.Context) (net.Conn, error) {
		return map[string]func(context.Context) (net.Conn, error){"source": f.source.dial, "worker": f.worker.dial}[id]
	}})
	done := make(chan struct{})
	d := f.d
	go func() { defer close(done); _ = d.Run(ctx) }()
	var once sync.Once
	f.stop = func() { once.Do(func() { cancel(); <-done }) }
	f.t.Cleanup(f.stop)
	d.Configure(devicewire.Config{HubID: "hub", HubName: "hub", HubVersion: "test", Machines: []json.RawMessage{
		json.RawMessage(`{"id":"source","name":"Source","kind":"ssh"}`), json.RawMessage(`{"id":"worker","name":"Worker","kind":"ssh"}`)}})
	f.online("source", true)
	f.online("worker", true)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	look := time.NewTicker(50 * time.Millisecond)
	defer look.Stop()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); <-look.C {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func (f *fleet) online(id string, want bool) {
	f.t.Helper()
	eventually(f.t, fmt.Sprintf("%s online: %v", id, want), func() bool {
		s, ok := f.d.Summary(id)
		return ok && s.Online == want
	})
}

func (f *fleet) request() devicewire.CodeHandoffSend {
	return devicewire.CodeHandoffSend{Caller: devicewire.CodeHandoffCaller{Machine: "source", Session: "sender", Cwd: f.repo}, TodoID: "todo_1",
		Source: "source", Target: "worker", Repository: f.repo, Dirs: []string{"app"}, Access: "edit",
		Confirm: func(v devicewire.CodeHandoffView) error {
			f.asked = append(f.asked, v)
			if !f.allow {
				return errors.New("the owner said no")
			}
			return nil
		}}
}

func (f *fleet) send(req devicewire.CodeHandoffSend) devicewire.CodeHandoffView {
	f.t.Helper()
	v, err := f.d.CodeHandoffs().Send(f.t.Context(), req)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *fleet) now(id wire.CodeHandoffID) devicewire.CodeHandoffView {
	f.t.Helper()
	all, err := f.d.CodeHandoffs().List(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, v := range all {
		if v.ID == id {
			return v
		}
	}
	f.t.Fatalf("handoff %s is not listed", id)
	return devicewire.CodeHandoffView{}
}

func code(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// left are the files of a computer's handoff folders outside its records.
func (c *computer) left(id wire.CodeHandoffID) []string {
	var out []string
	for _, side := range []string{"source", "work"} {
		if dir := filepath.Join(c.home, ".persona/code-handoffs", side, string(id)); exists(dir) {
			out = append(out, dir)
		}
	}
	return out
}

var worker = devicewire.CodeHandoffCaller{Machine: "worker", Session: "agent"}

func TestSendWorkReturnDelete(t *testing.T) {
	f := newFleet(t)
	if out, err := git(t, f.worker, f.worker.home, "ls-remote", f.remote); err == nil {
		t.Fatalf("the worker can read the repository itself: %s", out)
	}
	if out, err := git(t, f.source, f.repo, "ls-remote", "origin"); err != nil {
		t.Fatalf("the source cannot read the repository: %v %s", err, out)
	}
	v := f.send(f.request())
	if v.Phase != devicewire.CodeHandoffSent || v.Files != 3 || !strings.HasPrefix(v.Path, f.worker.home) {
		t.Fatalf("sent as %+v", v)
	}
	if len(f.asked) != 1 || f.asked[0].Repository != "project" || !slices.Equal(f.asked[0].Dirs, []string{"app"}) || f.asked[0].Target.Name != "Worker" ||
		f.asked[0].Access != "edit" || f.asked[0].ExpiresAt.IsZero() {
		t.Fatalf("the owner was asked %+v", f.asked)
	}
	if exists(filepath.Join(v.Path, "docs")) || exists(filepath.Join(v.Path, ".git")) {
		t.Error("more than the folder was sent")
	}
	put(t, v.Path, map[string]string{"app/main.txt": "changed by the worker\n", "app/added.txt": "new\n"})
	head := f.git(f.repo, "rev-parse", "HEAD")
	c := worker
	c.Cwd = v.Path
	back, err := f.d.CodeHandoffs().Return(t.Context(), string(v.ID), c, false)
	if err != nil {
		t.Fatal(err)
	}
	if back.Phase != devicewire.CodeHandoffDeleted || back.Returned == nil || back.Returned.Changed != 2 || back.Deleted == nil || back.Deleted.Files < 4 {
		t.Fatalf("returned as %+v", back)
	}
	if got := f.git(f.repo, "show", back.Returned.Branch+":app/main.txt"); got != "changed by the worker" {
		t.Errorf("the branch has %q", got)
	}
	if f.git(f.repo, "rev-parse", "HEAD") != head || f.git(f.repo, "status", "--porcelain") != "" {
		t.Error("the owner's work tree changed")
	}
	if out := f.git(f.repo, "ls-remote", "origin"); strings.Contains(out, "handoff") {
		t.Errorf("something was pushed: %s", out)
	}
	if left := append(f.source.left(v.ID), f.worker.left(v.ID)...); left != nil {
		t.Errorf("still there: %v", left)
	}
	// The same again is covered by the owner's yes; asking for more is not.
	f.send(f.request())
	if len(f.asked) != 1 {
		t.Error("the owner was asked twice for the same")
	}
	more := f.request()
	more.Dirs = []string{"."}
	f.allow = false
	if _, err := f.d.CodeHandoffs().Send(t.Context(), more); err == nil || len(f.asked) != 2 {
		t.Errorf("more folders went without a new yes (%v)", err)
	}
}

func TestRefusedBeforeAnythingLeaves(t *testing.T) {
	f := newFleet(t)
	other := filepath.Join(f.source.home, "other")
	put(t, other, map[string]string{"a.txt": "a"})
	f.git(other, "init", "-q")
	for name, c := range map[string]struct {
		edit func(*devicewire.CodeHandoffSend)
		code string
	}{
		"another repository than the Agent's": {func(r *devicewire.CodeHandoffSend) { r.Caller.Cwd = other }, wire.CodeHandoffNoAccess},
		"an Agent nobody can place":           {func(r *devicewire.CodeHandoffSend) { r.Caller.Cwd = "" }, wire.CodeHandoffNoAccess},
		"an access that may push":             {func(r *devicewire.CodeHandoffSend) { r.Access = "push" }, wire.CodeHandoffDenied},
		"too long":                            {func(r *devicewire.CodeHandoffSend) { r.Life = 90 * 24 * time.Hour }, wire.CodeHandoffDenied},
		"no owner to ask":                     {func(r *devicewire.CodeHandoffSend) { r.Confirm = nil }, wire.CodeHandoffDenied},
		"an unknown computer":                 {func(r *devicewire.CodeHandoffSend) { r.Target = "nowhere" }, wire.CodeHandoffUnknown},
		"allowed no more after the card": {func(r *devicewire.CodeHandoffSend) {
			r.Allowed = func() error { return &rpc.Error{Code: wire.CodeHandoffDenied, Message: "no more"} }
		}, wire.CodeHandoffDenied},
	} {
		t.Run(name, func(t *testing.T) {
			r := f.request()
			c.edit(&r)
			if _, err := f.d.CodeHandoffs().Send(t.Context(), r); err == nil || code(err) != c.code {
				t.Errorf("got %v (%s), want %s", err, code(err), c.code)
			}
		})
	}
	// The source's own sign-in is gone: what is on its disk is no proof that it may still read the repository.
	if err := os.Remove(filepath.Join(f.source.home, ".git-credentials")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.CodeHandoffs().Send(t.Context(), f.request()); code(err) != wire.CodeHandoffNoAccess {
		t.Errorf("without a sign-in: %v", err)
	}
	if all, _ := f.d.CodeHandoffs().List(t.Context()); slices.ContainsFunc(all, func(v devicewire.CodeHandoffView) bool { return v.Remote == f.remote && v.Path != "" }) {
		t.Errorf("something was sent: %+v", all)
	}
	if exists(filepath.Join(f.worker.home, ".persona/code-handoffs/work")) {
		t.Error("the worker got something")
	}
}

func (f *fleet) startSession(cwd, mode string) error {
	raw, _ := json.Marshal(map[string]any{"cwd": cwd, "launcher": "claude", "prompt": "work", "permission_mode": mode})
	_, err := f.d.CallNode(f.t.Context(), "worker", "session.start", raw)
	return err
}

func TestTheWorkersNodeHoldsTheGrant(t *testing.T) {
	f := newFleet(t)
	read := f.request()
	read.Access = "read"
	v := f.send(read)
	for _, mode := range []string{"bypassPermissions", "acceptEdits"} {
		if err := f.startSession(v.Path, mode); code(err) != wire.CodeHandoffDenied {
			t.Errorf("%s in a read-only copy: %v", mode, err)
		}
	}
	if err := f.startSession("~"+strings.TrimPrefix(v.Path, f.worker.home), "bypassPermissions"); code(err) != wire.CodeHandoffDenied {
		t.Errorf("a path from the home got past the grant: %v", err)
	}
	raw, _ := json.Marshal(map[string]any{"cwd": v.Path, "launcher": "claude", "permission_mode": "bypassPermissions"})
	if _, err := f.d.CallNode(t.Context(), "worker", "session.start.work", raw); code(err) != wire.CodeHandoffDenied {
		t.Errorf("the work-session method got past the grant: %v", err)
	}
	if err := f.startSession(v.Path, "plan"); err == nil || strings.HasPrefix(code(err), "code_handoff") { // no terminal engine is there, so it ends later
		t.Errorf("plan in a read-only copy: %v", err)
	} else {
		t.Logf("a start that fits ends on: %s: %v", code(err), err)
	}
	put(t, v.Path, map[string]string{"app/main.txt": "changed anyway\n"})
	c := worker
	c.Cwd = v.Path
	got, err := f.d.CodeHandoffs().Return(t.Context(), string(v.ID), c, false)
	if code(err) != wire.CodeHandoffDenied || got.Phase != devicewire.CodeHandoffSent || !exists(v.Path) {
		t.Errorf("a read-only copy came back changed: %v, %+v", err, got)
	}
	// Passing the files on: the node's file tool refuses them, and another Agent may neither return nor revoke it.
	if _, err := f.d.CallNode(t.Context(), "worker", "file.pack", json.RawMessage(`{"path":"`+v.Path+`/app/main.txt"}`)); err == nil {
		t.Error("a file of the copy was packed for another computer")
	}
	stranger := devicewire.CodeHandoffCaller{Machine: "worker", Session: "stranger", Cwd: f.worker.home}
	if _, err := f.d.CodeHandoffs().Return(t.Context(), string(v.ID), stranger, false); code(err) != wire.CodeHandoffDenied {
		t.Errorf("a stranger returned it: %v", err)
	}
	if _, err := f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), c); code(err) != wire.CodeHandoffDenied {
		t.Errorf("the working Agent revoked it: %v", err)
	}
	if held, ok, err := f.d.CodeHandoffs().Holding(t.Context(), "worker", v.Path+"/app"); err != nil || !ok || held.Delegate {
		t.Errorf("Holding answers %+v %v %v", held, ok, err)
	}
}

func TestRevokedWithWorkInIt(t *testing.T) {
	f := newFleet(t)
	v := f.send(f.request())
	put(t, v.Path, map[string]string{"app/main.txt": "not returned\n"})
	got, err := f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{})
	if err != nil || got.Phase != devicewire.CodeHandoffClosed || got.Unreturned != 1 || !got.CanReturn || !got.CanDiscard || got.Path != "" {
		t.Fatalf("revoked as %+v, %v", got, err)
	}
	if exists(v.Path) || code(f.startSession(v.Path, "plan")) != wire.CodeHandoffClosed {
		t.Error("the copy is still open")
	}
	got, err = f.d.CodeHandoffs().Return(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{}, false)
	if err != nil || got.Phase != devicewire.CodeHandoffDeleted || got.Returned == nil || got.Returned.Changed != 1 {
		t.Fatalf("rescued as %+v, %v", got, err)
	}

	v = f.send(f.request())
	put(t, v.Path, map[string]string{"app/main.txt": "given up\n"})
	if _, err := f.d.CodeHandoffs().Discard(t.Context(), string(v.ID)); code(err) != wire.CodeHandoffClosed {
		t.Errorf("an open copy was discarded: %v", err)
	}
	if _, err := f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{}); err != nil {
		t.Fatal(err)
	}
	got, err = f.d.CodeHandoffs().Discard(t.Context(), string(v.ID))
	if err != nil || got.Phase != devicewire.CodeHandoffDeleted || f.worker.left(v.ID) != nil {
		t.Errorf("discarded as %+v, %v", got, err)
	}

	v = f.send(f.request()) // unchanged: nothing to keep
	got, err = f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{})
	if err != nil || got.Phase != devicewire.CodeHandoffDeleted || f.worker.left(v.ID) != nil {
		t.Errorf("an unchanged copy was revoked as %+v, %v", got, err)
	}
}

func TestExpiry(t *testing.T) {
	f := newFleet(t)
	r := f.request()
	r.Life = 8 * time.Second
	v := f.send(r)
	put(t, v.Path, map[string]string{"app/main.txt": "not returned\n"})
	eventually(t, "the handoff expires", func() bool { return time.Now().After(v.ExpiresAt) })
	if err := f.startSession(v.Path, "plan"); code(err) != wire.CodeHandoffExpired {
		t.Errorf("a session started after the end: %v", err)
	}
	f.d.CodeHandoffs().Settle(t.Context())
	if got := f.now(v.ID); got.Phase != devicewire.CodeHandoffClosed || got.Reason != devicewire.CodeHandoffExpired || got.Unreturned != 1 {
		t.Errorf("expired as %+v", got)
	}
}

func TestOfflineWorkerIsNotCalledDeleted(t *testing.T) {
	f := newFleet(t)
	v := f.send(f.request())
	f.worker.disconnect(true)
	f.online("worker", false)
	got, err := f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{})
	if err == nil || got.Phase != devicewire.CodeHandoffClosing || got.Deleted != nil || !exists(v.Path) {
		t.Fatalf("with the worker away: %+v, %v", got, err)
	}
	f.d.CodeHandoffs().Settle(t.Context())
	if got := f.now(v.ID); got.Phase != devicewire.CodeHandoffClosing || got.Error == "" {
		t.Fatalf("still away: %+v", got)
	}
	f.worker.disconnect(false)
	f.online("worker", true)
	eventually(t, "the copy is deleted after the worker is back", func() bool {
		f.d.CodeHandoffs().Settle(t.Context())
		return f.now(v.ID).Phase == devicewire.CodeHandoffDeleted
	})
	if f.worker.left(v.ID) != nil {
		t.Error("the copy is still there")
	}
}

func TestDroppedConnectionGoesOn(t *testing.T) {
	f := newFleet(t)
	noise, seed := make([]byte, 5<<20), uint32(7)
	for i := range noise {
		seed = seed*1664525 + 1013904223
		noise[i] = byte(seed >> 24)
	}
	put(t, f.repo, map[string]string{"app/big.bin": string(noise)})
	f.git(f.repo, "add", "-A")
	f.git(f.repo, "commit", "-q", "-m", "big")
	f.worker.mu.Lock()
	f.worker.cut = 3 << 20 // two pieces in, in the middle of the third
	f.worker.mu.Unlock()
	v, err := f.d.CodeHandoffs().Send(t.Context(), f.request())
	if err == nil || v.Phase != devicewire.CodeHandoffPreparing {
		t.Fatalf("a cut transfer is %+v, %v", v, err)
	}
	part, statErr := os.Stat(filepath.Join(f.worker.home, ".persona/code-handoffs/work", string(v.ID), "in.pkg"))
	if statErr != nil || part.Size() == 0 {
		t.Fatalf("nothing of the first try is there to go on from: %v", statErr)
	}
	t.Logf("cut after %d bytes", part.Size())
	f.online("worker", true)
	eventually(t, "the transfer ends", func() bool {
		f.d.CodeHandoffs().Settle(t.Context())
		return f.now(v.ID).Phase == devicewire.CodeHandoffSent
	})
	got, err := os.ReadFile(filepath.Join(f.now(v.ID).Path, "app/big.bin"))
	if err != nil || string(got) != string(noise) {
		t.Errorf("the file is not whole: %d bytes, %v", len(got), err)
	}
}

func TestDeletionGoesOnAfterRestarts(t *testing.T) {
	f := newFleet(t)
	v := f.send(f.request())
	put(t, v.Path, map[string]string{"app/main.txt": "worker\n"})
	// The worker's folder cannot be emptied, as when it stops in the middle: the return is stored, the deletion is not done.
	dir := filepath.Join(f.worker.home, ".persona/code-handoffs/work")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("root ignores the permissions this test uses")
	}
	got, err := f.d.CodeHandoffs().Return(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{}, false)
	if err == nil || got.Phase != devicewire.CodeHandoffDeleting || got.Returned == nil || got.Deleted != nil {
		t.Fatalf("an unfinished deletion is %+v, %v", got, err)
	}
	branch := f.git(f.repo, "rev-parse", got.Returned.Branch)
	f.stop() // the manager restarts, and both nodes with it
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.start()
	eventually(t, "the deletion ends", func() bool {
		f.d.CodeHandoffs().Settle(t.Context())
		return f.now(v.ID).Phase == devicewire.CodeHandoffDeleted
	})
	if left := append(f.source.left(v.ID), f.worker.left(v.ID)...); left != nil {
		t.Errorf("still there: %v", left)
	}
	if f.git(f.repo, "rev-parse", got.Returned.Branch) != branch {
		t.Error("the branch changed")
	}
}

func TestRevokingTakesTheYesBack(t *testing.T) {
	f := newFleet(t)
	agent := f.request().Caller
	first := f.send(f.request())
	if _, err := f.d.CodeHandoffs().Return(t.Context(), string(first.ID), agent, false); err != nil {
		t.Fatal(err)
	}
	second := f.send(f.request()) // covered by the first yes
	if len(f.asked) != 1 {
		t.Fatalf("asked %d times", len(f.asked))
	}
	if _, err := f.d.CodeHandoffs().Revoke(t.Context(), string(second.ID), devicewire.CodeHandoffCaller{}); err != nil {
		t.Fatal(err)
	}
	third := f.send(f.request())
	if len(f.asked) != 2 {
		t.Error("after a revocation the same went again without asking")
	}
	// The yes to a finished handoff can be taken back too.
	if done, err := f.d.CodeHandoffs().Return(t.Context(), string(third.ID), agent, false); err != nil || !done.Remembered || !done.CanRevoke {
		t.Fatalf("finished as %+v, %v", done, err)
	}
	if v, err := f.d.CodeHandoffs().Revoke(t.Context(), string(third.ID), devicewire.CodeHandoffCaller{}); err != nil || v.Phase != devicewire.CodeHandoffDeleted || v.Remembered {
		t.Fatalf("taken back as %+v, %v", v, err)
	}
	f.allow = false
	if _, err := f.d.CodeHandoffs().Send(t.Context(), f.request()); err == nil || len(f.asked) != 3 {
		t.Errorf("sent without a yes: %v, asked %d times", err, len(f.asked))
	}
}

func TestAnotherRemoteIsAskedFor(t *testing.T) {
	f := newFleet(t)
	f.send(f.request())
	f.git(f.repo, "remote", "remove", "origin")
	for range 2 { // nothing shows who may read it, so no yes is kept
		f.send(f.request())
	}
	if len(f.asked) != 3 || f.asked[0].Remote != f.remote || f.asked[2].Remote != "" {
		t.Errorf("asked %+v", f.asked)
	}
}

func TestAnUnreadableFileDoesNotKeepTheCopyOpen(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	f := newFleet(t)
	v := f.send(f.request())
	if err := os.Chmod(filepath.Join(v.Path, "app/main.txt"), 0); err != nil {
		t.Fatal(err)
	}
	got, err := f.d.CodeHandoffs().Return(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{}, false)
	if err == nil || got.Phase != devicewire.CodeHandoffSent || !got.CanRevoke {
		t.Fatalf("returned as %+v, %v", got, err)
	}
	got, err = f.d.CodeHandoffs().Revoke(t.Context(), string(v.ID), devicewire.CodeHandoffCaller{})
	if err != nil || got.Phase != devicewire.CodeHandoffClosed || exists(v.Path) {
		t.Errorf("revoked as %+v, %v", got, err)
	}
}
