package codehandoff

import (
	"errors"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/identity"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// The paths a handoff carries are slash-separated and relative to the repository's root. They are checked on both
// computers: on the way out, before a file is made from a manifest, and before a returned path reaches Git.

func badPath(p, why string) error {
	return refuse(wire.CodeHandoffPath, "%q is refused: %s", p, why)
}

// checkPath refuses a path that could leave the folder it is joined to, or reach Git's own files.
func checkPath(p string) error {
	switch {
	case p == "" || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		return badPath(p, "it is empty or not plain text")
	case strings.ContainsAny(p, `\:`):
		return badPath(p, "it has a backslash or a colon, which another system reads as a separator")
	case path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return badPath(p, "it is not a plain path inside the repository")
	}
	for seg := range strings.SplitSeq(p, "/") {
		if gitDirName(seg) {
			return badPath(p, "it is Git's own folder")
		}
	}
	return nil
}

// gitDirName reports whether a file system may read name as .git: whatever its case, with the trailing dots and spaces
// Windows drops, the invisible characters HFS+ ignores, or as the short name NTFS gives it.
func gitDirName(name string) bool {
	name = foldName(name)
	return name == ".git" || name == "git~1"
}

// foldName is the name some file system may take name for, so names that are one file anywhere compare equal.
func foldName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r) {
			return -1
		}
		return r
	}, name)
	// Case folding, not lower case alone: a long s or a Kelvin sign is an s or a k to macOS and Windows.
	name = strings.Map(simpleFold, identity.FoldName(name))
	return strings.TrimRight(name, ". ")
}

// simpleFold is the smallest rune r is a spelling of.
func simpleFold(r rune) rune {
	low := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		low = min(low, f)
	}
	return unicode.ToLower(low)
}

// foldPath is foldName of each part.
func foldPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = foldName(part)
	}
	return strings.Join(parts, "/")
}

// runsByItself are paths a tool runs or reads commands from when someone opens the repository: Git hooks and the
// Agents' own hook and tool settings. They are never sent and never taken back.
var runsByItself = []string{
	".githooks", ".husky", ".gitmodules", ".mcp.json",
	".claude/settings.json", ".claude/settings.local.json", ".claude/hooks",
	".codex/config.toml", ".codex/hooks.json", ".codex/hooks",
	".cursor/hooks.json", ".cursor/hooks", ".cursor/mcp.json", ".gemini/settings.json",
}

// protected reports whether p is one of runsByItself in any folder, or under hooks, the repository's own hooks folder.
func protected(p, hooks string) bool {
	low := "/" + foldPath(p) + "/"
	return slices.ContainsFunc(runsByItself, func(s string) bool { return strings.Contains(low, "/"+s+"/") }) ||
		hooks != "" && within(foldPath(p), foldPath(hooks))
}

// localSettings is the one protected file an Agent makes by itself while it works; a new one is left behind, not refused.
func localSettings(p string) bool {
	return strings.HasSuffix("/"+strings.ToLower(p), "/.claude/settings.local.json")
}

// within reports whether p is dir or under it; "." holds everything.
func within(p, dir string) bool { return dir == "." || p == dir || strings.HasPrefix(p, dir+"/") }

func withinAny(p string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return within(p, d) })
}

// cleanDirs checks and orders the folders a handoff names.
func cleanDirs(in []string, what string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, d := range in {
		d = strings.TrimSuffix(strings.TrimSpace(d), "/")
		if d != "." || what != "folder" {
			if err := checkPath(d); err != nil {
				return nil, err
			}
		}
		out = append(out, d)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	// A folder inside another one adds nothing, and would make the owner's card say less than is sent.
	return slices.DeleteFunc(slices.Clone(out), func(d string) bool {
		return slices.ContainsFunc(out, func(o string) bool { return o != d && within(d, o) })
	}), nil
}

// checkLink refuses a link that could lead out of the copy: its target must be relative, go up only at its start, stay
// inside the repository's root and name something the manifest carries.
func checkLink(p, target string, files map[string]bool) error {
	if target == "" || path.IsAbs(target) || strings.ContainsAny(target, `\:`) || strings.ContainsFunc(target, unicode.IsControl) {
		return refuse(wire.CodeHandoffUnsupported, "the link %q does not stay inside the folders that are sent", p)
	}
	down := false
	for seg := range strings.SplitSeq(target, "/") {
		if seg != ".." {
			down = down || seg != "." && seg != ""
		} else if down {
			return refuse(wire.CodeHandoffUnsupported, "the link %q goes back up inside its target", p)
		}
	}
	to := path.Join(path.Dir(p), target)
	if checkPath(to) != nil || !files[to] {
		return refuse(wire.CodeHandoffUnsupported, "the link %q does not stay inside the folders that are sent", p)
	}
	return nil
}

// namesOf is every path of files and every folder above one.
func namesOf(files []wire.CodeHandoffFile) map[string]bool {
	names := make(map[string]bool, len(files))
	for _, f := range files {
		for p := f.Path; p != "." && !names[p]; p = path.Dir(p) {
			names[p] = true
		}
	}
	return names
}

const (
	modeFile = "100644"
	modeExec = "100755"
	modeLink = "120000"
	modeRepo = "160000"
)

// checkManifest is what a node requires of a manifest before it makes or compares files by it.
func checkManifest(m *wire.CodeHandoffManifest) error {
	if m.Version != wire.CodeHandoffManifestVersion {
		return refuse(wire.CodeHandoffUnsupported, "the package has format %d, which this computer does not know", m.Version)
	}
	if !slices.IsSortedFunc(m.Files, func(a, b wire.CodeHandoffFile) int { return strings.Compare(a.Path, b.Path) }) {
		return badPackage(errors.New("its list is out of order"))
	}
	if len(m.Files) == 0 || len(m.Files) > wire.CodeHandoffMaxFiles {
		return refuse(wire.CodeHandoffTooLarge, "a handoff holds between 1 and %d files", wire.CodeHandoffMaxFiles)
	}
	names := namesOf(m.Files)
	seen, total := make(map[string]bool, len(m.Files)), int64(0)
	for _, f := range m.Files {
		if err := checkPath(f.Path); err != nil {
			return err
		}
		if seen[f.Path] || !withinAny(f.Path, m.Dirs) || protected(f.Path, "") {
			return badPath(f.Path, "it is listed twice, outside the folders or never sent")
		}
		seen[f.Path] = true
		for d := path.Dir(f.Path); d != "."; d = path.Dir(d) {
			if seen[d] {
				return badPath(f.Path, "a file is listed as its folder")
			}
		}
		switch f.Mode {
		case modeFile, modeExec:
		case modeLink:
			if err := checkLink(f.Path, f.Target, names); err != nil {
				return err
			}
		default:
			return refuse(wire.CodeHandoffUnsupported, "%q has a file type a handoff does not carry", f.Path)
		}
		if f.Size < 0 || f.Size > m.Grant.MaxBytes {
			return refuse(wire.CodeHandoffTooLarge, "%q is over the size limit", f.Path)
		}
		if total += f.Size; total > m.Grant.MaxBytes {
			return refuse(wire.CodeHandoffTooLarge, "the files are over the %d MB limit", m.Grant.MaxBytes>>20)
		}
	}
	return nil
}
