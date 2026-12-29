package local

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func zipEntryMap(t *testing.T, path string) map[string]string {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	out := map[string]string{}
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		kind := "file:"
		if f.Mode()&os.ModeSymlink != 0 {
			kind = "link:"
		} else if f.FileInfo().IsDir() {
			kind = "dir"
			b = nil
		}
		out[f.Name] = kind + string(b)
	}
	return out
}

func TestZipInsideSourceDirSkipsSelfAndTempAndUnreadableFiles(t *testing.T) {
	host, home := newTestCopyHost(t)
	eng := NewZipEngine(host)
	makeCopyTestFile(t, filepath.Join(home, "work", "a.txt"), "alpha")
	makeCopyTestFile(t, filepath.Join(home, "work", "sub", "b.txt"), "beta")

	// 1. Zipping ~/work directly into ~/work must not include Archive.zip or .persona-zip-* temp files.
	out, err := eng.ZipPaths(context.Background(), []string{"~/work"}, "", "~/work", "Archive.zip", testProgress{})
	if err != nil {
		t.Fatalf("zip into self: %v", err)
	}
	zipPath := filepath.Join(home, "work", out.Name)
	names := zipEntryMap(t, zipPath)
	for k := range names {
		if strings.Contains(k, "Archive.zip") || strings.Contains(k, ".persona-zip-") {
			t.Fatalf("archive included its own output or temp file %q (entries=%v)", k, names)
		}
	}
	if names["work/a.txt"] != "file:alpha" || names["work/sub/b.txt"] != "file:beta" {
		t.Fatalf("missing expected files in archive: %v", names)
	}
	assertNoZipTemps := func(dir string) {
		t.Helper()
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".persona-zip-") {
				t.Fatalf("leftover temp zip file %q in %s", e.Name(), dir)
			}
		}
	}
	assertNoZipTemps(filepath.Join(home, "work"))

	// 2. Zipping ~/work into a subdirectory ~/work/sub must also skip Nested.zip and its temp file
	// even when a.txt is already compressed and flushed into the temp file before WalkDir reaches sub/.
	makeCopyTestFile(t, filepath.Join(home, "work", "00-payload.bin"), strings.Repeat("0123456789abcdef", 4096))
	out2, err := eng.ZipPaths(context.Background(), []string{"~/work"}, "", "~/work/sub", "Nested.zip", testProgress{})
	if err != nil {
		t.Fatalf("zip into nested subdir: %v", err)
	}
	nestedZip := filepath.Join(home, "work", "sub", out2.Name)
	names2 := zipEntryMap(t, nestedZip)
	for k := range names2 {
		if strings.Contains(k, "Nested.zip") || strings.Contains(k, ".persona-zip-") {
			t.Fatalf("nested archive included its own output or temp file %q (entries=%v)", k, names2)
		}
	}
	assertNoZipTemps(filepath.Join(home, "work", "sub"))

	// 3. An unreadable regular file must not leave an empty stub entry in the archive and must
	// reconcile OperationRegistry progress totals to the actual written files and bytes.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		secretPath := filepath.Join(home, "work2", "unreadable.txt")
		makeCopyTestFile(t, secretPath, "hidden")
		makeCopyTestFile(t, filepath.Join(home, "work2", "ok.txt"), "ok")
		if err := os.Chmod(secretPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(secretPath, 0o600) })
		var reg OperationRegistry
		rep, err := reg.Start("op-zip-unreadable", "zip")
		if err != nil {
			t.Fatal(err)
		}
		out3, err := eng.ZipPaths(context.Background(), []string{"~/work2"}, "", "~/work2", "Out.zip", testProgress{rep: rep})
		rep.Finish(err)
		if err != nil {
			t.Fatalf("zip with unreadable file: %v", err)
		}
		names3 := zipEntryMap(t, filepath.Join(home, "work2", out3.Name))
		if _, exists := names3["work2/unreadable.txt"]; exists {
			t.Fatalf("unreadable file left bogus entry in zip: %v", names3)
		}
		if names3["work2/ok.txt"] != "file:ok" {
			t.Fatalf("missing ok.txt in zip: %v", names3)
		}
		if out3.Files != 2 {
			t.Fatalf("out3.Files = %d, want 2 (work2/ + ok.txt)", out3.Files)
		}
		op, ok := reg.Get("op-zip-unreadable")
		if !ok || op.FilesDone != 2 || op.FilesTotal != 2 || op.BytesDone != 2 || op.BytesTotal != 2 {
			t.Fatalf("reconciled progress = %+v (ok=%v), want FilesDone=FilesTotal=2 BytesDone=BytesTotal=2", op, ok)
		}
		assertNoZipTemps(filepath.Join(home, "work2"))
	}

	// 4. Download zip (dir == "") whose temp base lies inside a zipped source directory must skip
	// its own persona-zips/z-* directory, and a cancelled download zip must remove its z-* dir.
	tempRoot := filepath.Join(home, "tmpbox")
	makeCopyTestFile(t, filepath.Join(tempRoot, "keep.txt"), "kept")
	host.zipTemp = filepath.Join(tempRoot, "persona-zips")
	out4, err := eng.ZipPaths(context.Background(), []string{"~/tmpbox"}, "", "", "Download.zip", testProgress{})
	if err != nil {
		t.Fatalf("download zip inside TMPDIR source: %v", err)
	}
	dlPath := out4.Path
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(dlPath)) })
	names4 := zipEntryMap(t, dlPath)
	for k := range names4 {
		if strings.Contains(k, "Download.zip") || strings.Contains(k, ".persona-zip-") || strings.Contains(k, filepath.Base(filepath.Dir(dlPath))) {
			t.Fatalf("download archive included its own temp dir or archive %q (entries=%v)", k, names4)
		}
	}
	if names4["tmpbox/keep.txt"] != "file:kept" {
		t.Fatalf("download archive missing keep.txt: %v", names4)
	}
	// Cancelled download zip mid-write (after z-* temp directory is created) must remove its z-* dir.
	makeCopyTestFile(t, filepath.Join(tempRoot, "big.txt"), strings.Repeat("x", 64*1024))
	prevEntries, _ := os.ReadDir(host.zipTemp)
	cancelCtx, cancel := context.WithCancel(context.Background())
	if _, err := eng.ZipPaths(cancelCtx, []string{"~/tmpbox"}, "", "", "Cancelled.zip", testProgress{afterWrite: cancel}); err == nil {
		t.Fatal("expected cancelled download zip to fail")
	}
	afterEntries, _ := os.ReadDir(host.zipTemp)
	if len(afterEntries) != len(prevEntries) {
		t.Fatalf("cancelled download zip leaked z-* dir: before=%d after=%d", len(prevEntries), len(afterEntries))
	}
}
