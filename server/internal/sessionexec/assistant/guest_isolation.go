package assistant

import (
	"path/filepath"
	"strings"
)

// ClaudeMdExcludeFiles returns the CLAUDE.md/AGENTS.md/rules paths that must
// be excluded from a guest's settings so none of the owner's instructions reach
// the model: every ancestor of cwd (and its real path), the home tree (and its
// real path), and the explicit Claude config dirs. The node shell passes
// CLAUDE_CONFIG_DIR as extraConfigDirs; it is ordered before the profile
// configDir, matching the original []string{CLAUDE_CONFIG_DIR, configDir}.
// The node shell applies the list to the settings map; this rule owns the path
// set and order.
func ClaudeMdExcludeFiles(cwd, home, configDir string, realPath func(string) string, extraConfigDirs ...string) []string {
	var excludes []string
	add := func(f string) {
		if f != "" && !containsString(excludes, f) {
			excludes = append(excludes, f)
		}
	}
	addDirFiles := func(dir string) {
		for _, name := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", filepath.Join(".claude", "CLAUDE.md"),
			filepath.Join(".claude", "AGENTS.md"), filepath.Join(".claude", "rules", "**")} {
			add(filepath.Join(dir, name))
		}
	}
	addAncestors := func(start string) {
		if start == "" {
			return
		}
		for dir := filepath.Dir(filepath.Clean(start)); ; dir = filepath.Dir(dir) {
			addDirFiles(dir)
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	addAncestors(cwd)
	if realPath != nil {
		if realCwd := realPath(filepath.Clean(cwd)); realCwd != "" && realCwd != filepath.Clean(cwd) {
			addAncestors(realCwd)
		}
	}
	if home != "" {
		cleanHome := filepath.Clean(home)
		addDirFiles(cleanHome)
		if realPath != nil {
			if realHome := realPath(cleanHome); realHome != "" && realHome != cleanHome {
				addDirFiles(realHome)
			}
		}
	}
	// CLAUDE_CONFIG_DIR entries (extraConfigDirs) come first, then the profile
	// configDir, as the node shell's original traversal ordered them.
	cfgDirs := make([]string, 0, len(extraConfigDirs)+1)
	cfgDirs = append(cfgDirs, extraConfigDirs...)
	cfgDirs = append(cfgDirs, configDir)
	for _, cfg := range cfgDirs {
		if cfg != "" {
			add(filepath.Join(cfg, "CLAUDE.md"))
			add(filepath.Join(cfg, "AGENTS.md"))
			add(filepath.Join(cfg, "rules", "**"))
		}
	}
	return excludes
}

// VisitorClaudeMdExcludeFiles extends ClaudeMdExcludeFiles to also exclude CLAUDE.md, CLAUDE.local.md, AGENTS.md and
// .claude/rules inside cwd itself (and its real path), because a visitor's full session or spawned Agent may run in
// ~/.persona/assistant or an owner's repository directory.
func VisitorClaudeMdExcludeFiles(cwd, home, configDir string, realPath func(string) string, extraConfigDirs ...string) []string {
	excludes := ClaudeMdExcludeFiles(cwd, home, configDir, realPath, extraConfigDirs...)
	add := func(f string) {
		if f != "" && !containsString(excludes, f) {
			excludes = append(excludes, f)
		}
	}
	addDirFiles := func(dir string) {
		if dir == "" {
			return
		}
		for _, name := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", filepath.Join(".claude", "CLAUDE.md"),
			filepath.Join(".claude", "AGENTS.md"), filepath.Join(".claude", "rules", "**")} {
			add(filepath.Join(dir, name))
		}
	}
	if cwd != "" {
		clean := filepath.Clean(cwd)
		addDirFiles(clean)
		if realPath != nil {
			if rc := realPath(clean); rc != "" && rc != clean {
				addDirFiles(rc)
			}
		}
	}
	return excludes
}

// GuestSettingsKeys are the settings keys a guest's own settings keep from the
// launcher/profile: environment, login and model only.
var GuestSettingsKeys = []string{"env", "model", "apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "forceLoginMethod", "forceLoginOrgUUID", "enableArtifact"}

// MergeGuestEnv merges a source settings env into the destination env map by
// name (Claude Code ranks a settings file's env under another's). It returns the
// merged map. The node shell owns JSON decoding; this rule owns the merge.
func MergeGuestEnv(dst, src map[string]string) map[string]string {
	if dst == nil {
		dst = map[string]string{}
	}
	for name, value := range src {
		dst[name] = value
	}
	return dst
}

// IsInsideOwnerAssistantDir reports whether cwd is equal to or nested inside one of the node's owner assistant or
// space directories (never matching guest or guest-meeting directories).
func IsInsideOwnerAssistantDir(cwd string, personaDirs []string, healthSpace string, resolver PathResolver) bool {
	if cwd == "" {
		return false
	}
	candidates := GuestPathCandidates(cwd, resolver)
	for _, rawRoot := range personaDirs {
		if rawRoot == "" {
			continue
		}
		for _, root := range GuestPathCandidates(rawRoot, resolver) {
			foldRoot := FoldGuestPath(root)
			for _, cand := range candidates {
				relPath, err := filepath.Rel(foldRoot, FoldGuestPath(cand))
				if err != nil || relPath == "." || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
					continue
				}
				first, _, _ := strings.Cut(relPath, string(filepath.Separator))
				if GuestPathFold() {
					first = strings.ToLower(first)
				}
				if first == "assistant" || strings.HasPrefix(first, "assistant-m-") ||
					first == healthSpace || strings.HasPrefix(first, healthSpace+"-m-") ||
					first == "tracks" || strings.HasPrefix(first, "tracks-m-") {
					return true
				}
			}
		}
	}
	return false
}

// IsOwnerAssistantOrSpacePath reports whether cwd (or any of its ancestors, before or after symlink/case resolution)
// is an owner assistant directory, multi-manager assistant directory, or space/track directory.
func IsOwnerAssistantOrSpacePath(cwd string, trackDirs []string, personaDirs []string, healthSpace string, isAssistantOrSpace func(string) bool, realPath func(string) string, resolver PathResolver) bool {
	if cwd == "" {
		return false
	}
	candidates := GuestPathCandidates(cwd, resolver)
	for _, cand := range candidates {
		for dir := cand; ; {
			if isAssistantOrSpace(dir) || IsOwnerStateDirCaseFolded(dir) {
				return true
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		for _, td := range trackDirs {
			if PathEqualOrUnder(cand, td) {
				return true
			}
			if realPath != nil {
				if rtd := realPath(td); rtd != "" && PathEqualOrUnder(cand, rtd) {
					return true
				}
			}
		}
		if IsInsideOwnerAssistantDir(cand, personaDirs, healthSpace, resolver) {
			return true
		}
	}
	return false
}

// ValidateGuestRuntimePolicy checks whether a guest runtime launch carries valid tools, kind, and non-owner cwd.
func ValidateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string, isOwnerPath func(string) bool) bool {
	cwd = strings.TrimSpace(cwd)
	kind = strings.TrimSpace(kind)
	if CheckGuestToolsForKind(kind, tools) != nil || (isRoom && kind != GuestMeeting) || (kind != "" && !GuestToolNamePattern.MatchString(kind)) ||
		cwd == "" || !filepath.IsAbs(cwd) || isOwnerPath(cwd) {
		return false
	}
	return true
}

// GuestDirMemo caches guest-directory checks by working directory and split root spellings per list pass.
type GuestDirMemo struct {
	seen  map[guestDirKey]bool
	roots map[string][][]string
}

type guestDirKey struct{ name, cwd string }

// Match runs the full guest-directory check only when cwd could be under a guest root, with links resolved.
func (m *GuestDirMemo) Match(name, cwd string, bases []string, resolver PathResolver, nodePath func(string) string, check func(string, []string) bool) bool {
	if cwd == "" {
		return false
	}
	key := guestDirKey{name, cwd}
	if m != nil {
		if v, ok := m.seen[key]; ok {
			return v
		}
	}
	var roots [][]string
	var ok bool
	if m != nil && m.roots != nil {
		roots, ok = m.roots[name]
	}
	if !ok {
		for _, r := range GuestRootSpellings(bases, name, resolver) {
			roots = append(roots, SplitGuestPath(r))
		}
		if m != nil {
			if m.roots == nil {
				m.roots = map[string][][]string{}
			}
			m.roots[name] = roots
		}
	}
	clean := filepath.Clean(nodePath(cwd))
	cands := [][]string{SplitGuestPath(clean), SplitGuestPath(resolver.RealPath(clean))}
	v := AnyFoldPrefix(cands, roots) && check(cwd, bases)
	if m != nil {
		if m.seen == nil {
			m.seen = map[guestDirKey]bool{}
		}
		m.seen[key] = v
	}
	return v
}
