//go:build !windows

package local

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestZipSkipsFIFOWithoutHangingOrInflatingCounts(t *testing.T) {
	host, home := newTestCopyHost(t)
	eng := NewZipEngine(host)
	dir := filepath.Join(home, "pipedir")
	makeCopyTestFile(t, filepath.Join(dir, "ok.txt"), "ok")
	fifo := filepath.Join(dir, "named.pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	var reg OperationRegistry
	rep, err := reg.Start("op-zip-fifo", "zip")
	if err != nil {
		t.Fatal(err)
	}
	out, err := eng.ZipPaths(context.Background(), []string{"~/pipedir"}, "", "~/pipedir", "Pipe.zip", testProgress{rep: rep})
	rep.Finish(err)
	if err != nil {
		t.Fatalf("zip with FIFO: %v", err)
	}
	zipPath := filepath.Join(dir, out.Name)
	names := zipEntryMap(t, zipPath)
	if _, exists := names["pipedir/named.pipe"]; exists {
		t.Fatalf("FIFO was included in zip: %v", names)
	}
	if names["pipedir/ok.txt"] != "file:ok" {
		t.Fatalf("missing ok.txt in zip: %v", names)
	}
	if out.Files != 2 {
		t.Fatalf("out.Files = %d, want 2 (pipedir/ + ok.txt)", out.Files)
	}
	op, ok := reg.Get("op-zip-fifo")
	if !ok || op.FilesDone != 2 || op.FilesTotal != 2 || op.BytesDone != 2 || op.BytesTotal != 2 {
		t.Fatalf("progress with FIFO = %+v (ok=%v), want FilesDone=FilesTotal=2 BytesDone=BytesTotal=2", op, ok)
	}
	// Verify no temp files left behind.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "ok.txt" && e.Name() != "named.pipe" && e.Name() != "Pipe.zip" {
			t.Fatalf("unexpected entry left in pipedir: %s", e.Name())
		}
	}
}
