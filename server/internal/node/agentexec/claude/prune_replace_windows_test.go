//go:build windows

package claude

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/transcript"
)

func onPruneBusyPause(t *testing.T, f func()) *int {
	t.Helper()
	old := pausePruneReplaceBusy
	pauses := 0
	pausePruneReplaceBusy = func(int) {
		pauses++
		f()
	}
	t.Cleanup(func() { pausePruneReplaceBusy = old })
	return &pauses
}

// openDeleteSharedReader mirrors internal/transcript/inode_windows.go:openTranscriptHandle.
func openDeleteSharedReader(t *testing.T, path string) *os.File {
	t.Helper()
	name, err := longTranscriptPath(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func assertNoPruneTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".prune-") {
			t.Fatalf("leftover temp file in %s: %s", dir, e.Name())
		}
	}
}

func TestPruneWindowsConcurrentDeleteSharedReader(t *testing.T) {
	longDir := t.TempDir()
	for len(longDir) < 280 {
		longDir = filepath.Join(longDir, strings.Repeat("d", 40))
	}
	if err := os.MkdirAll(longDir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, pathCase := range []struct {
		name string
		dir  string
	}{
		{"short", t.TempDir()},
		{"long", longDir},
	} {
		for _, test := range []struct {
			name  string
			tail  []string
			prune func(string) (bool, bool, error)
		}{
			{"refusal", refusalTurnLines("two"), PruneClaudeRefusalFile},
			{"overflow", overflowTurnLines("two", "two", overflowFixtureText, false), PruneClaudeContextOverflowFile},
		} {
			t.Run(pathCase.name+"/"+test.name, func(t *testing.T) {
				clean := cleanTurn("one")
				original := strings.Join(append(append([]string{}, clean...), test.tail...), "\n") + "\n"
				path := filepath.Join(pathCase.dir, test.name+"-"+pruneRuleID+".jsonl")
				if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
					t.Fatal(err)
				}
				_, before, err := transcript.NewFile(path).RefreshSpan()
				if err != nil {
					t.Fatal(err)
				}
				reader := openDeleteSharedReader(t, path)
				pauses := onPruneBusyPause(t, func() {})

				pruned, hasClean, err := test.prune(path)
				if err != nil || !pruned || !hasClean {
					t.Fatalf("prune with open delete-sharing reader = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
				}
				if *pauses != 0 {
					t.Fatalf("replace paused %d times for a delete-sharing transcript reader", *pauses)
				}
				_, after, err := transcript.NewFile(path).RefreshSpan()
				if err != nil {
					t.Fatal(err)
				}
				if after.History == before.History {
					t.Errorf("reopened transcript kept history %q", before.History)
				}
				if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
					t.Errorf("pruned file = %q, want clean turn only", got)
				}
				oldBytes, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				if string(oldBytes) != original {
					t.Errorf("open reader lost original bytes")
				}
				assertNoPruneTemps(t, pathCase.dir)
			})
		}
	}
}

func TestPruneWindowsRetriesTransientNonSharedReader(t *testing.T) {
	clean := cleanTurn("one")
	path := writePruneFile(t, append(clean, refusalTurnLines("two")...))
	_, before, err := transcript.NewFile(path).RefreshSpan()
	if err != nil {
		t.Fatal(err)
	}
	// os.Open on Windows does not share FILE_SHARE_DELETE.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = f.Close() })
	t.Cleanup(release)

	pauses := onPruneBusyPause(t, release)
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("prune with transient reader = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if *pauses == 0 {
		t.Fatal("expected replace to retry against non-delete-sharing reader")
	}
	_, after, err := transcript.NewFile(path).RefreshSpan()
	if err != nil {
		t.Fatal(err)
	}
	if after.History == before.History {
		t.Errorf("reopened transcript kept history %q", before.History)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Errorf("pruned file = %q, want clean turn only", got)
	}
	assertNoPruneTemps(t, filepath.Dir(path))
}

func TestPruneWindowsGivesUpOnPersistentNonSharedReader(t *testing.T) {
	clean := cleanTurn("one")
	path := writePruneFile(t, append(clean, refusalTurnLines("two")...))
	original := readPruneFile(t, path)

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	pauses := onPruneBusyPause(t, func() {})
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err == nil || !isPruneReplaceBusy(err) || pruned || !hasClean {
		t.Fatalf("prune with persistent reader = (%v, %v, %v), want (false, true, busy error)", pruned, hasClean, err)
	}
	if *pauses != pruneReplaceTries-1 {
		t.Fatalf("pauses = %d, want %d", *pauses, pruneReplaceTries-1)
	}
	_ = f.Close()
	if got := readPruneFile(t, path); got != original {
		t.Errorf("original transcript changed after failed prune")
	}
	assertNoPruneTemps(t, filepath.Dir(path))
}

func TestReplaceTranscriptFileWithFallback(t *testing.T) {
	t.Run("falls_back_to_os_rename_when_posix_unsupported", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src.tmp")
		dst := filepath.Join(dir, "dst.jsonl")
		if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := replaceTranscriptFileWith(src, dst, func(from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: windows.ERROR_NOT_SUPPORTED}
		})
		if err != nil {
			t.Fatalf("replaceTranscriptFileWith fallback: %v", err)
		}
		if got := readPruneFile(t, dst); got != "new" {
			t.Fatalf("dst = %q, want %q", got, "new")
		}
	})

	t.Run("preserves_busy_error_without_fallback", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src.tmp")
		dst := filepath.Join(dir, "dst.jsonl")
		if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := replaceTranscriptFileWith(src, dst, func(from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: windows.ERROR_SHARING_VIOLATION}
		})
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("err = %v, want ERROR_SHARING_VIOLATION", err)
		}
		if got := readPruneFile(t, dst); got != "old" {
			t.Fatalf("dst = %q, want %q", got, "old")
		}
	})
}
