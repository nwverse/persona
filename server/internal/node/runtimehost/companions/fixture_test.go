package companions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fixture struct {
	*Set
	run    Run
	reg    *runtimeowner.Directory
	logger *log.Logger
	home   string
}

func (f *fixture) CompanionRun() Run                                    { return f.run }
func (f *fixture) CompanionHome() string                                { return f.home }
func (f *fixture) Reserved(string) bool                                 { return false }
func (f *fixture) RememberAgyRoot(string)                               {}
func (f *fixture) EnsureDesktopMCP()                                    {}
func (f *fixture) SystemProxy(_ context.Context, env []string) []string { return env }
func (f *fixture) ShellProxy(_ context.Context, env []string) []string  { return env }

func newFixture(t *testing.T, sock string) *fixture {
	f := &fixture{run: NewRun(context.Background(), sock, "", false, false, nil, nil, nil), logger: log.New(io.Discard, "", 0), reg: runtimeowner.New(), home: os.Getenv("HOME")}
	cfg := NewConfig(filepath.Dir(sock), "/bin/personad", f.home, "/usr/bin", nil, f.logger)
	f.Set = Register(bridgehub.New(), f.reg, cfg, f, f, Hosting{}, AgySettings{})
	return f
}

func (f *fixture) serve(ctx context.Context, server net.Conn) {
	peer := rpc.New("bridge", server)
	defer server.Close()
	h := f.reg.Open(runtimeowner.NewOpenConn(peer).WithDrop(func() { server.Close() }))
	peer.OnRequest = func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method != "runtime.hello" {
			return nil, errors.New("unexpected call")
		}
		var hello runtimewire.Hello
		if err := json.Unmarshal(p, &hello); err != nil {
			return nil, err
		}
		a, err := f.Prepare(ctx, runtimeowner.Incoming(h, hello))
		defer a.Release()
		claim, updateOnly := a.Registration()
		if err != nil || updateOnly {
			return nil, err
		}
		stale, err := f.reg.Hello(h, hello, f.Reserved, claim)
		if err != nil {
			return nil, err
		}
		a.Registered()
		for _, old := range stale {
			old.End(errors.New("reconnected"))
		}
		a.Joined()
		return true, nil
	}
	peer.Serve(ctx, server)
	f.reg.Remove(h)
	f.Left(h)
}

type connectedPeer struct {
	conn           net.Conn
	peer           *rpc.Peer
	reply, entered chan struct{}
}

func holdAgyCall(t *testing.T, ctx context.Context, rt *connectedPeer, h *runtimeowner.Conn) (chan struct{}, <-chan error) {
	done := make(chan error, 1)
	go func() { done <- h.Peer().Call(ctx, "hold", nil, nil) }()
	select {
	case <-rt.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return rt.reply, done
}

func dialRuntime(t *testing.T, f *fixture, hello map[string]any) *connectedPeer {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { client.Close() })
	go f.serve(t.Context(), server)
	p := rpc.New("runtime", client)
	rt := &connectedPeer{client, p, make(chan struct{}), make(chan struct{})}
	p.OnRequest = func(ctx context.Context, m string, _ json.RawMessage) (any, error) {
		if m == "hold" {
			close(rt.entered)
			select {
			case <-rt.reply:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return true, nil
	}
	go p.Serve(t.Context(), client)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.Call(ctx, "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}
	return rt
}

type lockedLog struct {
	mu sync.Mutex
	s  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.s.Write(p)
}
func (l *lockedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.s.String() }

func starts(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Fields(string(b))
}

func markedUntilTerm(marks, mark string) *exec.Cmd {
	script := fmt.Sprintf("trap 'echo stopped >> %q; exit 0' TERM; echo %s >> %q; while :; do sleep 0.02; done", marks, mark, marks)
	return exec.Command("/bin/sh", "-c", script)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 5*time.Second, what, ok)
}

func waitWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}
