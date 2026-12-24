package claude

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// DirBlocked reports whether the config directory spelling dir, or its resolved real path real,
// matches one of the machine's blocked patterns. The node's own default directory (def/defReal) is
// never blocked, and neither is a lexical spelling of it.
//
// This is the pure blocking decision behind the node root's (*Node).blockedBy wrapper; the expand
// callback keeps the host's home expansion rule.
func DirBlocked(dir, real, def, defReal, home, homeReal string, patterns []string, expand func(string) string) bool {
	if len(patterns) == 0 {
		return false
	}
	dir = expand(dir)
	if dir == def || (real != "" && real == defReal) {
		return false
	}
	if !dirHasParentLexical(dir) && !dirHasParentLexical(def) && filepath.Clean(dir) == filepath.Clean(def) {
		return false
	}
	// Either name of a linked home (a resolved spelling names it by its real path), as dirMatches compares.
	return proto.DirPatternMatchedOn(dir, home, homeReal, patterns) != "" ||
		(real != "" && proto.DirPatternMatchedOn(real, home, homeReal, patterns) != "")
}

// ProfileExcluded reports whether a discovered config root must be left out of discovery because it
// is blocked or belongs to another Persona's private profile (#22961). The default root is never
// excluded. isForeign reports whether one spelling names another Persona's profile.
func ProfileExcluded(dir, real, def, defReal, home, homeReal string, blocked []string,
	localProfile bool, isForeign func(string) bool, expand func(string) string,
) bool {
	if dir == def || (real != "" && real == defReal) {
		return false
	}
	return DirBlocked(dir, real, def, defReal, home, homeReal, blocked, expand) ||
		!localProfile && (isForeign(dir) || isForeign(real))
}

// DirExplicit reports whether dir or real names one of the hub-configured explicit roots. Each
// candidate spelling is expanded before comparison, exactly as the node root did.
func DirExplicit(dir, real string, explicit []string, expand func(string) string) bool {
	for _, candidate := range explicit {
		candidate = expand(candidate)
		if candidate == "" {
			continue
		}
		if localpath.SameDir(candidate, dir) || (real != "" && localpath.SameDir(candidate, real)) {
			return true
		}
	}
	return false
}

// ReportableDirs returns the found directory spellings the hub may remember: those that are not
// blocked. Symlink resolution and home expansion are supplied by the node because they bind to its
// filesystem and home. The default directory is resolved once and compared through DirBlocked.
func ReportableDirs(found, patterns []string, defRaw, home, homeReal string,
	expand func(string) string, resolveReal func(string) (string, error),
) []string {
	def := expand(defRaw)
	var defReal string
	if len(patterns) > 0 && len(found) > 0 {
		defReal, _ = resolveReal(def)
	}
	var out []string
	for _, dir := range found {
		real, _ := resolveReal(expand(dir))
		if !DirBlocked(dir, real, def, defReal, home, homeReal, patterns, expand) {
			out = append(out, dir)
		}
	}
	return out
}

// AutomaticOnlySources reports whether a discovered root's sources are only the automatic
// "found"/"known" kinds that an expiry decision may act on. A root another source names (default,
// profile, start, session) is ambiguous and must be kept. An older hub's mixed known list
// (explicitKnown false) cannot tell a configured root from a remembered one, so a known-only root
// is kept too.
func AutomaticOnlySources(sources map[string]bool, explicitKnown bool) bool {
	for source := range sources {
		if source != "found" && source != "known" {
			return false
		}
	}
	return !(sources["known"] && !explicitKnown)
}

// dirHasParentLexical reports whether dir lexically contains a ".." component. It mirrors
// mcpcatalog.DirHasParent so the blocking core stays a leaf without adding a node-side edge.
func dirHasParentLexical(dir string) bool {
	if !strings.Contains(dir, "..") {
		return false
	}
	for component := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
		if component == ".." {
			return true
		}
	}
	return false
}
