package herdr

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/proto"
)

func (fl *fakeLaunch) launch(_ context.Context, bin, sock string) (<-chan error, error) {
	fl.starts.Add(1)
	fl.mu.Lock()
	fl.bins = append(fl.bins, bin)
	fl.mu.Unlock()
	if fl.launched != nil {
		select {
		case fl.launched <- struct{}{}:
		default:
		}
	}
	exited := make(chan error, 1)
	if fl.fail != nil {
		exited <- fl.fail
		return exited, nil
	}
	go func() {
		if fl.gate != nil {
			<-fl.gate // a server takes a moment to listen: concurrent callers find it down meanwhile
		}
		serveSocket(fl.t, sock)
	}()
	return exited, nil
}

func withLaunchHerdr(t *testing.T, fl *fakeLaunch) {
	t.Helper()
	fl.t = t
	prevLaunch, prevFind, prevWait := LaunchProcess, Find, ReadyWait
	LaunchProcess, Find, ReadyWait = fl.launch, func(context.Context, string) string { return "/opt/test/bin/herdr" }, 3*time.Second
	t.Cleanup(func() { LaunchProcess, Find, ReadyWait = prevLaunch, prevFind, prevWait })
}

// fakeLaunch counts starts of herdr's server and, unless fail says why not, serves its socket like a started one.
type fakeLaunch struct {
	t        *testing.T
	starts   atomic.Int32
	launched chan struct{}
	gate     chan struct{} // a slow server opens only once the test lets it
	fail     error         // the server exits with it
	bins     []string
	mu       sync.Mutex
}

func serveSocket(t *testing.T, sock string) {
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Errorf("listen %s: %v", sock, err)
		return
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
}

type serverFixture struct {
	Server
	hosts *host.Registry
}

func downHerdrNode(t *testing.T) (*serverFixture, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "herdr", "herdr.sock")
	return &serverFixture{hosts: host.NewRegistry(classic.NewHost(&herdr.Client{Socket: sock}, nil))}, sock
}

// Down, installed and allowed: the server is started once, from the login shell's herdr, and the call returns once
// its socket answers — eight requests at once (a burst from the phone) still start one server.
func TestEnsureHerdrStartsOneServer(t *testing.T) {
	n, sock := downHerdrNode(t)
	fl := &fakeLaunch{gate: make(chan struct{}), launched: make(chan struct{}, 1)}
	withLaunchHerdr(t, fl)
	t.Cleanup(func() {
		select {
		case <-fl.gate:
		default:
			close(fl.gate)
		}
	})
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = n.Ensure(context.Background(), n.hosts, "test")
		}()
	}
	select {
	case <-fl.launched:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the one server start shared by concurrent callers")
	}
	if fl.starts.Load() != 1 {
		t.Fatalf("wanted one shared launch, got %d", fl.starts.Load())
	}
	close(fl.gate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if got := fl.starts.Load(); got != 1 {
		t.Fatalf("%d servers started, want 1", got)
	}
	if fl.bins[0] != "/opt/test/bin/herdr" || !Alive(context.Background(), sock) {
		t.Fatalf("started %v; alive %v", fl.bins, Alive(context.Background(), sock))
	}
	// Running now: the next request does not start another.
	if err := n.Ensure(context.Background(), n.hosts, "test"); err != nil || fl.starts.Load() != 1 {
		t.Fatalf("again: %v, %d starts", err, fl.starts.Load())
	}
}

func (n *serverFixture) ensureHerdr(ctx context.Context, why string) error {
	return n.Ensure(ctx, n.hosts, why)
}

// The node starting with herdr down starts it — after the hub said it may (node.configure), not before.
func TestHerdrAtNodeStartWaitsForTheHub(t *testing.T) {
	n, _ := downHerdrNode(t)
	fl := &fakeLaunch{}
	withLaunchHerdr(t, fl)
	prev := StartWait
	StartWait = time.Hour
	t.Cleanup(func() { StartWait = prev })
	done := make(chan struct{})
	go func() { n.Server.AtStart(context.Background(), n.ensureHerdr); close(done) }()
	// A hub that never answers leaves the start blocked until its timeout; no fixed sleep is needed to check this.
	select {
	case <-done:
		t.Fatal("herdrAtStart returned before the hub answered")
	case <-time.After(time.Second):
	}
	if fl.starts.Load() != 0 {
		t.Fatal("started before the hub said")
	}
	n.Server.Configure(proto.Bool(false), nil)
	<-done
	if fl.starts.Load() != 0 {
		t.Fatal("started although turned off")
	}

	n2, _ := downHerdrNode(t)
	StartWait = 10 * time.Millisecond // an older hub never says: on
	n2.Server.AtStart(context.Background(), n2.ensureHerdr)
	if fl.starts.Load() != 1 {
		t.Fatalf("%d starts", fl.starts.Load())
	}
}
