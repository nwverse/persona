package browserhost

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The browser's profile subfolder per private-network policy. Two separate profile directories keep the strict and
// private-allowed browser instances from fighting over Chromium's single-instance profile lock, and keep one policy's
// cookies, sign-ins and caches apart from the other's.
const (
	ProfileStrict         = "strict"
	ProfilePrivateAllowed = "private-allowed"
)

// Profile is a browser profile folder resolved for one private-network policy and whether that folder is ephemeral:
// a per-process temp folder created when no durable user state folder exists.
type Profile struct {
	dir       string
	ephemeral bool
}

// Dir is the profile folder path.
func (p Profile) Dir() string { return p.dir }

// Ephemeral reports whether the folder is a per-process temp folder because no durable user state folder exists.
func (p Profile) Ephemeral() bool { return p.ephemeral }

// PolicySubdir is the profile subfolder name for allowPrivate.
func PolicySubdir(allowPrivate bool) string {
	if allowPrivate {
		return ProfilePrivateAllowed
	}
	return ProfileStrict
}

// EnsureProfile resolves the browser profile folder for one private-network policy under the user's durable state
// folder. Both the named parent and the policy folder must be real directories owned by this user, private (0700),
// and not symlinks. beforeCreate, when non-nil, runs between checking the parent and creating the policy folder (the
// remote URL browser uses it for its one-time legacy profile migration).
func EnsureProfile(baseName string, allowPrivate bool, beforeCreate func(sub, base, dir string) error) (Profile, error) {
	base, ephemeral, err := localpath.PrivateStateDirInfo(baseName)
	if err != nil {
		return Profile{}, err
	}
	// PrivateStateDirInfo already checked base; re-check the parent chain and the policy folder by Lstat so a symlink
	// planted at either level cannot redirect the profile. The ephemeral fallback lives under the system temp folder,
	// whose parent may itself be a symlink (macOS /tmp -> /private/tmp), so only its own folders are checked there.
	if !ephemeral {
		if st, err := os.Lstat(filepath.Dir(base)); err != nil || !st.IsDir() {
			return Profile{}, fmt.Errorf("%s is not a directory", filepath.Dir(base))
		}
	}
	if err := CheckPrivateDir(base); err != nil {
		return Profile{}, err
	}
	sub := PolicySubdir(allowPrivate)
	dir := filepath.Join(base, sub)
	if !ephemeral && beforeCreate != nil {
		if err := beforeCreate(sub, base, dir); err != nil {
			return Profile{}, err
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return Profile{}, err
	}
	if err := CheckPrivateDir(dir); err != nil {
		return Profile{}, err
	}
	return Profile{dir: dir, ephemeral: ephemeral}, nil
}

// CheckPrivateDir refuses a path that is not a real directory owned by this user and readable only by them.
func CheckPrivateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if osproc.PosixFileMode && (st.Mode().Perm()&0o077 != 0 || !osproc.OwnedByMe(st)) {
		return fmt.Errorf("%s is not private to this user (mode %v)", dir, st.Mode().Perm())
	}
	return nil
}
