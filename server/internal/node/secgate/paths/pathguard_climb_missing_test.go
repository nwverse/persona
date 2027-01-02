package paths

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
)

// climbOutOfMissing is target spelled with a climb out of a folder that is not there: dir/missing/../base. While
// dir/missing is not there nothing can follow it; once it is (a folder, or a link to anywhere), it leads on from there.
func climbOutOfMissing(dir, base string) string {
	sep := string(filepath.Separator)
	return filepath.Join(dir, "missing") + sep + ".." + sep + base
}

// A link that climbs (..) out of a folder that is not there is refused as off limits, not reported missing: where it
// leads depends on what that folder becomes, and callers that let a missing path through checked the empty path that
// came back (#23852).
func TestRealPathRefusesALinkClimbingOutOfAMissingFolder(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(climbOutOfMissing(home, ".ssh"), filepath.Join(home, "notes")); err != nil {
		t.Skip("symlinks:", err)
	}
	n := testGuard(home)
	for _, path := range []string{
		filepath.Join(home, "notes"),
		filepath.Join(home, "notes", "config"),
		climbOutOfMissing(home, ".ssh"), // the same climb asked for directly
	} {
		got, err := n.RealPath(path)
		if got != "" || !errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("realPath(%s) = %q, %v; want no path and an off-limits error that is not fs.ErrNotExist", path, got, err)
		}
	}
	// A missing path that does not climb is still reported missing, with the rest joined on.
	missing := filepath.Join(home, "missing", "config")
	if got, err := n.RealPath(missing); got != missing || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("realPath(%s) = %q, %v; want the path itself and fs.ErrNotExist", missing, got, err)
	}
}
