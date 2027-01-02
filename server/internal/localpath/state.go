package localpath

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// PrivateStateDir is <user state>/persona/<name>, the durable per-user state folder for files that must survive
// cache cleanup (for example a browser profile with the user's sign-ins). It is made 0700 and refused when it is a
// symlink, not a directory, or (where the system has owners and modes) another user's or open to group or others.
// Without a user state folder (no HOME) it falls back to a folder of this process's own in the temp folder, made by
// os.MkdirTemp: never a fixed name there, which another local user could create first and so read or swap what the
// node writes. Callers that must surface that fallback use PrivateStateDirInfo.
func PrivateStateDir(name string) (string, error) {
	dir, _, err := PrivateStateDirInfo(name)
	return dir, err
}

// PrivateStateDirInfo is PrivateStateDir and also reports whether the returned directory is ephemeral: true when no
// durable user state folder exists and the directory is a per-process folder in the temp folder, false for the
// durable per-user state folder.
func PrivateStateDirInfo(name string) (dir string, ephemeral bool, err error) {
	base, ok := userStateDir()
	if !ok {
		dir, err := processStateTempDir(name)
		return dir, true, err
	}
	if err := ensurePrivateStateBase(base); err != nil {
		return "", false, err
	}
	dir = filepath.Join(base, name)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return "", false, err
	}
	if err := privateDir(dir); err != nil {
		return "", false, err
	}
	return dir, false, nil
}

// ensurePrivateStateBase creates and validates the Persona state folder (<state>/persona) before any named child is
// created inside it: Lstat refuses a symlink at that level, and on POSIX the folder must be owned by this user with
// mode 0700 (no group or other bits).
func ensurePrivateStateBase(base string) error {
	if _, err := os.Lstat(base); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(base, 0o700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return privateDir(base)
}

// userStateDir is the OS state root for Persona, following each platform's convention: LocalAppData\Persona on
// Windows, ~/Library/Application Support/Persona on macOS, and XDG_STATE_HOME/persona or
// ~/.local/state/persona on Linux and other Unix systems. It reports false when no durable folder is available.
func userStateDir() (string, bool) {
	switch runtime.GOOS {
	case "windows":
		base, err := os.UserCacheDir() // %LOCALAPPDATA%
		if err != nil || base == "" {
			return "", false
		}
		return filepath.Join(base, "Persona"), true
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		return filepath.Join(home, "Library", "Application Support", "Persona"), true
	default:
		if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
			return filepath.Join(xdg, "persona"), true
		}
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		return filepath.Join(home, ".local", "state", "persona"), true
	}
}

// processStateTempDirs are the ephemeral state folders processStateTempDir made, by name. They are kept apart from
// processTempDirs so an ephemeral state folder never shares a directory with an ephemeral cache folder of the same
// name. Nothing removes them when the process ends; the system's temp cleanup does.
var (
	processStateTempMu   sync.Mutex
	processStateTempDirs = map[string]string{}
)

// processStateTempDir is this process's own ephemeral state folder for name, made once (again if it went away).
func processStateTempDir(name string) (string, error) {
	processStateTempMu.Lock()
	defer processStateTempMu.Unlock()
	if dir, ok := processStateTempDirs[name]; ok && privateDir(dir) == nil {
		return dir, nil
	}
	dir, err := os.MkdirTemp("", "persona-state-"+name+"-")
	if err != nil {
		return "", err
	}
	processStateTempDirs[name] = dir
	return dir, nil
}
