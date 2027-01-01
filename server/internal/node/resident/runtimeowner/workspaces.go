package runtimeowner

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The kinds of a runtime's workspace.
const (
	WorkspaceCheckout = "checkout" // a repository's main checkout
	WorkspaceWorktree = "worktree" // a linked worktree of a repository checked out elsewhere
	WorkspaceFolder   = "folder"   // a folder in no repository
)

// Workspace is one of a runtime's workspaces, as runtime.workspaces reports it.
// Fields are unexported so runtimeowner adds no app-exported-record while JSON
// wire decoding/encoding stays byte-identical.
type Workspace struct {
	id        string
	title     string
	cwd       string
	kind      string
	branch    string
	spaceID   string
	spaceName string
	repoRoot  string
	owned     bool
	pinnedAt  string
}

type workspaceWire struct {
	ID        string `json:"workspace_id"`
	Title     string `json:"title,omitempty"`
	Cwd       string `json:"cwd"`
	Kind      string `json:"kind,omitempty"`
	Branch    string `json:"branch,omitempty"`
	SpaceID   string `json:"space_id,omitempty"`
	SpaceName string `json:"space_name,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Owned     bool   `json:"owned,omitempty"`
	PinnedAt  string `json:"pinned_at,omitempty"`
}

func NewWorkspace(id, cwd, kind string) Workspace {
	return Workspace{id: id, cwd: cwd, kind: kind}
}

func (w Workspace) MarshalJSON() ([]byte, error) {
	return json.Marshal(workspaceWire{
		ID:        w.id,
		Title:     w.title,
		Cwd:       w.cwd,
		Kind:      w.kind,
		Branch:    w.branch,
		SpaceID:   w.spaceID,
		SpaceName: w.spaceName,
		RepoRoot:  w.repoRoot,
		Owned:     w.owned,
		PinnedAt:  w.pinnedAt,
	})
}

func (w *Workspace) UnmarshalJSON(data []byte) error {
	var wire workspaceWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*w = Workspace{
		id:        wire.ID,
		title:     wire.Title,
		cwd:       wire.Cwd,
		kind:      wire.Kind,
		branch:    wire.Branch,
		spaceID:   wire.SpaceID,
		spaceName: wire.SpaceName,
		repoRoot:  wire.RepoRoot,
		owned:     wire.Owned,
		pinnedAt:  wire.PinnedAt,
	}
	return nil
}

func (w Workspace) ID() string        { return w.id }
func (w Workspace) Title() string     { return w.title }
func (w Workspace) Cwd() string       { return w.cwd }
func (w Workspace) Kind() string      { return w.kind }
func (w Workspace) Branch() string    { return w.branch }
func (w Workspace) SpaceID() string   { return w.spaceID }
func (w Workspace) SpaceName() string { return w.spaceName }
func (w Workspace) RepoRoot() string  { return w.repoRoot }
func (w Workspace) Owned() bool       { return w.owned }
func (w Workspace) PinnedAt() string  { return w.pinnedAt }

func (w Workspace) WithTitle(title string) Workspace {
	w.title = title
	return w
}
func (w Workspace) WithCwd(cwd string) Workspace {
	w.cwd = cwd
	return w
}
func (w Workspace) WithKind(kind string) Workspace {
	w.kind = kind
	return w
}
func (w Workspace) WithBranch(branch string) Workspace {
	w.branch = branch
	return w
}
func (w Workspace) WithSpace(id, name string) Workspace {
	w.spaceID, w.spaceName = id, name
	return w
}
func (w Workspace) WithRepoRoot(root string) Workspace {
	w.repoRoot = root
	return w
}
func (w Workspace) WithOwned(owned bool) Workspace {
	w.owned = owned
	return w
}
func (w Workspace) WithPinnedAt(pinnedAt string) Workspace {
	w.pinnedAt = pinnedAt
	return w
}

// MakesWorkspaces reports whether the runtime keeps workspaces of its own (caps.workspaces)
// and is on this machine's socket (a daemon's workspaces are another machine's).
func (h *Conn) MakesWorkspaces() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.Workspaces && h.daemon == ""
}

// SetWorkspaces replaces h's workspaces (runtime.workspaces) and reports whether the update was accepted.
func (b *Directory) SetWorkspaces(h *Conn, list []Workspace) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(h) {
		return false
	}
	h.mu.Lock()
	if !h.ready {
		h.mu.Unlock()
		return false
	}
	h.workspaces, h.workspacesSaid = slices.Clone(list), true
	h.mu.Unlock()
	return true
}

func (h *Conn) WorkspacesCopy() []Workspace {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.workspaces)
}

// WorkspaceByID is h's workspace of that id.
func (h *Conn) WorkspaceByID(id string) (Workspace, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.workspaces {
		if w.id == id {
			return w, true
		}
	}
	return Workspace{}, false
}

// KeepWorkspace lists w at once (one it just made), in place of the one of its id: the runtime's next push says it too.
func (h *Conn) KeepWorkspace(w Workspace) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.workspaces {
		if h.workspaces[i].id == w.id {
			h.workspaces[i] = w
			return
		}
	}
	h.workspaces = append(h.workspaces, w)
}

// RemoveDeadline bounds a closed Agent's worktree.remove on a runtime engine.
const RemoveDeadline = 145 * time.Second

// DropWorkspace takes a workspace the runtime archived off its list at once: its next push says the same.
func (h *Conn) DropWorkspace(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.workspaces = slices.DeleteFunc(h.workspaces, func(w Workspace) bool { return w.id == id })
}

// RetitleWorkspace gives a workspace the title it was just renamed to, until the runtime's next push says it.
func (h *Conn) RetitleWorkspace(id, title string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.workspaces {
		if h.workspaces[i].id == id {
			h.workspaces[i].title = title
		}
	}
}

// ListsWorkspaces reports whether the runtime has pushed its list on this connection.
func (h *Conn) ListsWorkspaces() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.workspacesSaid
}

// HasSpaceID reports whether any session currently listed on h belongs to space id.
func (h *Conn) HasSpaceID(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.sessions, func(s proto.Session) bool { return s.SpaceID == id })
}

// WorkspaceSessions are the ids of h's sessions in workspace id, sorted.
func (h *Conn) WorkspaceSessions(id string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, s := range h.sessions {
		if s.WorkspaceID == id {
			out = append(out, s.SessionID)
		}
	}
	slices.Sort(out)
	return out
}

// WorkspaceAtWork reports whether one of h's sessions in workspace id may still be writing in it.
func (h *Conn) WorkspaceAtWork(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.sessions, func(s proto.Session) bool {
		return s.WorkspaceID == id && (s.Starting || len(s.Background) > 0 || !slices.Contains([]string{proto.StatusIdle, proto.StatusDone, proto.StatusOffline}, s.Status))
	})
}

// WorkspaceLive reports whether one of h's sessions in workspace id is running (any state but offline).
func (h *Conn) WorkspaceLive(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.sessions, func(s proto.Session) bool { return s.WorkspaceID == id && s.Status != proto.StatusOffline })
}

// OwnedWorktreeAt is h's workspace whose folder is dir: a worktree h made (owned), which it removes with the workspace.
func (h *Conn) OwnedWorktreeAt(dir string) (Workspace, bool) {
	if h == nil || !h.MakesWorkspaces() {
		return Workspace{}, false
	}
	d := realPath(filepath.Clean(dir))
	for _, w := range h.WorkspacesCopy() {
		if w.kind == WorkspaceWorktree && w.owned && realPath(w.cwd) == d {
			return w, true
		}
	}
	return Workspace{}, false
}
