package backup

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestControlledBackupRotationKeepsThreeCompleteSnapshots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"snapshot-01", "snapshot-02", "snapshot-03", "snapshot-04", ".partial-owned", "unrelated"} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			fatal(t, err)
		}
		if name != ".partial-owned" {
			if err := os.WriteFile(filepath.Join(path, manifestPath), []byte("{}"), 0o600); err != nil {
				fatal(t, err)
			}
		}
	}
	if err := RotateControlledBackups(root); err != nil {
		fatal(t, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		fatal(t, err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	want := []string{".partial-owned", "snapshot-02", "snapshot-03", "snapshot-04", "unrelated"}
	if !reflect.DeepEqual(got, want) {
		fatalf(t, "remaining backups: %v, want %v", got, want)
	}
}
