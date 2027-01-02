package desktop

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// Workspaces lists saved desktop projects independently of running terminals
// and conversations. A scoped assistant node must not discover the user's
// desktop projects, even if its process inherited that user's home.
func (s *Service) Workspaces() ([]proto.Workspace, int, []proto.WorkspaceSourceError) {
	if s.sessionScoped || !filepath.IsAbs(s.home) {
		return nil, 0, nil
	}
	var out []proto.Workspace
	var failures []proto.WorkspaceSourceError
	sources := 0
	primary, extra, budget := s.codex.CodexHomeInventory()
	if primary == "" {
		primary = filepath.Join(s.home, ".codex")
	}
	homes := append([]string{primary}, extra...)
	seenHomes := map[string]bool{}
	deadline := time.Now().Add(budget)
	for _, home := range homes {
		home = canonicalHome(home, s.home)
		if home == "" || seenHomes[localpath.FolderKey(home)] {
			continue
		}
		seenHomes[localpath.FolderKey(home)] = true
		readable, projectSnapshot, order, projectErr := s.codex.ReadCodexProjects(home, deadline)
		if !readable {
			continue
		}
		projects := projectSnapshot
		if projectErr != nil {
			failures = append(failures, proto.WorkspaceSourceError{Source: "codex_app", Error: projectErr.Error()})
		}
		if projects == nil {
			continue // No saved desktop project source, rather than a successful empty terminal inventory.
		}
		sources++
		ids := slices.Clone(order)
		seenIDs := map[string]bool{}
		ids = slices.DeleteFunc(ids, func(id string) bool {
			_, exists := projects[id]
			if !exists || seenIDs[id] {
				return true
			}
			seenIDs[id] = true
			return false
		})
		var rest []string
		for id := range projects {
			if !seenIDs[id] {
				rest = append(rest, id)
			}
		}
		sort.Strings(rest)
		ids = append(ids, rest...)
		for i, id := range ids {
			p := projects[id]
			projectID := ProjectID(home, id)
			roots := p.RootPaths()
			if len(roots) == 0 {
				out = append(out, proto.Workspace{ID: projectID, Source: "codex_app", SourceID: projectID,
					Title: p.Name(), ProjectID: projectID, ProjectName: p.Name(), Index: i + 1, Online: true})
				continue
			}
			seenRoots := map[string]bool{}
			for _, root := range roots {
				if !filepath.IsAbs(root) || identity.InICloud(root) || s.ports.CwdBlocked(root) {
					continue
				}
				cwd := filepath.Clean(root)
				real := s.ports.ResolveCwd(cwd)
				if real != "" {
					cwd = real
				}
				if seenRoots[localpath.FolderKey(cwd)] {
					continue
				}
				seenRoots[localpath.FolderKey(cwd)] = true
				// Saved project identity distinguishes projects sharing a directory. Root-specific row IDs keep
				// every directory of one project independently selectable.
				out = append(out, proto.Workspace{ID: projectID + ":" + localpath.FolderKey(cwd), Source: "codex_app", SourceID: projectID,
					Title: firstNonEmpty(strings.TrimSpace(p.Name()), filepath.Base(cwd)), Cwd: cwd,
					ProjectID: projectID, ProjectName: p.Name(), ProjectPath: cwd, Index: i + 1, Online: true, Available: real != ""})
			}
		}
	}

	for _, dir := range claudedesktop.DefaultDirs(s.home) {
		environments, err := claudedesktop.ReadEnvironments(dir)
		if err != nil {
			failures = append(failures, proto.WorkspaceSourceError{Source: proto.SourceClaudeDesktop, Error: err.Error()})
			continue
		}
		if environments == nil {
			continue
		}
		sources++
		for i, environment := range environments {
			id := claudedesktop.EnvironmentID(dir, environment.AccountID, environment.ID)
			seenRoots := map[string]bool{}
			for _, root := range append([]string{environment.Cwd}, environment.AdditionalFolders...) {
				if !filepath.IsAbs(root) || identity.InICloud(root) || s.ports.CwdBlocked(root) {
					continue
				}
				cwd := filepath.Clean(root)
				real := s.ports.ResolveCwd(cwd)
				if real != "" {
					cwd = real
				}
				key := localpath.FolderKey(cwd)
				if seenRoots[key] {
					continue
				}
				seenRoots[key] = true
				out = append(out, proto.Workspace{ID: id + ":" + key, Source: proto.SourceClaudeDesktop, SourceID: id,
					Title: environment.Name, Cwd: cwd, ProjectID: id, ProjectName: environment.Name, ProjectPath: cwd,
					Index: i + 1, Online: true, Available: real != ""})
			}
		}
	}
	claudeSource := false
	for _, dir := range claudedesktop.DefaultDirs(s.home) {
		if st, err := os.Stat(filepath.Join(dir, "claude-code-sessions")); err == nil && st.IsDir() {
			claudeSource = true
			break
		}
	}
	if claudeSource {
		sources++
		index := claudedesktop.ReadIndex(s.home)
		projects := map[string]string{}
		roots := map[string]string{}
		for _, about := range index.About {
			if _, saved := index.Environments[about.Environment]; saved {
				continue
			}
			root := s.claudeProjectRoot(firstNonEmpty(about.OriginCwd, about.Cwd), projects)
			if root == "" || identity.InICloud(root) || s.ports.CwdBlocked(root) {
				continue
			}
			roots[localpath.FolderKey(root)] = root
		}
		keys := make([]string, 0, len(roots))
		for key := range roots {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for i, key := range keys {
			root := roots[key]
			id, name := s.directoryProject(root)
			if id == "" {
				continue
			}
			out = append(out, proto.Workspace{ID: id, Source: proto.SourceClaudeDesktop, SourceID: id,
				Title: name, Cwd: root, ProjectID: id, ProjectName: name, ProjectPath: root,
				Index: i + 1, Online: true, Available: s.ports.ResolveCwd(root) != ""})
		}
	}
	return out, sources, failures
}

// ProjectID builds the stable identity of a Codex App project in one home.
func ProjectID(home, id string) string {
	return "codex-project:" + codexhome.CodexHomeTag(home) + ":" + id
}

func (s *Service) claudeProjectRoot(cwd string, projects map[string]string) string {
	if !filepath.IsAbs(cwd) || identity.InICloud(cwd) {
		return ""
	}
	return gitops.ProjectRoot(cwd, projects)
}

// DirectoryProject names a directory-only Claude Desktop project. It shares
// Codex's space and the session list's home/ancestor exclusions. Native saved
// environments keep their own identities even when several use one directory.
func (s *Service) directoryProject(root string) (id, name string) {
	rows := []proto.Session{{Agent: "claude", SourceKind: proto.SourceClaudeDesktop, RepoRoot: root}}
	claudedesktop.Listing{}.Place(rows, s.home, physicalRoot)
	return rows[0].SpaceID, rows[0].SpaceName
}

func canonicalHome(home, base string) string {
	return codexhome.CanonicalHome(home, base, func(path string) string {
		return localpath.ResolveExisting(path, filepath.EvalSymlinks)
	})
}

func physicalRoot(dir string) string {
	return gitops.PhysicalDirs.Lookup(dir).Root()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
