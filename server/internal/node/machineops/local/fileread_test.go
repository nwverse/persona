package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

// A text file bigger than a page comes in pages that end at a line's end; `next` is where the next one starts.
func TestReadFilePages(t *testing.T) {
	dir := t.TempDir()
	host := testFileReadHost{home: dir}
	line := strings.Repeat("x", 99) + "\n" // 100 bytes
	big := strings.Repeat(line, MaxFileBytes/100+50)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}

	var got strings.Builder
	offset, pages := int64(0), 0
	for {
		fc, err := ReadFile(host, nil, "~/big.txt", "", offset, false)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if fc.Offset != offset || fc.Size != int64(len(big)) {
			t.Fatalf("page %d: offset %d size %d", pages, fc.Offset, fc.Size)
		}
		if fc.Next != 0 && !strings.HasSuffix(fc.Text, "\n") {
			t.Fatalf("page %d ends mid-line: …%q", pages, fc.Text[len(fc.Text)-10:])
		}
		got.WriteString(fc.Text)
		if fc.Next == 0 {
			if fc.Truncated {
				t.Fatal("the last page says truncated")
			}
			break
		}
		if !fc.Truncated || fc.Next <= offset {
			t.Fatalf("page %d: next %d after %d, truncated %v", pages, fc.Next, offset, fc.Truncated)
		}
		offset = fc.Next
	}
	if pages != 2 || got.String() != big {
		t.Fatalf("%d pages, %d of %d bytes back", pages, got.Len(), len(big))
	}
	if _, err := ReadFile(host, nil, "~/big.txt", "", int64(len(big))+1, false); err == nil {
		t.Fatal("an offset past the end should fail")
	}
	// Binary files are not paged: past offset 0 they are refused.
	if err := os.WriteFile(filepath.Join(dir, "b.bin"), []byte{0xff, 0xfe, 0x00, 0x01}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(host, nil, "~/b.bin", "", 2, false); err == nil {
		t.Fatal("a binary file read from an offset should fail")
	}
	if got := machinefile.TrimTrailingPartialRune([]byte("汉")[:2]); len(got) != 0 {
		t.Fatalf("partial rune kept: %v", got)
	}
}

// A save of the same size stamped with the opened version's mtime (a coarse clock) still gets a new revision.
func TestPastRevisionOnACoarseClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.sh")
	if err := os.WriteFile(path, []byte("echo 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("echo 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Time{}, old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.Stat(path); fileRevision(now) != fileRevision(old) {
		t.Fatal("setup: the two versions should share a revision")
	}
	PastRevision(path, old)
	now, _ := os.Stat(path)
	if fileRevision(now) == fileRevision(old) || !now.ModTime().After(old.ModTime()) {
		t.Fatalf("revision %s, mtime %v: want past %s", fileRevision(now), now.ModTime(), fileRevision(old))
	}
	if b, _ := os.ReadFile(path); string(b) != "echo 2\n" {
		t.Fatalf("content %q", b)
	}
}

func TestListDirsSkipsHiddenFilesAndMarksGitRepos(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{
		filepath.Join(home, "zeta"),
		filepath.Join(home, "Alpha", ".git"),
		filepath.Join(home, ".hidden"),
		filepath.Join(home, "Mobile Documents"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "plain.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	listed, err := ListDirs(home, "", nil)
	if err != nil {
		t.Fatalf("ListDirs: %v", err)
	}
	if listed.Path != home || len(listed.Entries) != 2 {
		t.Fatalf("listed = %+v", listed)
	}
	if listed.Entries[0].Name != "Alpha" || !listed.Entries[0].IsGit {
		t.Fatalf("entries[0] = %+v, want git dir Alpha", listed.Entries[0])
	}
	if listed.Entries[1].Name != "zeta" || listed.Entries[1].IsGit {
		t.Fatalf("entries[1] = %+v, want non-git dir zeta", listed.Entries[1])
	}
}

func TestStatPathsBoundedTimeoutAndCap(t *testing.T) {
	type statRes struct {
		path string
		kind string
	}
	hang := make(chan struct{})
	defer close(hang)

	start := time.Now()
	got := StatPathsBounded(
		[]string{"~/stuck", "~/ok"},
		80*time.Millisecond,
		func(p string) statRes { return statRes{path: p, kind: "missing"} },
		func(p string) statRes {
			if p == "~/stuck" {
				<-hang
			}
			return statRes{path: p, kind: "file"}
		},
	)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("took %s", took)
	}
	if len(got) != 2 || got[0].kind != "missing" || got[0].path != "~/stuck" || got[1].kind != "file" {
		t.Fatalf("got = %+v", got)
	}

	many := make([]string, MaxStatPaths+5)
	for i := range many {
		many[i] = "~/a"
	}
	capped := StatPathsBounded(
		many,
		time.Second,
		func(p string) statRes { return statRes{path: p, kind: "missing"} },
		func(p string) statRes { return statRes{path: p, kind: "file"} },
	)
	if len(capped) != MaxStatPaths {
		t.Fatalf("len = %d, want %d", len(capped), MaxStatPaths)
	}
}
