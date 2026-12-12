package profileexport

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRefuseOverlapAndTraversal(t *testing.T) {
	parent := t.TempDir()
	src := source{home: filepath.Join(parent, "home"), kb: filepath.Join(parent, "kb"), extensions: filepath.Join(parent, "extensions"), memory: filepath.Join(parent, "memory")}
	for _, dir := range []string{src.home, src.kb, src.extensions, src.memory} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		alias := dir + "-alias"
		if err := os.Symlink(dir, alias); err != nil {
			t.Fatal(err)
		}
		for _, output := range []string{dir, filepath.Join(dir, "new"), filepath.Join(alias, "new"), parent, parent + "/home/../escape"} {
			if _, err := destination(src, output); err == nil {
				t.Errorf("accepted overlap or traversal: %q", output)
			}
		}
	}
	for _, name := range []string{"..", "/absolute", "../escape", `..\escape`, "kb/../bad", "a//b", "C:/run"} {
		if validPath(name) {
			t.Errorf("accepted unsafe bundle member %q", name)
		}
	}
}

func TestPublishIsAtomic(t *testing.T) {
	for _, format := range []string{"dir", "tar.gz"} {
		t.Run(format, func(t *testing.T) {
			parent := t.TempDir()
			output := filepath.Join(parent, "export")
			failure := errors.New("source failed after first file")
			err := publish(output, format, func(write writeFile) error {
				if err := write("kb/data/note.md", []byte("private")); err != nil {
					return err
				}
				if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("partial output visible")
				}
				return failure
			})
			if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Fatal("staging left behind", err)
			}
		})
	}
}
