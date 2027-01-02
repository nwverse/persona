//go:build linux

package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
	"golang.org/x/sys/unix"
)

// Measure reads on this thread so background node goroutines cannot charge
// this fixture for their I/O. Linux counts cached reads as well as disk reads.
func threadReadBytes(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/io", unix.Gettid()))
	if err != nil {
		t.Skipf("thread I/O counters unavailable: %v", err)
	}
	var n int64
	if _, err := fmt.Sscanf(string(data), "rchar: %d", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAgyReadBytesForUnchangedAndAppendedExport(t *testing.T) {
	l := &Local{}
	dir := t.TempDir()
	large := exportLine(0, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:00Z", strings.Repeat("x", 8<<20))
	file := writeExport(t, dir, metaTestID, large)
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the transcript metadata to settle", func() bool {
		return time.Since(info.ModTime()) > time.Second && time.Since(diskindex.FileChangeTime(info)) > time.Second
	})
	first := readNow(t, l, dir)
	if len(first.Items()) != 1 {
		t.Fatalf("warm-up returned %d items", len(first.Items()))
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	before := threadReadBytes(t)
	for range 3 {
		if h := readNow(t, l, dir); h.Seq() != 1 || h.Token() != first.Token() {
			t.Fatalf("unchanged export returned seq %d and history %q", h.Seq(), h.Token())
		}
	}
	steady := threadReadBytes(t) - before

	appendTestFile(t, file, exportLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "next"))
	before = threadReadBytes(t)
	h := readNow(t, l, dir)
	incremental := threadReadBytes(t) - before
	if len(h.Items()) != 2 || h.Items()[1].Text != "next" || h.Token() != first.Token() {
		t.Fatalf("append returned %d items and history %q", len(h.Items()), h.Token())
	}
	t.Logf("three settled reads: %d bytes, one append: %d bytes", steady, incremental)
	if steady > 4<<10 || incremental > 32<<10 {
		t.Fatalf("unexpected full export read: settled %d bytes, append %d bytes", steady, incremental)
	}
}

func TestAgyReadDetectsSameSizeRewriteWithRestoredMtime(t *testing.T) {
	l := &Local{}
	dir := t.TempDir()
	file := writeExport(t, dir, metaTestID, exportLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "first"))
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	root, err := agytranscript.Brain(dir, metaTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := filepath.Join(dir, metaTestID)
	initial, previous, err := l.Read(nil, root, key, metaTestID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(exportLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "other")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	rewritten, _, err := l.Read(nil, root, key, metaTestID, previous)
	if err != nil || rewritten.Token() == initial.Token() || len(rewritten.Items()) != 1 || rewritten.Items()[0].Text != "other" {
		t.Fatalf("watch reused overwritten export: history %q, %d items, error %v", rewritten.Token(), len(rewritten.Items()), err)
	}
}

func TestAgyReadVerifiesPrefixWhenGrowthStops(t *testing.T) {
	const contentSize = 32 << 10
	const firstTime = "2026-01-01T00:00:00Z"
	original := strings.Repeat("x", contentSize)
	line := exportLine(0, "PLANNER_RESPONSE", "DONE", firstTime, original)
	l := &Local{}
	dir := t.TempDir()
	file := writeExport(t, dir, metaTestID, line)
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, past, past); err != nil {
		t.Fatal(err)
	}
	before := readNow(t, l, dir)
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const changed = contentSize / 2
	_, writeErr := f.WriteAt([]byte("y"), int64(strings.Index(line, original)+changed))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	appendTestFile(t, file, exportLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "next"))
	firstGrowthRead := readNow(t, l, dir)
	if len(firstGrowthRead.Items()) != 2 {
		t.Fatalf("growth returned %d items, want two", len(firstGrowthRead.Items()))
	}
	confirmed := readNow(t, l, dir)
	if len(confirmed.Items()) != 2 || confirmed.Items()[0].Text[changed] != 'y' || confirmed.Token() == before.Token() {
		t.Fatal("the next read did not verify the prefix and update its generation")
	}
	t.Logf("same-inode rewrite in a growing file: first read %q, reverified %q", firstGrowthRead.Items()[0].Text[changed], confirmed.Items()[0].Text[changed])
}

func TestAgyReadVerifiesPrefixDuringContinuousGrowth(t *testing.T) {
	const contentSize = 32 << 10
	const firstTime = "2026-01-01T00:00:00Z"
	original := strings.Repeat("x", contentSize)
	line := exportLine(0, "PLANNER_RESPONSE", "DONE", firstTime, original)
	l := &Local{}
	dir := t.TempDir()
	file := writeExport(t, dir, metaTestID, line)
	baseline := readNow(t, l, dir)
	key := filepath.Join(dir, metaTestID)
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	const changed = contentSize / 2
	_, writeErr := f.WriteAt([]byte("y"), int64(strings.Index(line, original)+changed))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	appendTestFile(t, file, exportLine(1, "USER_INPUT", "DONE", "2026-01-01T00:00:01Z", "first append"))
	appended := readNow(t, l, dir)
	if len(appended.Items()) != 2 || appended.Items()[1].Text != "first append" {
		t.Fatal("the first appended record was not visible")
	}
	// Keep growing the same inode, with unchanged head and tail evidence.
	// Advance the elapsed time since the full verification without sleeping.
	cached, ok := l.snapshotPeek(key)
	if ok {
		cached.Primary.SetVerifiedAt(time.Now().Add(-agytranscript.AppendVerifyInterval))
	}
	if !ok {
		t.Fatal("expected the growing transcript in the snapshot cache")
	}
	appendTestFile(t, file, exportLine(2, "USER_INPUT", "DONE", "2026-01-01T00:00:02Z", "second append"))
	confirmed := readNow(t, l, dir)
	if len(confirmed.Items()) != 3 || confirmed.Items()[0].Text[changed] != 'y' || confirmed.Token() == baseline.Token() {
		t.Fatal("continuous growth past the verification interval did not refresh the overwritten prefix")
	}
}
