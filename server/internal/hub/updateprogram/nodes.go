package updateprogram

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/update"
)

// NodeBuildName matches a personad build for one platform as bin/nodes holds it. Windows keeps .exe: dropping it
// would leave the downloaded program outside both manager lookup and update retention.
var NodeBuildName = lazyre.New(`^(?:personad|` + regexp.QuoteMeta(compat.DaemonBinary) + `)-[a-z0-9]+-[a-z0-9]+(?:\.exe)?$`)

// SetAsideOldNodes renames the personad builds in dir that would pass for the hub's own version and no longer are. The
// manager takes a personad there with no version file beside it for a build of the hub's version
// (internal/devices/packages.go), which stops being true once the hub updates itself without its nodes: Redeploy would
// put the old build back on every computer (#1825). Set aside as <name>.prev, the manager fetches the hub's own build
// from the release instead. A build with a version file says what it is and stays; the directory is never created. It
// returns the names it moved.
func SetAsideOldNodes(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var moved []string
	var first error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !NodeBuildName.MatchString(name) {
			continue
		}
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path + ".version"); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			first = errors.Join(first, err)
			continue
		}
		if owned, err := ownedNodeBuild(path); err != nil || !owned {
			first = errors.Join(first, err)
			continue
		}
		if err := os.Rename(path, path+".prev"); err != nil {
			first = errors.Join(first, err)
			continue
		}
		moved = append(moved, name)
	}
	return moved, first
}

// ownedNodeBuild says whether the file at path, named as NodeBuildName has it, is a build Persona put there: under the
// daemon's old name, only a personad build of that platform is.
func ownedNodeBuild(path string) (bool, error) {
	tail, legacy := strings.CutPrefix(filepath.Base(path), compat.DaemonBinary+"-")
	if !legacy {
		return true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	return update.AliasMatchesPackage(f, "personad-"+tail), nil
}

// unlabelPublishedNodes takes the version files off the personad builds in dir that an earlier update published, those
// of the version in the package index, unless that is version. The index is about to name version, and the manager
// would then take a build it leaves out for one the owner pinned by hand (internal/devices/packages.go, #52680).
// SetAsideOldNodes moves the ones that are not replaced; builds labelled with another version stay the owner's, and so
// does whatever an update cannot have written or this cannot read: none of it keeps the packages from going in.
func unlabelPublishedNodes(dir, version string) error {
	var index struct {
		Version string `json:"version"`
	}
	if _, err := update.Load(filepath.Join(dir, update.PackageIndex), &index); err != nil || index.Version == "" || index.Version == version {
		return nil // an index that cannot be read names no version to the manager either, and the publication replaces it
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !NodeBuildName.MatchString(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		marker := path + ".version"
		if info, err := os.Lstat(marker); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if owned, err := ownedNodeBuild(path); err != nil || !owned {
			continue
		}
		if label, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(label)) != index.Version {
			continue
		}
		if err := os.Remove(marker); err != nil {
			return err
		}
	}
	return nil
}

// LabelUnstagedNodes preserves omitted backup platforms without advertising them
// as the restored Hub's version. Existing explicit version identities stay intact.
func LabelUnstagedNodes(dir, staged, from string) error {
	stagedEntries, err := os.ReadDir(staged)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, e := range stagedEntries {
		if e.Type().IsRegular() && NodeBuildName.MatchString(e.Name()) {
			present[e.Name()] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !NodeBuildName.MatchString(e.Name()) || present[e.Name()] {
			continue
		}
		marker := filepath.Join(dir, e.Name()+".version")
		if info, err := os.Lstat(marker); err == nil {
			if !info.Mode().IsRegular() {
				return errors.New("retained Node package has an invalid version marker")
			}
			version, err := os.ReadFile(marker)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(version)) == "" {
				return errors.New("retained Node package has an empty version marker")
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := writeRetainedNodeVersion(marker, from); err != nil {
			return err
		}
	}
	return nil
}

func writeRetainedNodeVersion(marker, version string) error {
	f, err := os.CreateTemp(filepath.Dir(marker), ".retained-node-version-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.WriteString(version + "\n"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Link atomically only when the destination is still absent.
	if err := os.Link(f.Name(), marker); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	return syncRetainedDirForOS(runtime.GOOS, filepath.Dir(marker), syncRetainedDir)
}

func syncRetainedDirForOS(goos, dir string, syncFn func(string) error) error {
	// Windows cannot FlushFileBuffers on a directory handle opened with os.Open.
	if goos == "windows" {
		return nil
	}
	return syncFn(dir)
}

func syncRetainedDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
