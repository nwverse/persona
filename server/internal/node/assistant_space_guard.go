package node

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/identity"
)

// spaceSystemDenyRules protect a Space conversation's own control files from its native file tools (including those
// of the subagents it launches): the Space's instruction files and its manager-owned .space state. Ordinary user
// directories in the Space stay writable, and SPACE.md remains available through the normal space-state flow.
//
// As with healthDenyRules, these are absolute Edit rules: they hold over allow and bypass-permissions choices. Bash
// is not covered by path permission rules; the command gate and the runtime write boundary remain separate layers.
func spaceSystemDenyRules(cwd string) []string {
	root := spaceRootAt(cwd)
	if root == "" {
		return nil
	}
	roots := []string{filepath.Clean(root)}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		roots = append(roots, real)
	}
	var rules []string
	for _, dir := range roots {
		p := filepath.ToSlash(dir)
		if p == "" {
			continue
		}
		if p[0] != '/' {
			p = "/" + p // a Windows drive path
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			rule := "Edit(/" + p + "/" + name + ")"
			if !slices.Contains(rules, rule) {
				rules = append(rules, rule)
			}
		}
		rule := "Edit(/" + p + "/.space/**)"
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	return rules
}

// spaceRootAt returns the Space directory containing path, at its exact root, or "" for the main assistant and any
// ordinary project. SpaceOf recognizes default tracks and the track directories the manager named in prepare.
func spaceRootAt(path string) string {
	if path == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // a symlinked Space entry must reach the prepared directory and its .space marker
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if identity.IsAssistantDir(p) && identity.SpaceOf(p) == "" {
			return "" // the main assistant's control plane: never climb into an ancestor .space directory
		}
		if identity.SpaceOf(p) != "" || spaceMarkerDir(p) {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
	}
}

// spaceMarkerDir recognizes a prepared custom Space only when both its manager-owned .space directory and its
// SPACE.md are present. Requiring SPACE.md keeps an unrelated ancestor's .space directory from becoming a deny root.
func spaceMarkerDir(path string) bool {
	st, err := os.Stat(filepath.Join(path, ".space"))
	if err != nil || !st.IsDir() {
		return false
	}
	md, err := os.Stat(filepath.Join(path, "SPACE.md"))
	return err == nil && md.Mode().IsRegular()
}
