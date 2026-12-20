package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestCursorProcVisibilityRequired(t *testing.T) {
	const base = "15 1 0:5 / /proc rw,nosuid - proc proc rw"
	for _, tc := range []struct {
		info     string
		complete bool
	}{
		{base, true}, {base + ",hidepid=0", true}, {base + ",hidepid=off", true},
		{base + ",hidepid=2", false}, {base + ",hidepid=invisible", false},
		{"15 1 0:5 / /proc rw,hidepid=1 - proc proc rw", false},
		{"", false}, {"15 1 0:5 / /proc rw", false},
	} {
		if procListsAll([]byte(tc.info)) != tc.complete {
			t.Errorf("unexpected coverage for %q", tc.info)
		}
	}
}

func TestCursorProcScanRequiresEveryDescriptor(t *testing.T) {
	root := t.TempDir()
	targets := []string{filepath.Join(root, "session.db")}
	probe := func(want bool) {
		t.Helper()
		found, complete := inspectOpenPaths(t.Context(), root, targets, 0)
		if complete != want || len(found) != 0 {
			t.Fatalf("found %v, complete=%v, want %v", found, complete, want)
		}
	}
	probe(false)
	if err := os.Mkdir(filepath.Join(root, strconv.Itoa(os.Getpid())), 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	pid := filepath.Join(root, strconv.Itoa(os.Getpid()+1))
	if err := os.Mkdir(pid, 0700); err != nil {
		t.Fatal(err)
	}
	probe(false)
	fd := filepath.Join(pid, "fd")
	if err := os.Mkdir(fd, 0700); err != nil {
		t.Fatal(err)
	}
	probe(true)
	if err := os.WriteFile(filepath.Join(fd, "1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	probe(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := inspectOpenPaths(ctx, root, targets, 0); ok {
		t.Fatal("cancelled probe returned complete")
	}
	if err := os.Symlink(targets[0]+"-wal", filepath.Join(fd, "2")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	found, ok := inspectOpenPaths(t.Context(), root, targets, 0)
	if ok || found[targets[0]] != os.Getpid()+1 {
		t.Fatalf("partial positive match lost: %v %v", found, ok)
	}
}
