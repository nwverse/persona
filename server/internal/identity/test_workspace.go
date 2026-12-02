package identity

import (
	"path"
	"strings"
)

// IsGoSuiteScratch reports whether a recorded Unix path is in a Persona Go
// test suite's temporary root. The path can belong to a different computer.
func IsGoSuiteScratch(cwd string) bool {
	cwd = path.Clean(cwd)
	for _, root := range []string{"/tmp/", "/private/tmp/", "/var/tmp/"} {
		relative, ok := strings.CutPrefix(cwd, root)
		if !ok {
			continue
		}
		dir, _, _ := strings.Cut(relative, "/")
		name, prefixed := strings.CutPrefix(dir, "persona-")
		suite, suffix, matched := strings.Cut(name, "-suite.")
		return prefixed && matched && suite != "" && suffix != ""
	}
	return false
}
