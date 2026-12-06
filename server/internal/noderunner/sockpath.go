package noderunner

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// unixSocketSafeLen is the conservative maximum length of an AF_UNIX socket path we bind. Linux's sun_path holds
// 108 bytes and macOS's 104; staying at or below 100 leaves room for the NUL terminator and platform differences.
const unixSocketSafeLen = 100

// conventionalRoot is the directory every runner name for a data directory lives under in the standard layout:
// <dataDir>/run/runners.
func conventionalRoot(dataDir string) string {
	return filepath.Join(dataDir, "run", "runners")
}

// mirrorRoot maps a too-long conventional runners root to a short, deterministic private directory under the user
// cache root — never a fixed name directly under the shared os.TempDir, which the archguard temp-name rule forbids.
// The hash is of the conventional root, so the node, the runner process, adoption, reconnect and cleanup all resolve
// the same mirror for a data directory without any coordination; the directory is created 0700. Without a user cache
// root the conventional path is returned and the bind failure surfaces as before.
func mirrorRoot(conventional string) string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return conventional
	}
	sum := sha256.Sum256([]byte(conventional))
	dir := filepath.Join(base, "pr-"+hex.EncodeToString(sum[:6]))
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// runnerRoot returns the directory all of conv's runner names (control socket, metadata, spill directory, exit
// evidence, gate and bootstrap sockets) live in. The conventional layout is kept whenever the longest socket name we
// bind for the conversation — the bootstrap rendezvous <conv>.sock.boot, five bytes longer than the control
// <conv>.sock — fits the AF_UNIX safe limit. When it does not (long temp data directories in tests, or an unusually
// long custom home), the whole name set is placed under the deterministic short mirror root shared by every
// long-path conversation of the same data directory, so every filepath.Dir(socket) derivation and every scan stays
// consistent.
func runnerRoot(dataDir, conv string) string {
	conventional := conventionalRoot(dataDir)
	if len(filepath.Join(conventional, conv+".sock.boot")) <= unixSocketSafeLen {
		return conventional
	}
	mirror := mirrorRoot(conventional)
	_ = os.MkdirAll(mirror, 0o700)
	return mirror
}

// runnerRoots is every root a scan for runner names must enumerate: the conventional root and the deterministic
// mirror (which may not exist yet; callers tolerate os.ErrNotExist).
func runnerRoots(dataDir string) []string {
	conventional := conventionalRoot(dataDir)
	return []string{conventional, mirrorRoot(conventional)}
}
