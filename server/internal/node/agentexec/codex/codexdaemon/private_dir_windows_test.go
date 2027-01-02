package codexdaemon

import (
	"path/filepath"
	"testing"

	"os"

	"github.com/nwverse/persona/server/internal/testhome"
)

func privateTestHome(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(testhome.ShortTempDir(t), "s")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restrictToMe(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
