package light

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// NvmVersionsDirs returns the nvm node version directories to scan.
func NvmVersionsDirs(home string) []string {
	standard := filepath.Join(home, ".nvm", "versions", "node")
	if root := os.Getenv("NVM_DIR"); filepath.IsAbs(root) {
		if configured := filepath.Join(root, "versions", "node"); configured != standard {
			return []string{configured, standard}
		}
	}
	return []string{standard}
}

// FnmVersionsDirs returns the fnm node version directories, de-duplicated in
// discovery order.
func FnmVersionsDirs(home string) []string {
	var raw []string
	if root := os.Getenv("FNM_DIR"); filepath.IsAbs(root) {
		raw = append(raw, filepath.Join(root, "node-versions"))
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(xdg) {
		raw = append(raw, filepath.Join(xdg, "fnm", "node-versions"))
	}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"APPDATA", "LOCALAPPDATA"} {
			if base := os.Getenv(k); filepath.IsAbs(base) {
				raw = append(raw, filepath.Join(base, "fnm", "node-versions"))
			}
		}
	}
	raw = append(raw,
		filepath.Join(home, ".local", "share", "fnm", "node-versions"),
		filepath.Join(home, "Library", "Application Support", "fnm", "node-versions"),
		filepath.Join(home, ".fnm", "node-versions"),
	)
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, dir := range raw {
		clean := filepath.Clean(dir)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func versionedBinPaths(versionsDir string, rel ...string) []string {
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil
	}
	type verPath struct {
		ver  string
		path string
	}
	var items []verPath
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		parts := make([]string, 0, 2+len(rel))
		parts = append(parts, versionsDir, name)
		parts = append(parts, rel...)
		p := filepath.Join(parts...)
		if _, err := os.Lstat(p); err == nil {
			items = append(items, verPath{ver: name, path: p})
		}
	}
	slices.SortFunc(items, func(a, b verPath) int {
		return compareVersionNames(b.ver, a.ver)
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

// NvmBinPaths returns binaries installed under an nvm node versions directory, newest version first.
func NvmBinPaths(versionsDir, bin string) []string {
	return versionedBinPaths(versionsDir, "bin", bin)
}

// FnmNodePaths returns Node.js binaries installed by fnm, newest version first within each fnm directory.
func FnmNodePaths(home string) []string {
	rel := []string{"installation", "bin", "node"}
	if runtime.GOOS == "windows" {
		rel = []string{"installation", "node.exe"}
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range FnmVersionsDirs(home) {
		for _, p := range versionedBinPaths(dir, rel...) {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}
