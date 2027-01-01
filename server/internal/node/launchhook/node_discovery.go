package launchhook

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
)

// LauncherNodeDir finds the interpreter paired with an env-node launcher. npm links bin/<command> to
// lib/node_modules/<package>/… under the same installation prefix, including when another bin links to the command.
func LauncherNodeDir(exe string) (dir string, needsNode bool) {
	if runtime.GOOS == "windows" {
		return "", false
	}
	script, err := filepath.EvalSymlinks(exe)
	if err != nil || !EnvNodeScript(script) {
		return "", false
	}
	scriptDir := filepath.Dir(script)
	for dir := scriptDir; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if filepath.Base(dir) == "node_modules" && filepath.Base(parent) == "lib" {
			bin := filepath.Join(filepath.Dir(parent), "bin")
			if HasLauncherNode(bin) {
				return bin, true
			}
		}
	}
	if filepath.Base(scriptDir) == "bin" && HasLauncherNode(scriptDir) {
		return scriptDir, true
	}
	if bin := filepath.Dir(exe); HasLauncherNode(bin) {
		return bin, true
	}
	return "", true
}

// HasLauncherNode reports whether dir contains an executable regular node binary.
func HasLauncherNode(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, "node"))
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// EnvNodeScript reports whether path is a regular file whose shebang is exactly "/usr/bin/env node".
func EnvNodeScript(path string) bool {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [64]byte
	n, _ := f.Read(head[:])
	line, _, _ := strings.Cut(string(head[:n]), "\n")
	line, ok := strings.CutPrefix(line, "#!")
	return ok && slices.Equal(strings.Fields(line), []string{"/usr/bin/env", "node"})
}

// NvmBinPaths and FnmNodePaths expose the shared installation search to runtime bridges.
func NvmBinPaths(versionsDir, bin string) []string { return light.NvmBinPaths(versionsDir, bin) }
func FnmNodePaths(home string) []string            { return light.FnmNodePaths(home) }
