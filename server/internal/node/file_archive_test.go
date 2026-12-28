package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	archiveops "github.com/nwverse/persona/server/internal/node/machineops/local/archive"
	"github.com/nwverse/persona/server/internal/node/machineops/local/archive/archivetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newArchiveTestNode(t *testing.T) (*Node, string) {
	t.Helper()
	home := t.TempDir()
	n := &Node{home: home}
	t.Cleanup(func() { n.archiveStreams.closeAll() })
	return n, home
}

func assertArchiveRPCCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected RPC error %q, got nil", wantCode)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error(%q), got %T: %v", wantCode, err, err)
	}
	if re.Code != wantCode {
		t.Fatalf("RPC error code = %q (message %q), want %q", re.Code, re.Message, wantCode)
	}
}

func TestArchivePathGuardAndRPCDispatch(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	// Secret directory must be refused by pathguard (same as file.read / file.chunk).
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "keys.zip"), archivetest.Zip(t, []archivetest.ZipItem{{Name: "a.txt", Data: []byte("secret")}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/.ssh/keys.zip"}); err == nil {
		t.Fatal("expected pathguard refusal for ~/.ssh/keys.zip")
	}

	// Missing file returns CodeNotFound.
	_, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/missing.zip"})
	assertArchiveRPCCode(t, err, proto.CodeNotFound)

	// Dispatch through handleMethod (verifying nodeRPC registration).
	zipPath := filepath.Join(home, "demo.zip")
	body := strings.Repeat("hello archive streaming\n", 100)
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "folder", IsDir: true},
		{Name: "folder/hello.txt", Data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	rawListParams, _ := json.Marshal(proto.ArchiveListRequest{Path: "~/demo.zip"})
	res, err := n.handleMethod(ctx, proto.MethodFileArchiveList, rawListParams)
	if err != nil {
		t.Fatalf("handleMethod(file.archive_list): %v", err)
	}
	list := res.(*proto.ArchiveListResponse)
	if list.Format != "zip" || list.TotalEntries != 2 {
		t.Fatalf("unexpected handleMethod list: %+v", list)
	}

	// Reading a directory entry returns archive_invalid_entry.
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder", Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeArchiveInvalidEntry)

	// Reading with an unknown/evicted stream_id falls back cleanly to reopening and skipping.
	c1, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 100})
	if err != nil || c1.EOF || len(c1.Data) != 100 {
		t.Fatalf("first chunk = %+v, err=%v", c1, err)
	}
	n.archiveStreams.closeAll()
	c2, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, StreamID: c1.StreamID, Offset: 100, Length: 4096})
	if err != nil || !c2.EOF || string(c1.Data)+string(c2.Data) != body {
		t.Fatalf("fallback chunk failed: len1=%d len2=%d eof=%v err=%v", len(c1.Data), len(c2.Data), c2.EOF, err)
	}

	// Revision mismatch returns file_changed.
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: "stale-rev", Offset: 0, Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	// Probe length=0 returns MIME without consuming bytes, and next chunk starts at offset 0.
	probe, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 0})
	if err != nil || probe.Mime != "text/plain" || len(probe.Data) != 0 || probe.EOF {
		t.Fatalf("probe = %+v, err=%v", probe, err)
	}
	n.archiveStreams.closeAll()

	// Ensure nothing was extracted onto disk in home besides the files we explicitly wrote.
	if _, err := os.Stat(filepath.Join(home, "folder")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive entry should never be extracted to disk, stat err=%v", err)
	}
}

type archiveCloserFunc func() error

func (fn archiveCloserFunc) Close() error { return fn() }

func TestArchiveEntryDiscardsStaleStreamOnRevisionMismatch(t *testing.T) {
	n, home := newArchiveTestNode(t)
	ctx := context.Background()

	zipPath := filepath.Join(home, "mutating.zip")
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "data.txt", Data: []byte(strings.Repeat("v1 ", 200))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := n.archiveList(ctx, proto.ArchiveListRequest{Path: "~/mutating.zip"})
	if err != nil {
		t.Fatalf("archiveList: %v", err)
	}
	c1, err := n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision, Offset: 0, Length: 64,
	})
	if err != nil || c1.StreamID == "" || c1.EOF {
		t.Fatalf("c1 = %+v, err=%v", c1, err)
	}

	// Mutate the archive on disk so its revision changes.
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "data.txt", Data: []byte(strings.Repeat("v2-longer ", 300))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = n.archiveEntry(ctx, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision,
		StreamID: c1.StreamID, Offset: 64, Length: 64,
	})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	if cached := n.archiveStreams.Len(); cached != 0 {
		t.Fatalf("stale stream was not discarded on revision mismatch: cached=%d, want 0", cached)
	}
}

func TestNodeServeClosesArchiveStreamsOnExit(t *testing.T) {
	shortHome(t)
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.logger = log.New(io.Discard, "", 0)

	var closed atomic.Bool
	n.archiveStreams.Put(archiveops.NewStream(
		"/demo.zip", "r1", "hello.txt",
		archiveCloserFunc(func() error { closed.Store(true); return nil }),
	))

	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, pr, io.Discard, nil) }()

	_ = pw.Close()
	select {
	case err := <-serveDone:
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("Node.Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not exit")
	}
	if !closed.Load() {
		t.Fatal("expected Node.Serve exit to close cached archive streams")
	}
}
