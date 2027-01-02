package kb

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSearchWatchSymlinkedRootAndAncestor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronous directory watch is Linux-only")
	}
	for _, mode := range []string{"symlinked_root", "symlinked_ancestor", "chained_symlinks"} {
		t.Run(mode, func(t *testing.T) {
			realBase := t.TempDir()
			realData := filepath.Join(realBase, "real-data")
			if err := os.MkdirAll(realData, 0o700); err != nil {
				t.Fatal(err)
			}
			var storeDir string
			switch mode {
			case "symlinked_root":
				storeDir = filepath.Join(t.TempDir(), "data-link")
				if err := os.Symlink(realData, storeDir); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
			case "symlinked_ancestor":
				ancestorLink := filepath.Join(t.TempDir(), "home-link")
				if err := os.Symlink(realBase, ancestorLink); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
				storeDir = filepath.Join(ancestorLink, "real-data")
			case "chained_symlinks":
				homeLink := filepath.Join(t.TempDir(), "home-link")
				if err := os.Symlink(realBase, homeLink); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
				personaLink := filepath.Join(realBase, "persona-link")
				if err := os.Symlink(realData, personaLink); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
				storeDir = filepath.Join(homeLink, "persona-link")
			}

			st, err := NewStore(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: st}
			now := time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC)
			e.SetClock(func() time.Time { return now })
			tierWrite(t, storeDir, "docs/alpha.json", `{"id":"alpha","title":"obsidianlantern","content":"initial body","modified_at":"2026-03-10T00:00:00Z"}`)
			tierWrite(t, storeDir, "projects/p1/summary.md", "obsidianlantern summary\n")
			// ageFiles uses filepath.WalkDir, which does not traverse a root symlink, so age the resolved target.
			if err := ageFiles(realData, 2*time.Hour); err != nil {
				t.Fatal(err)
			}

			updateIndex(t, e)
			v := e.Store.search.directory.Load()
			if v == nil {
				t.Fatal("expected searchDirectory to be published for symlinked Store.Dir")
			}

			// Clean query uses the verified directory without walking.
			dirReads := e.find.dirReads.Load()
			got := stage1SearchCoverage(e, "obsidianlantern", nil)
			if got.total != 2 {
				t.Fatalf("expected 2 hits, got %+v", got)
			}
			if e.find.dirReads.Load() != dirReads {
				t.Fatalf("expected verified directory reuse without walk, dirReads %d -> %d", dirReads, e.find.dirReads.Load())
			}

			// External edit inside the resolved target is observed through the inotify watch.
			writeOld(t, e, "docs/beta.json", `{"id":"beta","title":"velvetbeacon","content":"fresh edit","modified_at":"2026-03-11T00:00:00Z"}`, 2*time.Hour)
			dirReads = e.find.dirReads.Load()
			got = stage1SearchCoverage(e, "velvetbeacon", nil)
			if got.total != 1 || !strings.Contains(got.text, "docs/beta.json") {
				t.Fatalf("missed external edit through symlinked root: %+v", got)
			}
			if e.find.dirReads.Load() != dirReads {
				t.Fatalf("dirty file through symlinked root triggered walk: dirReads %d -> %d", dirReads, e.find.dirReads.Load())
			}
		})
	}
}

func TestSearchWatchInvalidatesOnSymlinkRetargetAndReplacement(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronous directory watch is Linux-only")
	}
	for _, mode := range []string{"retarget_root_symlink", "retarget_ancestor_symlink", "replace_root_dir"} {
		t.Run(mode, func(t *testing.T) {
			parent := t.TempDir()
			rootA := filepath.Join(parent, "root-a")
			rootB := filepath.Join(parent, "root-b")
			if err := os.MkdirAll(rootA, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(rootB, 0o700); err != nil {
				t.Fatal(err)
			}

			var storeDir string
			var retarget func()
			switch mode {
			case "retarget_root_symlink":
				link := filepath.Join(parent, "data-link")
				if err := os.Symlink(rootA, link); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
				storeDir = link
				retarget = func() {
					tmp := filepath.Join(parent, "data-link.tmp")
					if err := os.Symlink(rootB, tmp); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(tmp, link); err != nil {
						t.Fatal(err)
					}
				}
			case "retarget_ancestor_symlink":
				subA := filepath.Join(rootA, "data")
				subB := filepath.Join(rootB, "data")
				if err := os.MkdirAll(subA, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(subB, 0o700); err != nil {
					t.Fatal(err)
				}
				anc := filepath.Join(parent, "anc-link")
				if err := os.Symlink(rootA, anc); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
				storeDir = filepath.Join(anc, "data")
				rootA, rootB = subA, subB
				retarget = func() {
					tmp := filepath.Join(parent, "anc-link.tmp")
					if err := os.Symlink(rootB[:len(rootB)-len("/data")], tmp); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(tmp, anc); err != nil {
						t.Fatal(err)
					}
				}
			case "replace_root_dir":
				storeDir = rootA
				retarget = func() {
					moved := filepath.Join(parent, "root-a-moved")
					if err := os.Rename(rootA, moved); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(rootB, rootA); err != nil {
						t.Fatal(err)
					}
				}
			}

			st, err := NewStore(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: st}
			now := time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC)
			e.SetClock(func() time.Time { return now })
			tierWrite(t, rootA, "docs/one.json", `{"id":"one","title":"oldrootmarker","content":"root a","modified_at":"2026-03-10T00:00:00Z"}`)
			if err := ageFiles(rootA, 2*time.Hour); err != nil {
				t.Fatal(err)
			}
			updateIndex(t, e)
			v := e.Store.search.directory.Load()
			if v == nil {
				t.Fatal("expected searchDirectory before retarget")
			}
			snap := v.snap

			// Copy .search from rootA to rootB with identical manifest mtime/size, then put a different doc in rootB.
			// Even if manifest stat collides or matches, verifiedDirectory must reject rootB because root inode changed.
			tierWrite(t, rootB, "docs/two.json", `{"id":"two","title":"newrootmarker","content":"root b","modified_at":"2026-03-11T00:00:00Z"}`)
			if err := ageFiles(rootB, 2*time.Hour); err != nil {
				t.Fatal(err)
			}
			srcSearch := filepath.Join(rootA, SearchIndexDir)
			dstSearch := filepath.Join(rootB, SearchIndexDir)
			if err := os.MkdirAll(dstSearch, 0o700); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(srcSearch)
			if err != nil {
				t.Fatal(err)
			}
			for _, ent := range entries {
				raw, err := os.ReadFile(filepath.Join(srcSearch, ent.Name()))
				if err != nil {
					t.Fatal(err)
				}
				dst := filepath.Join(dstSearch, ent.Name())
				if err := os.WriteFile(dst, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if fi, err := os.Stat(filepath.Join(srcSearch, ent.Name())); err == nil {
					_ = os.Chtimes(dst, fi.ModTime(), fi.ModTime())
				}
			}

			retarget()

			if gotV, _, _ := e.Store.verifiedDirectory(snap); gotV != nil {
				t.Fatal("verifiedDirectory returned stale snapshot after root retarget/replacement")
			}
			v.mu.Lock()
			closed := v.watch.file == nil
			v.mu.Unlock()
			if !closed {
				t.Fatal("expected invalidated watch descriptor to be closed after root retarget")
			}
			// Foreground search falls back cleanly to walking the new root and finds only the new root's file.
			if got := stage1SearchCoverage(e, "newrootmarker", nil); got.total != 1 || !strings.Contains(got.text, "docs/two.json") {
				t.Fatalf("search after retarget missed new root file: %+v", got)
			}
			if got := stage1SearchCoverage(e, "oldrootmarker", nil); got.total != 0 {
				t.Fatalf("search after retarget returned stale old root hit: %+v", got)
			}
		})
	}
}

func TestSearchWatchRejectsInternalSymlinksEvenUnderSymlinkedRoot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronous directory watch is Linux-only")
	}
	for _, kind := range []string{"symlink_file", "symlink_dir", "dangling_symlink"} {
		t.Run(kind, func(t *testing.T) {
			realData := filepath.Join(t.TempDir(), "real-data")
			if err := os.MkdirAll(filepath.Join(realData, "docs"), 0o700); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			outsideFile := filepath.Join(outside, "ext.json")
			if err := os.WriteFile(outsideFile, []byte(`{"id":"ext","title":"external","content":"body"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink_file":
				if err := os.Symlink(outsideFile, filepath.Join(realData, "docs", "linked.json")); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
			case "symlink_dir":
				if err := os.Symlink(outside, filepath.Join(realData, "docs", "linked-sub")); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
			case "dangling_symlink":
				if err := os.Symlink(filepath.Join(outside, "missing.json"), filepath.Join(realData, "docs", "dangling.json")); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
			}
			rootLink := filepath.Join(t.TempDir(), "data-link")
			if err := os.Symlink(realData, rootLink); err != nil {
				t.Skip("symlinks unavailable:", err)
			}
			st, err := NewStore(rootLink)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Store: st}
			if kind != "dangling_symlink" {
				if err := ageFiles(realData, 2*time.Hour); err != nil {
					t.Fatal(err)
				}
			}
			updateIndex(t, e)
			if e.Store.search.directory.Load() != nil {
				t.Fatalf("expected searchDirectory to stay nil when archive contains internal %s", kind)
			}
		})
	}
}

func TestSearchWatchSymlinkedRootSkipsSymlinkedLogShard(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronous directory watch is Linux-only")
	}
	realData := filepath.Join(t.TempDir(), "real-data")
	logsDir := filepath.Join(realData, KindProject, "atlas", projectLogArchiveDir)
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tierWrite(t, realData, "projects/atlas/logs/01.md", "regularshardtoken\n")
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("symlinkedshardsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(logsDir, "02.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	rootLink := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realData, rootLink); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := ageFiles(realData, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	st, err := NewStore(rootLink)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	updateIndex(t, e)
	if e.Store.search.directory.Load() == nil {
		t.Fatal("expected searchDirectory to stay enabled when only a project log shard is a skipped symlink")
	}
	if got := stage1SearchCoverage(e, "regularshardtoken", nil); got.total != 1 {
		t.Fatalf("expected regular shard hit, got %+v", got)
	}
	if got := stage1SearchCoverage(e, "symlinkedshardsecret", nil); got.total != 0 {
		t.Fatalf("symlinked log shard leaked into search results: %+v", got)
	}
}

func TestSearchWatchMemoryBudgetBound(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("synchronous directory watch is Linux-only")
	}
	dir := t.TempDir()
	w := newSearchWatch(dir)
	if w == nil {
		t.Skip("filesystem does not support searchWatch")
	}
	defer w.close()

	// Pre-fill bytes just below the cap so the boundary is tested without creating hundreds of thousands of inodes.
	w.bytes = searchWatchMaxBytes - (searchWatchEntryOverhead + len("docs"))
	sub1 := filepath.Join(dir, "docs")
	sub2 := filepath.Join(dir, "chats")
	if err := os.MkdirAll(sub1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub2, 0o700); err != nil {
		t.Fatal(err)
	}
	if !w.add(sub1, "docs") {
		t.Fatal("expected watch.add exactly at searchWatchMaxBytes to succeed")
	}
	if w.add(sub2, "chats") {
		t.Fatal("expected watch.add past searchWatchMaxBytes to fail closed")
	}
}

func BenchmarkVerifiedDirectorySymlinkedRoot(b *testing.B) {
	if runtime.GOOS != "linux" {
		b.Skip("synchronous directory watch is Linux-only")
	}
	realData := filepath.Join(b.TempDir(), "real-data")
	if err := os.MkdirAll(realData, 0o700); err != nil {
		b.Fatal(err)
	}
	link := filepath.Join(b.TempDir(), "data-link")
	if err := os.Symlink(realData, link); err != nil {
		b.Skip("symlinks unavailable:", err)
	}
	st, err := NewStore(link)
	if err != nil {
		b.Fatal(err)
	}
	e := &Engine{Store: st}
	tierWrite(b, link, "docs/alpha.json", `{"id":"alpha","title":"obsidianlantern","content":"bench body","modified_at":"2026-03-10T00:00:00Z"}`)
	if err := ageFiles(realData, 2*time.Hour); err != nil {
		b.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(b.Context()); err != nil {
		b.Fatal(err)
	}
	snap := e.Store.search.current()
	if v, _, _ := e.Store.verifiedDirectory(snap); v == nil {
		b.Fatal("verifiedDirectory returned nil for symlinked root")
	}
	b.ReportAllocs()
	for b.Loop() {
		if v, _, _ := e.Store.verifiedDirectory(snap); v == nil {
			b.Fatal("verifiedDirectory unexpectedly returned nil")
		}
	}
}

func TestSearchWatchBackoffKeepsIndexFresh(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "first", "granite", "notes")
	updateIndex(t, e)
	ix := &e.Store.search
	if ix.directory.Load() == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}
	link := filepath.Join(dir, "internal-link")
	if err := os.Symlink("docs", link); err != nil {
		t.Fatal(err)
	}
	updateIndex(t, e)
	retry := ix.watchRetry
	if ix.directory.Load() != nil || !retry.After(time.Now()) {
		t.Fatal("unsafe walk retained watches or skipped backoff")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	rel := stage1Doc(t, dir, "second", "granite", "ridge")
	updateIndex(t, e)
	if ix.directory.Load() != nil || ix.watchRetry != retry || !ix.current().stamp(rel).ok {
		t.Fatal("cooldown must skip watch setup only")
	}
	if got := stage1SearchCoverage(e, "granite", nil); got.total != 2 {
		t.Fatalf("stat walk missed a document: %+v", got)
	}
	ix.watchRetry = time.Now().Add(-time.Second)
	updateIndex(t, e)
	if ix.directory.Load() == nil {
		t.Fatal("watch did not recover after backoff")
	}
}
