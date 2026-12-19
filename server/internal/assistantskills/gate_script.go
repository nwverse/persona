package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
)

// GateScript finds a command gate's skill script in the runtime views for cwd,
// the owner's user skills, or the main assistant's prepared views. Spaces and
// other managed working directories do not necessarily have their own full
// skill copy, but their terminals still need the same gate command wrapper.
// The returned path stays inside one of the skill roots.
func GateScript(cwd, mainCwd, userDir, script string) string {
	if script == "" || filepath.IsAbs(filepath.FromSlash(script)) {
		return ""
	}
	var roots []string
	if cwd != "" {
		roots = append(roots, filepath.Join(cwd, ".agents", "skills"), filepath.Join(cwd, ".claude", "skills"))
	}
	roots = append(roots, userDir)
	if mainCwd != "" {
		roots = append(roots, filepath.Join(mainCwd, ".agents", "skills"), filepath.Join(mainCwd, ".claude", "skills"))
	}
	for _, root := range roots {
		if path := skillScriptIn(root, script); path != "" {
			return path
		}
	}
	return ""
}

func skillScriptIn(root, script string) string {
	if root == "" {
		return ""
	}
	root = filepath.Clean(root)
	path := filepath.Clean(filepath.Join(root, filepath.FromSlash(script)))
	if path != root && !strings.HasPrefix(path, root+string(os.PathSeparator)) {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	return path
}
