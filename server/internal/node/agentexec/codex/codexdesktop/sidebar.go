package codexdesktop

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex App's threads are listed like its sidebar: grouped by its projects, newest first, and those of the last
// few days with a state like herdr's — working while a turn runs; after it, done ("Unread") while the App's sidebar
// still marks the thread unread, idle once it was looked at in the App (or, as for any agent, in Persona).
// A process holding the rollout open only ever said "unknown", which the phone folds away with the quiet ones.
const Recent = 72 * time.Hour

// Sidebar joins the App's legacy sidebar state with its native project catalog and thread assignments.
// Projects and memberships migrate independently, so both sources remain readable until that migration finishes.
type Sidebar struct {
	unread      map[string]bool
	projectless map[string]bool
	assigned    map[string]string // thread → project id
	projects    map[string]appdb.CodexAppProject
	sidebar     []string // the threads of both lists that are valid ids, sorted: what codexAppThreads looks up

	order []string // the App's projects in its sidebar's order (project-order)

	folderOnce  sync.Once
	folderIndex FolderIndex // folder → name/place projection, built once
}

type sidebarCache struct {
	stamp    string
	revision uint64
	state    *Sidebar
}

var sidebars sync.Map // home → sidebarCache

func CachedSidebar(home string) *Sidebar {
	if cached, ok := sidebars.Load(home); ok {
		return cached.(sidebarCache).state
	}
	return nil
}
func LoadSidebar(home string, read func(string) (appdb.Snapshot, error)) *Sidebar {
	snapshot, snapshotErr := read(home)
	if v, ok := sidebars.Load(home); ok {
		c := v.(sidebarCache)
		if snapshotErr != nil || c.stamp == snapshot.Stamp() && c.revision == snapshot.Revision() {
			return c.state
		}
	}
	if snapshot.Projects() == nil {
		return nil
	}
	s := NewSidebar(snapshot)
	sidebars.Store(home, sidebarCache{stamp: snapshot.Stamp(), revision: snapshot.Revision(), state: s})
	return s
}

// project: the App project a thread is listed under — the one it was put in, else the one whose root holds its cwd.
func (a *Sidebar) Project(thread, cwd string) (id, name string) {
	if a == nil {
		return "", ""
	}
	return MatchProject(a.assigned, a.projects, thread, cwd)
}

// folderName: the App's name for the project whose folder is root (a real path, as codexProjectRoot gives a
// repository's root); "" when no project of the App has that folder. The pure projection lives in
func (a *Sidebar) FolderName(root string) string {
	if a == nil || root == "" {
		return ""
	}
	a.folders()
	return a.folderIndex.Name(root)
}

// folderPlace: where the App's sidebar lists the project whose folder is root (as for folderName), from 1 down its
// project-order; 0 when no project with that folder is in the order.
func (a *Sidebar) FolderPlace(root string) int {
	if a == nil || root == "" {
		return 0
	}
	a.folders()
	return a.folderIndex.Place(root)
}

// folders reads the projects' folders once: real paths, as codexProjectRoot gives a repository's root.
func (a *Sidebar) folders() {
	a.folderOnce.Do(func() {
		a.folderIndex = NewFolderIndex(a.order, a.projects)
	})
}

// inNoProject: the App keeps chat thread in no project (its sidebar's chats outside every project).
func (a *Sidebar) InNoProject(thread string) bool { return a != nil && a.projectless[thread] }

// listed: the thread is one of the App's sidebar chats (put in a project, or a chat without one). Other tools that
// run the App's own codex binary write "Codex Desktop" rollouts too; the App does not list those.
func (a *Sidebar) Listed(thread string) bool {
	return a != nil && (a.assigned[thread] != "" || a.projectless[thread])
}

// Place projects the sidebar group and recent turn into a session row.
func (app *Sidebar) Place(s *proto.Session, src Source, group string, subagent bool, archived func() bool) {
	s.SpaceKind = "codex_app"
	if pid, name := app.Project(group, s.Cwd); pid != "" && name != "" && (app == nil || !app.projectless[group]) {
		s.SpaceID, s.SpaceName = "codex-app:"+pid, name
	} else {
		s.SpaceID, s.SpaceName = "codex-app:chats", "Codex 对话"
	}
	if src.Path() == "" || s.UpdatedAt.IsZero() || time.Since(s.UpdatedAt) >= Recent {
		return
	}
	s.Status = TurnStatus(src.Path())
	unread := app != nil && app.unread[src.Thread()]
	placement := ResolvePlacement(s.Status, subagent, app != nil, unread,
		archived(), s.Capabilities != nil && s.Capabilities.Send)
	s.Status = placement.Status()
	if placement.EnableInterrupt() {
		// Stopped from the phone as with the App's stop button (interruptCodexDesktop); a subagent stops with its chat.
		s.Capabilities.Interrupt = true
	}
}

func NewSidebar(snapshot appdb.Snapshot) *Sidebar {
	built := BuildAppState(snapshot, appdb.SidebarMax)
	return &Sidebar{unread: built.Unread(), projectless: built.Projectless(), assigned: built.Assigned(), projects: snapshot.Projects(), order: snapshot.Order(), sidebar: built.Sidebar()}
}
func (a *Sidebar) Threads() []string               { return a.sidebar }
func (a *Sidebar) Assignment(thread string) string { return a.assigned[thread] }
func (a *Sidebar) Lookup(id string) (appdb.CodexAppProject, bool) {
	p, ok := a.projects[id]
	return p, ok
}
func (a *Sidebar) Position(id string) int { return slices.Index(a.order, id) + 1 }
