package codexdaemon

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/proto"
)

// A Unix endpoint whose socket is missing is not dialled again on the next call; once its app-server listens there,
// the next call joins it.
func TestCodexRemoteBackoffJoinsANewSocketAtOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	dir, err := os.MkdirTemp("/tmp", "cxb") // sun_path is short on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "app-server-control.sock")
	spec := proto.CodexServer{ID: "unix", Home: canonicalCodexHome(home, n.home), Endpoint: "unix://" + socket}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	retry := func() (fails int, at time.Time, live bool) {
		n.mu.Lock()
		defer n.mu.Unlock()
		_, live = n.remotes[spec.ID]
		at, _ = n.retryBook.At(spec.ID)
		return n.retryBook.Fails(spec.ID), at, live
	}

	n.ensureRemote(ctx, spec)
	waitFor(t, "the failed attempt", func() bool { b, _, live := retry(); return !live && b == 1 })
	first, firstAt, _ := retry()
	n.ensureRemote(ctx, spec)
	if b, at, live := retry(); live || b != first || !at.Equal(firstAt) {
		t.Fatal("dialled again at once, the socket still missing")
	}

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(socket, 0o600)
	f := &codexdriver.Server{Home: home, Threads: []string{remoteRaw}}
	server := &http.Server{Handler: http.HandlerFunc(f.Serve)}
	go server.Serve(ln)
	defer server.Close()
	n.ensureRemote(ctx, spec)
	waitFor(t, "joined the new socket", func() bool {
		_, _, err := n.Owner(n.Register(home, remoteRaw, ""))
		return err == nil
	})
	n.mu.Lock()
	c := n.remotes[spec.ID]
	n.mu.Unlock()
	c.close()
	waitFor(t, "the backoff cleared", func() bool { b, _, live := retry(); return !live && b == 0 })
}
