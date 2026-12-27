//go:build linux

package hostproc

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeProc writes root/<pid>/cmdline for each entry (a nil cmdline leaves the file out).
func fakeProc(t *testing.T, procs map[string][]byte) string {
	t.Helper()
	root := t.TempDir()
	for name, cmd := range procs {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if cmd == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), cmd, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func bytesPerRun(runs int, fn func()) float64 {
	fn()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

func TestReadProcArgv(t *testing.T) {
	root := fakeProc(t, map[string][]byte{
		"101":  []byte("claude\x00--resume\x00abc\x00\x00\x00"),
		"102":  []byte("node\x00/usr/lib/codex/bin/codex.js\x00app-server\x00"),
		"103":  {},  // zombie or kernel thread
		"104":  nil, // exited between ReadDir and the read
		"self": []byte("personad\x00"),
	})
	uid := uint32(os.Getuid())
	got := ReadProcArgv(root, uid)
	want := map[int][]string{
		101: {"claude", "--resume", "abc", "", ""},
		102: {"node", "/usr/lib/codex/bin/codex.js", "app-server"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadProcArgv = %v, want %v", got, want)
	}
	if got, complete := ReadProcArgvChecked(root, uid); !complete || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadProcArgvChecked = %v, %v, want %v, true", got, complete, want)
	}
	// Every entry above belongs to the test's user; asked for another user, none is read.
	if got := ReadProcArgv(root, uid+1); len(got) != 0 {
		t.Fatalf("ReadProcArgv for another uid = %v, want none", got)
	}
	if got := ReadProcArgv(filepath.Join(root, "missing"), uid); len(got) != 0 {
		t.Fatalf("ReadProcArgv of a missing root = %v, want none", got)
	}
	if _, complete := ReadProcArgvChecked(filepath.Join(root, "missing"), uid); complete {
		t.Fatal("ReadProcArgvChecked of a missing root claimed a complete process table")
	}
}

// A walk allocates what it returns and little more: 300 processes cost ~1.53 MB with one buffer
// for the walk (budget +3%).
func TestReadProcArgvAllocatesWhatItReturns(t *testing.T) {
	procs := map[string][]byte{}
	for i := range 300 {
		arg := strings.Repeat(fmt.Sprintf("--flag-%d=value ", i), 10+(i%7)*40)
		procs[strconv.Itoa(1000+i)] = []byte("/usr/lib/app/bin/app\x00" + strings.ReplaceAll(strings.TrimSpace(arg), " ", "\x00") + "\x00")
	}
	root := fakeProc(t, procs)
	uid := uint32(os.Getuid())
	if got := len(ReadProcArgv(root, uid)); got != 300 {
		t.Fatalf("read %d processes, want 300", got)
	}
	if per := bytesPerRun(10, func() { ReadProcArgv(root, uid) }); per > readProcArgvBudget {
		t.Errorf("a walk of 300 processes allocates %.0f bytes, want at most %d", per, readProcArgvBudget)
	}
}

const readProcArgvBudget = 1_572_600 // 1,526,777 measured (1,537,762 with -race)

func TestUserProcessesSharesOneWalk(t *testing.T) {
	procSnapshot.Lock()
	procSnapshot.argv, procSnapshot.at = nil, time.Time{}
	procSnapshot.Unlock()
	before := time.Now()
	first := userProcesses()
	if _, ok := first[os.Getpid()]; !ok {
		t.Fatalf("userProcesses does not list the test process %d", os.Getpid())
	}
	if !ProcSnapshotAfter(before) {
		t.Fatal("ProcSnapshotAfter(before) = false right after a walk")
	}
	if ProcSnapshotAfter(time.Now()) {
		t.Fatal("ProcSnapshotAfter(now) = true for an older snapshot")
	}
	if second := userProcesses(); reflect.ValueOf(second).Pointer() != reflect.ValueOf(first).Pointer() {
		t.Fatal("a second call within procSnapshotTTL walked /proc again")
	}
	procSnapshot.Lock()
	procSnapshot.at = time.Now().Add(-procSnapshotTTL)
	procSnapshot.Unlock()
	if ProcSnapshotAfter(before) {
		t.Fatal("ProcSnapshotAfter = true for an expired snapshot")
	}
	if third := userProcesses(); reflect.ValueOf(third).Pointer() == reflect.ValueOf(first).Pointer() {
		t.Fatal("an expired snapshot was reused")
	}
}
