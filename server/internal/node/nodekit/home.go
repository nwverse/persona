package nodekit

import (
	"os"
	"path/filepath"
	"strings"
)

// HomeSpelling is p with the home's real path written as home itself when home is a link and p lies under its target.
func HomeSpelling(p, home string) string {
	if home == "" || !filepath.IsAbs(home) || !filepath.IsAbs(p) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil || resolved == filepath.Clean(home) {
		return ""
	}
	real := resolved
	if real == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if p == real {
		return filepath.Clean(home)
	}
	if rest, ok := strings.CutPrefix(p, real+string(filepath.Separator)); ok {
		return filepath.Join(home, rest)
	}
	return ""
}

// VisiblePath is the home-spelled path when it names the same file or directory as p, else p unchanged.
func VisiblePath(p, home string) string {
	h := HomeSpelling(p, home)
	if h == "" {
		return p
	}
	a, aerr := os.Stat(p)
	b, berr := os.Stat(h)
	if aerr != nil || berr != nil || !os.SameFile(a, b) {
		return p
	}
	return h
}
