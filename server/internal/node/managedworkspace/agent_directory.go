package managedworkspace

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
)

// CheckAgentDirectory checks both the submitted and resolved locations.
// The caller also needs the physical paths for guest and room checks.
func CheckAgentDirectory(path string, state, homeState string) (string, []string, bool) {
	states := []string{state, homeState}
	blocked := protectedSpaceDirectory(path, states...)
	for i, dir := range states {
		if real, err := resolveAgentDirectory(dir); err == nil {
			states[i] = real
		}
	}
	real, err := resolveAgentDirectory(path)
	return real, states, blocked || err != nil || protectedSpaceDirectory(real, states...)
}

// resolveAgentDirectory resolves the longest existing ancestor before
// attaching a missing suffix. Cleaning first would change link/.. semantics.
func resolveAgentDirectory(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var suffix string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, suffix), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		// A dangling link is not a missing component we can safely append.
		if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
			return "", err
		}
		parent, leaf := filepath.Split(strings.TrimRightFunc(path, func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) }))
		if parent == path || leaf == "" || leaf == ".." {
			return "", err
		}
		suffix = filepath.Join(leaf, suffix)
		if parent == "" {
			parent = "."
		}
		path = parent
	}
}

// protectedSpaceDirectory checks the default layout on the destination,
// including custom state roots. Only work and its descendants host agents.
func protectedSpaceDirectory(path string, states ...string) bool {
	if path == "" {
		return false
	}
	child := ""
	for dir := filepath.Clean(path); ; {
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		base := strings.ToLower(filepath.Base(dir))
		space := identity.SpaceOf(dir) != ""
		for _, state := range states {
			if state == "" {
				continue
			}
			if identity.IsManagerDirName(base, identity.SpaceHealth) && SamePath(parent, state) ||
				identity.ValidTrackSlug(base) && identity.IsManagerDirName(filepath.Base(parent), "tracks") && SamePath(filepath.Dir(parent), state) {
				space = true
			}
		}
		if space && child != "work" {
			return true
		}
		child = filepath.Base(dir)
		dir = parent
	}
}
