package historyadapt

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryBackupReuseAndReplacement(t *testing.T) {
	for _, mode := range []string{"first", "recent", "expired", "future", "empty", "corrupt", "truncated", "checksum", "temporary", "symlink", "empty_tar"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			data := filepath.Join(root, "data")
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "plan.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			var prior string
			if mode != "first" {
				at := now.Add(-time.Hour)
				if mode == "expired" {
					at = now.Add(-historyBackupReuseWindow - time.Second)
				}
				if mode == "future" {
					at = now.Add(time.Hour)
				}
				var err error
				prior, err = backupKB(data, at)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(prior)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "empty":
					raw = nil
				case "corrupt":
					raw = []byte("invalid archive")
				case "truncated":
					raw = raw[:len(raw)-5]
				case "checksum":
					raw[len(raw)-8] ^= 0xff
				case "temporary":
					if err := os.Rename(prior, prior+".tmp"); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Rename(prior, prior+".saved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(prior+".saved", prior); err != nil {
						t.Fatal(err)
					}
				case "empty_tar":
					f, err := os.Create(prior)
					if err != nil {
						t.Fatal(err)
					}
					gz := gzip.NewWriter(f)
					if err := tar.NewWriter(gz).Close(); err != nil {
						t.Fatal(err)
					}
					if err := gz.Close(); err != nil {
						t.Fatal(err)
					}
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "empty" || mode == "corrupt" || mode == "truncated" || mode == "checksum" {
					if err := os.WriteFile(prior, raw, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if mode == "recent" {
				// Reuse must work without touching the live data tree.
				if err := os.Rename(data, data+".offline"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ensureKBBackup(data, now)
			if err != nil {
				t.Fatal(err)
			}
			if (got == prior) != (mode == "recent") {
				t.Fatalf("reused=%v for %s", got == prior, mode)
			}
			if !validKBBackup(got, "data") {
				t.Fatal("replacement is not a valid backup")
			}
		})
	}
}

func TestHistoryBackupReuseStillPrunes(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "plan.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	prior, err := backupKB(data, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kb-20200101000000.tar.gz", "kb-20200101000001.tar.gz", "kb-20200101000002.tar.gz", ".kb-pending.tar.gz.tmp"} {
		if err := os.WriteFile(filepath.Join(historyBackupDir(data), name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ensureKBBackup(data, now.Add(time.Minute))
	if err != nil || got != prior {
		t.Fatalf("backup=%s err=%v", got, err)
	}
	entries, err := os.ReadDir(historyBackupDir(data))
	if err != nil || len(entries) != historyBackupsKept+1 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}
