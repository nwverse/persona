package codexhierarchy

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// FolderWorkspace pairs a terminal host kind with one of its spaces.
type FolderWorkspace struct {
	kind  string
	space host.Space
}

// NewFolderWorkspace constructs a FolderWorkspace entry.
func NewFolderWorkspace(kind string, space host.Space) FolderWorkspace {
	return FolderWorkspace{kind: kind, space: space}
}

// PlaceInFolders maps each folder-backed session in list into its matching
// terminal host workspace (or normalized project space) using injected host
// predicates so the node root stays free of pure placement logic. When no
// terminal host workspace owns a session's folder and the session belongs to a
// linked git worktree whose absolute RepoRoot resolves to another directory, it
// is placed into its main repository's space without polluting Codex App
// project ownership; subdirectories of the main checkout and ancestor folders
// containing RepoRoot stay in their own spaces.
func PlaceInFolders(
	list []proto.Session,
	workspaces []FolderWorkspace,
	def string,
	projectSpace, dirSpace, codexAppKind string,
	physical func(string) string,
	rowDir func(*proto.Session, string) string,
	spaceFolder func(*proto.Session) string,
	folderKey func(string) string,
	standsForFolder func(host.Space, string) bool,
) {
	if rowDir == nil {
		rowDir = func(_ *proto.Session, folder string) string { return physical(folder) }
	}
	type own struct {
		name  string
		index int32
	}
	type row struct {
		i   int
		dir string
	}
	joined := indexFolderWorkspaces(workspaces, def, dirSpace, physical, folderKey, standsForFolder)
	var rows []row
	var owns map[string]own
	for i := range list {
		s := &list[i]
		folder := spaceFolder(s)
		if folder == "" {
			continue
		}
		origDir := rowDir(s, folder)
		dir := origDir
		redirected := false
		if origDir == "" {
			if !filepath.IsAbs(s.RepoRoot) || filepath.Clean(s.RepoRoot) == filepath.Clean(folder) {
				continue
			}
			repoDir := rowDir(s, s.RepoRoot)
			if repoDir == "" || !isLinkedWorktree(s, folder, origDir, repoDir, rowDir, folderKey) {
				continue
			}
			dir = repoDir
			redirected = true
		} else if _, hasWS := joined[folderKey(origDir)]; !hasWS && filepath.IsAbs(s.RepoRoot) &&
			filepath.Clean(s.RepoRoot) != origDir {
			if repoDir := rowDir(s, s.RepoRoot); repoDir != "" && folderKey(repoDir) != folderKey(origDir) &&
				isLinkedWorktree(s, folder, origDir, repoDir, rowDir, folderKey) {
				dir = repoDir
				redirected = true
			}
		}
		rows = append(rows, row{i, dir})
		k := folderKey(dir)
		if redirected {
			continue
		}
		if _, ok := joined[k]; ok || s.SpaceKind != codexAppKind || !strings.HasPrefix(s.SpaceID, projectSpace) || s.SpaceName == "" {
			continue
		}
		o := own{s.SpaceName, s.SpaceIndex}
		if had, ok := owns[k]; ok && !numberedBefore(o.index, o.name, had.index, had.name) {
			continue
		}
		if owns == nil {
			owns = map[string]own{}
		}
		owns[k] = o
	}
	for _, r := range rows {
		s := &list[r.i]
		k := folderKey(r.dir)
		if w, ok := joined[k]; ok {
			s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID = w.ID, w.Label, int32(w.Number), w.ParentID
			continue
		}
		o, ok := owns[k]
		if !ok {
			o = own{name: filepath.Base(r.dir)}
		}
		s.SpaceID, s.SpaceName, s.SpaceIndex, s.ParentSpaceID = projectSpace+r.dir, o.name, o.index, ""
	}
}

func isLinkedWorktree(
	s *proto.Session,
	folder, origDir, repoDir string,
	rowDir func(*proto.Session, string) string,
	folderKey func(string) string,
) bool {
	repoKey := folderKey(repoDir)
	var origKey, folderNormKey, cleanRepoKey string
	if origDir != "" {
		origKey = folderKey(origDir)
		if withinFolder(repoKey, origKey) {
			return false
		}
	} else {
		folderNormKey = folderKey(filepath.Clean(folder))
		cleanRepoKey = folderKey(filepath.Clean(s.RepoRoot))
		if withinFolder(cleanRepoKey, folderNormKey) || withinFolder(repoKey, folderNormKey) {
			return false
		}
	}
	if s.Worktree != "" {
		if !filepath.IsAbs(s.Worktree) {
			return false
		}
		if wtDir := rowDir(s, s.Worktree); wtDir != "" {
			return folderKey(wtDir) != repoKey
		}
		if origDir == "" {
			wtKey := folderKey(filepath.Clean(s.Worktree))
			return wtKey != cleanRepoKey && wtKey != repoKey
		}
		return false
	}
	if origDir != "" {
		return !withinFolder(origKey, repoKey)
	}
	return !withinFolder(folderNormKey, cleanRepoKey) && !withinFolder(folderNormKey, repoKey)
}

func withinFolder(pathKey, rootKey string) bool {
	if pathKey == "" || rootKey == "" {
		return false
	}
	p := normalizeFolderKey(pathKey)
	r := normalizeFolderKey(rootKey)
	return p == r ||
		(r == "/" && strings.HasPrefix(p, "/")) ||
		(strings.HasSuffix(r, "/") && strings.HasPrefix(p, r)) ||
		strings.HasPrefix(p, r+"/")
}

func normalizeFolderKey(k string) string {
	k = strings.ReplaceAll(k, `\`, "/")
	for len(k) > 1 && strings.HasSuffix(k, "/") {
		if len(k) == 3 && k[1] == ':' && ((k[0] >= 'a' && k[0] <= 'z') || (k[0] >= 'A' && k[0] <= 'Z')) {
			break
		}
		k = k[:len(k)-1]
	}
	return k
}

func numberedBefore(ai int32, an string, bi int32, bn string) bool {
	if (ai > 0) != (bi > 0) {
		return ai > 0
	}
	if ai != bi {
		return ai < bi
	}
	return an < bn
}

func indexFolderWorkspaces(
	workspaces []FolderWorkspace,
	def, dirSpace string,
	physical func(string) string,
	folderKey func(string) string,
	standsForFolder func(host.Space, string) bool,
) map[string]host.Space {
	if len(workspaces) == 0 {
		return nil
	}
	byFolder := map[string][]FolderWorkspace{}
	for _, w := range workspaces {
		if !filepath.IsAbs(w.space.Cwd) {
			continue
		}
		if dir := physical(w.space.Cwd); dir != "" {
			k := folderKey(dir)
			byFolder[k] = append(byFolder[k], w)
		}
	}
	out := make(map[string]host.Space, len(byFolder))
	for k, ws := range byFolder {
		if w, ok := pickFolderWorkspace(ws, def, dirSpace, standsForFolder); ok {
			out[k] = w.space
		}
	}
	return out
}

func pickFolderWorkspace(ws []FolderWorkspace, def, dirSpace string, standsForFolder func(host.Space, string) bool) (FolderWorkspace, bool) {
	group := func(w FolderWorkspace) bool { return strings.HasPrefix(w.space.ID, dirSpace) }
	if slices.ContainsFunc(ws, func(w FolderWorkspace) bool { return !group(w) }) {
		ws = slices.DeleteFunc(ws, group)
	}
	if len(ws) == 1 {
		return ws[0], true
	}
	slices.SortFunc(ws, func(a, b FolderWorkspace) int {
		aDef, bDef := 0, 0
		if a.kind == def {
			aDef = 1
		}
		if b.kind == def {
			bDef = 1
		}
		return cmp.Or(bDef-aDef, strings.Compare(a.kind, b.kind),
			cmp.Compare(a.space.Number, b.space.Number), strings.Compare(a.space.ID, b.space.ID))
	})
	for _, w := range ws {
		if standsForFolder(w.space, filepath.Base(w.space.Cwd)) {
			return w, true
		}
	}
	return FolderWorkspace{}, false
}
