package identity

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/nwverse/persona/server/internal/osproc"
)

// HarmonySocketDir keeps sockets off hmdfs without relocating credentials or
// changing XDG_CONFIG_HOME. A caller with an explicit path skips this lookup.
func HarmonySocketDir(name, fallback string) string {
	if !osproc.IsHarmonyOS() {
		return fallback
	}
	return localSocketDir(name, fallback, "/data/storage/el2/base/files", "/tmp")
}

func localSocketDir(name, fallback, files, temp string) string {
	for _, dir := range []string{filepath.Join(files, name), filepath.Join(temp, name+"-"+strconv.Itoa(os.Geteuid()))} {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			continue
		}
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || !osproc.OwnedByMe(st) || st.Mode().Perm()&0077 != 0 {
			continue
		}
		// A writable directory alone does not imply AF_UNIX support. Probe a
		// unique name so concurrent clients never unlink a live socket.
		probe, err := os.MkdirTemp(dir, ".s-")
		if err != nil {
			continue
		}
		l, err := osproc.Listen("unix", filepath.Join(probe, "s"))
		if err == nil {
			l.Close()
		}
		os.Remove(probe)
		if err == nil {
			return dir
		}
	}
	return fallback
}
