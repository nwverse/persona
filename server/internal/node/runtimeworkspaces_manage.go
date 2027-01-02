package node

// Renaming and deleting an engine runtime's workspaces (#6297; docs/integrations/runtimes.md "Workspaces"; Paseo:
// docs/integrations/paseo.md "Spaces and workspaces"): a workspace's title (worktree.rename), the space its sessions
// are grouped in (space.rename: Paseo's project), and a worktree the runtime made, deleted the way a terminal host's is
// (worktree.delete: a preview the user confirms with its token, then a reconciliation that trusts only the runtime's
// list and the disk), the runtime archiving it (workspace.archive). The runtime removes such a folder whatever is in
// it (Paseo forces it), so what the user confirmed is checked here first: the changes the preview showed, the sessions
// the archive ends, the checkout's identity. Its branch stays unless the user asked for it to go (and git agrees).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// workspaceRenameTimeout bounds workspace.rename, within the 20 s the hub gives space.rename and the 30 s of
// worktree/rename.
var workspaceRenameTimeout = 15 * time.Second

// runtimeRemoveDeadline bounds a closed Agent's worktree.remove on a runtime engine, the checks and the runtime's
// archive together: at least as long as the runtime waits for the archive itself (the Paseo bridge gives Paseo 135 s,
// integrations/paseo/lib/bridge.js ARCHIVE_WAIT, for a worktree removal of up to 2 minutes), inside the 150 s the hub
// gives worktree/remove, as runtimeWorktreeDeadline is for a confirmed worktree.delete. A node that gave up first said
// "no answer" while Paseo went on to remove the folder, and the branch stayed (#8135).

// dropWorkspace takes a workspace the runtime archived off its list at once: its next push says the same.

// retitleWorkspace gives a workspace the title it was just renamed to, until the runtime's next push says it.

// listsWorkspaces: the runtime has said its list on this connection (runtime.workspaces), so a workspace missing from
// it is gone, not unheard of yet.

// workspaceSessions are the ids of h's sessions in workspace id, sorted.

// workspaceAtWork: one of h's sessions in workspace id may still be writing in it: starting, working, waiting for the
// user, running background tasks, or in a state the runtime does not say. A finished foreground turn alone does
// not mean that its shell commands or delegated agents have stopped writing.

// workspaceLive: one of h's sessions in workspace id is running (any state but stopped), which archiving the
// workspace would end.

// ownedWorktreeAt is h's workspace whose folder is dir: a worktree h made (owned), which it removes with the
// workspace. h may be nil (the runtime away): none.

// runtimeRenameWorkspace is worktree.rename of runtime h's workspace: its title. Its branch, folder and sessions keep
// their names.
func (n *Node) runtimeRenameWorkspace(ctx context.Context, h *runtimeowner.Conn, id, name string) error {
	if _, ok := h.WorkspaceByID(id); !ok {
		return composerError(ctx, "runtime_workspace_missing", i18n.Args{"engine": h.Label()})
	}
	cctx, cancel := context.WithTimeout(ctx, workspaceRenameTimeout)
	defer cancel()
	var res struct {
		Workspace *runtimeowner.Workspace `json:"workspace"`
	}
	if err := h.Peer().Call(cctx, "workspace.rename", map[string]any{"workspace_id": id, "title": name}, &res); err != nil {
		return runtimeErr(h, err)
	}
	if res.Workspace != nil {
		if w := runtimehost.CleanWorkspaces([]runtimeowner.Workspace{*res.Workspace}); len(w) == 1 && w[0].ID() == id {
			h.KeepWorkspace(w[0])
			return nil
		}
	}
	h.RetitleWorkspace(id, name)
	return nil
}

// runtimeSpace is the engine runtime a space id is one of: the space its sessions are grouped in (Paseo's project), or
// one of its workspaces, which names the space it is in (Android names a session's space by its workspace_id). space
// is the space's own id; h is nil when no engine runtime has it.
func (n *Node) runtimeSpace(id string) (h *runtimeowner.Conn, space string) {
	if id == "" {
		return nil, ""
	}
	runtimes, _ := n.catalogRuntimes()
	for _, h := range runtimes {
		for _, w := range h.WorkspacesCopy() {
			if w.SpaceID() != "" && (w.SpaceID() == id || w.ID() == id) {
				return h, w.SpaceID()
			}
		}
		if h.HasSpaceID(id) {
			return h, id
		}
	}
	return nil, ""
}

// runtimeRenameSpace is space.rename of runtime h's space: the name its sessions show, which the runtime answers
// (what the hub keys pins and to-do links by).
func (n *Node) runtimeRenameSpace(ctx context.Context, h *runtimeowner.Conn, space, name string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, workspaceRenameTimeout)
	defer cancel()
	var res struct {
		SpaceName string `json:"space_name"`
	}
	if err := h.Peer().Call(cctx, "workspace.rename", map[string]any{"space_id": space, "title": name}, &res); err != nil {
		return "", runtimeErr(h, err)
	}
	return firstOf(strings.TrimSpace(res.SpaceName), name), nil
}

// runtimeWorkspaceDeletion is what a preview of deleting a runtime's worktree binds, besides the checkout's identity and
// its changes (composerDeletion's pathInfo, gitInfo and dirtyState).
type runtimeWorkspaceDeletion struct {
	kind      string // the engine (paseo)
	instance  string // the runtime process that listed it
	workspace runtimeowner.Workspace
	sessions  string // its sessions, which the archive ends: one started since the preview is another confirmation
	branch    string
	common    string // the repository's git common directory, where a branch the user lets go is deleted
}

// inspectRuntimeDeletion reads what deleting runtime h's workspace id would do: only a worktree the runtime made, as
// its own checkout's top level (never a main checkout, a folder, or a worktree someone else made, which the runtime
// would only archive and leave on the disk), with its changes counted, and nothing at work in it (runtimeAtWork).
func (n *Node) inspectRuntimeDeletion(ctx context.Context, h *runtimeowner.Conn, kind, id string) (*runtimeWorkspaceDeletion, localws.WorktreeDeleteSnapshot, error) {
	var zero localws.WorktreeDeleteSnapshot
	w, ok := h.WorkspaceByID(id)
	if !ok {
		return nil, zero, localws.ComposerError(ctx, "preview_stale")
	}
	engine := i18n.Args{"engine": h.Label()}
	switch {
	case w.Kind() == runtimeowner.WorkspaceCheckout:
		return nil, zero, localws.ComposerError(ctx, "main_checkout")
	case w.Kind() != runtimeowner.WorkspaceWorktree:
		return nil, zero, localws.ComposerError(ctx, "runtime_folder_kept", engine)
	case !w.Owned():
		return nil, zero, localws.ComposerError(ctx, "runtime_not_owned", engine)
	}
	path := w.Cwd()
	if err := runtimeWorktreeTop(ctx, h, path); err != nil {
		return nil, zero, err
	}
	if err := n.runtimeAtWork(ctx, h, w); err != nil {
		return nil, zero, err
	}
	snap, err := localws.InspectWorktreeDeletion(ctx, path, false)
	if err != nil {
		return nil, zero, err
	}
	branch, err := git(ctx, path, "branch", "--show-current")
	if err != nil {
		return nil, zero, err
	}
	common, err := localws.AbsGit(ctx, path, "--git-common-dir")
	if err != nil {
		return nil, zero, err
	}
	instance := h.Facts().Hello().Instance
	target := &runtimeWorkspaceDeletion{kind: kind, instance: instance, workspace: w,
		sessions: strings.Join(h.WorkspaceSessions(id), "\n"), branch: strings.TrimSpace(branch), common: common}
	return target, snap, nil
}

// runtimeWorktreeTop says why path, the folder of a worktree runtime h lists, is not a worktree's top level to delete
// (nil when it is): the folder is gone, git no longer knows it as a worktree (its record in the repository pruned), or
// it is a folder inside one.
func runtimeWorktreeTop(ctx context.Context, h *runtimeowner.Conn, path string) error {
	args := i18n.Args{"engine": h.Label(), "path": path}
	if _, err := os.Stat(path); err != nil {
		return composerError(ctx, "runtime_folder_gone", args)
	}
	top, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return composerError(ctx, "runtime_git_gone", args)
	}
	if realPath(strings.TrimSpace(top)) != realPath(path) {
		return composerError(ctx, "runtime_not_toplevel", args)
	}
	return nil
}

// runtimeAtWork refuses deleting runtime workspace w while work in it could be lost: one of its sessions still at
// work (workspaceAtWork), or an Agent of any engine running in its folder (a herdr one that went there).
func (n *Node) runtimeAtWork(ctx context.Context, h *runtimeowner.Conn, w runtimeowner.Workspace) error {
	if h.WorkspaceAtWork(w.ID()) || n.agentRunsIn(w.Cwd()) {
		return composerError(ctx, "runtime_busy", i18n.Args{"engine": h.Label()})
	}
	return nil
}

// sameRuntimeDeletion: nothing a preview showed has changed since: the same runtime process lists the same workspace
// (its identity: a new title or a moved branch name is still it) with the same sessions, and the checkout is the same
// one, on the same branch, with the same changes.
func sameRuntimeDeletion(x *runtimeWorkspaceDeletion, xSnap localws.WorktreeDeleteSnapshot, y *runtimeWorkspaceDeletion, ySnap localws.WorktreeDeleteSnapshot) bool {
	return x != nil && y != nil && x.kind == y.kind && x.instance == y.instance && sameRuntimeWorkspace(x.workspace, y.workspace) &&
		x.sessions == y.sessions && x.branch == y.branch && x.common == y.common &&
		xSnap.SameCheckout(ySnap)
}

// sameRuntimeWorkspace: a and b are the same workspace of the runtime's: id, folder, kind, the runtime's ownership and
// repository. Its title, its space's name and the branch the runtime last said are labels.
func sameRuntimeWorkspace(a, b runtimeowner.Workspace) bool {
	return a.ID() == b.ID() && a.Cwd() == b.Cwd() && a.Kind() == b.Kind() && a.Owned() == b.Owned() && a.RepoRoot() == b.RepoRoot()
}

// runtimeWorktreeDelete is worktree.delete of an engine runtime's worktree, the way a terminal host's is: a preview
// (its token), a confirmation that has to match it (and force for changes it showed), then the runtime archives the
// workspace, which removes the worktree; reconcile only reads. Closing (close_only: archiving a workspace and keeping
// its folder) is left to the runtime's own app.
func (n *Node) runtimeWorktreeDelete(ctx context.Context, kind, id string, in workspaceDeletionInput) (any, error) {
	if in.CloseOnly {
		return nil, localws.ComposerError(ctx, "close_unsupported")
	}
	ws := n.localWorkspace()
	var prior *localws.DeletePreviewEntry
	var priorTarget *runtimeWorkspaceDeletion
	if !in.Preview {
		var dispatched bool
		prior, dispatched = ws.LookupDeletePreview(in.Token)
		var ok bool
		if prior != nil {
			priorTarget, ok = prior.Payload().(*runtimeWorkspaceDeletion)
		}
		if prior == nil || !ok || priorTarget == nil || priorTarget.kind != kind || priorTarget.workspace.ID() != id {
			return nil, localws.ComposerError(ctx, "preview_required")
		}
		if in.Reconcile { // read only, whether or not the runtime is connected now
			return n.reconcileRuntimeDeletion(priorTarget), nil
		}
		if dispatched {
			return nil, localws.ComposerError(ctx, "delete_dispatched")
		}
	}
	h, _, err := n.worktreeRuntime(ctx, kind)
	if err != nil {
		return nil, err
	}
	// One deadline for the checks and the runtime's archive together, inside the hub's 150 s.
	ctx, cancel := context.WithTimeout(ctx, runtimeWorktreeDeadline)
	defer cancel()
	target, snap, err := n.inspectRuntimeDeletion(ctx, h, kind, id)
	if err != nil {
		return nil, err
	}
	if err := ws.GuardBackendDeletion(n.catalogDir(target.workspace.Cwd())); err != nil {
		return nil, err
	}
	dirty := snap.Dirty()
	if in.Preview {
		token, err := ws.RememberDeletePreview(snap, "", target)
		if err != nil {
			return nil, err
		}
		return proto.WorktreeDeletePreview{WorkspaceID: proto.PaneWorkspaceID(id), Kind: proto.WorktreeDeletePreviewKind(kind), HostID: "local", InstanceID: proto.WorktreeInstanceID(target.instance),
			Path: n.catalogDir(target.workspace.Cwd()), Branch: target.branch, Dirty: dirty, PreviewToken: token}, nil
	}
	if !ws.PreviewFresh(prior) || !sameRuntimeDeletion(priorTarget, prior.Snapshot(), target, snap) {
		return nil, localws.ComposerError(ctx, "preview_stale")
	}
	if dirty > 0 && !in.Force {
		return nil, localws.ComposerError(ctx, "dirty")
	}
	if err := ws.ClaimDeleteDispatch(ctx, prior); err != nil {
		return nil, err
	}

	err = h.Peer().Call(ctx, "workspace.archive", map[string]any{"workspace_id": id}, nil)
	if err != nil {
		if result := n.reconcileRuntimeDeletion(priorTarget); result.Removed {
			return result, nil
		}
		if !runtimeextras.IsRPCError(err) || ctx.Err() != nil {
			// No answer: whether the runtime archived anything is not known; reconcile tells.
			return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: proto.WorktreeDeleteResultStateUnknown}, nil
		}
		return nil, runtimeErr(h, err)
	}
	h.DropWorkspace(id)
	result := n.reconcileRuntimeDeletion(priorTarget)
	if result.Removed && in.DeleteBranch && priorTarget.branch != "" {
		_, err = git(ctx, priorTarget.common, "branch", "-d", priorTarget.branch)
		result.BranchDeleted = err == nil
	}
	return result, nil
}

// runtimeAgentWorktreeRemove is worktree.remove of a closed Agent's own worktree (#6115) on a runtime engine, after
// worktreeRemove's checks (one of Persona's, no Agent in its folder, changes and an unmerged branch only with force):
// the worktree workspace the runtime made at st.Path, archived through the runtime, which removes the folder. As Delete
// worktree, never while a session in the workspace is running (the archive would end it; the closed Agent leaves the
// runtime's list a moment after, and the clients try again meanwhile). Its branch goes after the folder, when asked.
func (n *Node) runtimeAgentWorktreeRemove(ctx context.Context, h *runtimeowner.Conn, st proto.WorktreeStatus, deleteBranch, force bool) (proto.WorktreeRemoved, error) {
	var res proto.WorktreeRemoved
	w, ok := h.OwnedWorktreeAt(st.Path)
	if !ok {
		return res, sessionexec.Refusal("not_our_worktree", "this folder is not a worktree Persona made", nil)
	}
	if h.WorkspaceLive(w.ID()) || n.agentRunsIn(st.Path) {
		return res, sessionexec.Refusal("worktree_in_use", "an agent still runs in this worktree", nil)
	}
	if err := h.Peer().Call(ctx, "workspace.archive", map[string]any{"workspace_id": w.ID()}, nil); err != nil {
		if runtimeextras.IsRPCError(err) && ctx.Err() == nil {
			return res, sessionexec.Refusal("worktree_failed", runtimeErr(h, err).Error(), nil) // the runtime's own words
		}
		// No answer: whether the runtime archived it is not known.
		return res, sessionexec.Refusal("worktree_failed", composerError(ctx, "runtime_remove_unanswered", i18n.Args{"engine": h.Label()}).Error(), nil)
	}
	h.DropWorkspace(w.ID())
	if _, err := os.Lstat(st.Path); !os.IsNotExist(err) { // the runtime archived it but kept the folder
		return res, sessionexec.Refusal("worktree_failed", composerError(ctx, "runtime_folder_left",
			i18n.Args{"engine": h.Label(), "path": st.Path}).Error(), nil)
	}
	res.Removed = true
	if deleteBranch && st.Branch != "" {
		flag := "-d"
		if force {
			flag = "-D"
		}
		if _, err := git(ctx, st.Root, "branch", flag, st.Branch); err != nil {
			return res, sessionexec.Refusal("worktree_failed", localws.GitFailure(err), map[string]any{"removed": true})
		}
		res.BranchDeleted = true
	}
	return res, nil
}

// reconcileRuntimeDeletion says what became of a runtime worktree a confirmed deletion was sent for: removed once the
// runtime connected now no longer lists it (having said its list) and its folder is gone; present while it lists it;
// unknown otherwise (the runtime away, or archived with its folder left on the disk).
func (n *Node) reconcileRuntimeDeletion(target *runtimeWorkspaceDeletion) proto.WorktreeDeleteResult {
	result := proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(target.workspace.ID()), State: proto.WorktreeDeleteResultStateUnknown}
	h, _, ok := n.runtimeEngine(target.kind)
	if !ok || h == nil || !h.MakesWorkspaces() || !h.ListsWorkspaces() {
		return result
	}
	if _, listed := h.WorkspaceByID(target.workspace.ID()); listed {
		result.State = proto.WorktreeDeleteResultStatePresent
		return result
	}
	if _, err := os.Lstat(filepath.Clean(target.workspace.Cwd())); !os.IsNotExist(err) {
		return result
	}
	result.Removed, result.State = true, proto.WorktreeDeleteResultStateRemoved
	return result
}
