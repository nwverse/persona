package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	pathgate "github.com/nwverse/persona/server/internal/node/secgate/paths"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func init() {
	nodeRPC(repository.MethodReclaimSharedStore, localRPC((*localws.Service).ReclaimSharedStorage))
	nodeRPC(repository.MethodReclaimOwnedWorktree, localRPC((*localws.Service).ReclaimOwnedWorktree))
	nodeRPC(taskworkspace.LocalSourceMethod, localRPC((*localws.Service).WorkspaceLocalSource))
	nodeRPC(proto.MethodMachineGitStorage, localRPC((*localws.Service).MachineGitStorage))
	nodeRPC("worktree.reclaim", localRPC((*localws.Service).WorktreeReclaimRPC))
	nodeRPC("workspace.naming.resolve", localRPC((*localws.Service).ResolveWorkspaceNaming))
	nodeRPC(proto.MethodWorktreeReadTracked, localRPC((*localws.Service).WorktreeReadTracked))
	nodeRPC(repository.MethodRepoMirrorEnsure, localRPC((*localws.Service).RepoMirrorEnsureRPC))
	nodeRPC(repository.MethodRepoMirrorStatus, localRPC((*localws.Service).RepoMirrorStatusRPC))
	nodeRPC(repository.MethodRepoMirrorRemove, localRPC((*localws.Service).RepoMirrorRemoveRPC))
	nodeRPC(repository.MethodRepoMirrorRemoveConfirmed, localRPC((*localws.Service).RepoMirrorRemoveConfirmedRPC))
}

func localRPC[P, R any](call func(*localws.Service, context.Context, P) (R, error)) func(*Node, context.Context, P) (R, error) {
	return func(n *Node, ctx context.Context, p P) (R, error) { return call(n.localWorkspace(), ctx, p) }
}

var processCwdsIn = localws.ProcessCwdInside

func (n *Node) localWorkspace() *localws.Service {
	wd, err := n.workRoots.Dir(n.home, n.dir)
	legTW, legRepos := n.workRoots.LegacyControls(n.home, n.dir)
	return localws.New(&n.workspaceState, n.home, n.dir, n.logger, n.sessionScope != nil,
		n.workspacePathGuard(), workspaceSessionObserver{n}, workspaceWorktreeOps{n}).
		WithWorkDirResolved(wd, err, legTW, legRepos).WithProcessBusy(processCwdsIn).
		WithSessionStarter(workspaceSessionStarter{n}).
		WithLaunchEvidence(runtimeLaunchSource{n}, launchRecordSource{n}, codexStopSource{n}, stoppedReason)
}

type workspacePathGuard struct {
	pathgate.Guard
	n *Node
}

func (n *Node) workspacePathGuard() workspacePathGuard {
	return workspacePathGuard{Guard: n.pathGuard(), n: n}
}
func (h workspacePathGuard) SessionScopeAllows(path string) bool { return h.n.sessionScopeAllows(path) }
func (h workspacePathGuard) GuardAgentDirectory(ctx context.Context, path string) error {
	return h.n.guardAgentDirectory(ctx, path)
}
func (h workspacePathGuard) GuardRepoPath(root, path string) error {
	return gitopsDeps{n: h.n}.GuardRepoPath(root, path)
}
func (h workspacePathGuard) GitIdentity(ctx context.Context, path string) (proto.RepositoryIdentity, error) {
	return gitopsService(h.n).GitIdentity(ctx, path)
}

type workspaceSessionObserver struct{ n *Node }

func (h workspaceSessionObserver) AgentRunningIn(path string) (string, string, bool) {
	return h.n.agentRunningIn(path)
}
func (h workspaceSessionObserver) WorkspacePaneCwds() []string {
	var paths []string
	for _, layout := range h.n.panes.View().Layouts() {
		for pane := range layout.Panes() {
			if pane.PaneID != "" {
				paths = append(paths, pane.Cwd, pane.ForegroundCwd)
			}
		}
	}
	return paths
}
func (h workspaceSessionObserver) WorkspaceAgent(at string) (string, string) {
	id, _, name := h.n.workspaceAgent(at)
	return id, name
}
func (h workspaceSessionObserver) Refresh(ctx context.Context) error {
	return h.n.RefreshHostInventory(ctx, true)
}
func (h workspaceSessionObserver) RuntimeSessions() []proto.Session {
	return h.n.runtimes.AppendSessions(nil)
}
func (h workspaceSessionObserver) Sessions(ctx context.Context, refreshAgents bool) []proto.Session {
	return h.n.sessionList(ctx, refreshAgents)
}
func (h workspaceSessionObserver) AgentCwd(ctx context.Context, id, pane string) (string, bool) {
	a, live := h.n.agent(id)
	if !live || a.PaneID != pane {
		return "", false
	}
	return h.n.backendAgentCwd(ctx, a, true), true
}

type workspaceWorktreeOps struct{ n *Node }

func (h workspaceWorktreeOps) LocalStatus(ctx context.Context, path string) (proto.WorktreeStatus, error) {
	return h.n.worktreeStatusOn(ctx, "", path, nil, false)
}
func (h workspaceWorktreeOps) RemoveWorktree(ctx context.Context, path string) (proto.WorktreeRemoved, error) {
	return h.n.worktreeRemove(ctx, "", path, false, false)
}
func (h workspaceWorktreeOps) WorktreeOpened(ctx context.Context, engine host.Host, c *host.Created) {
	h.n.reclaimer().MarkWorktreeShell(ctx, engine, c)
	_ = h.n.refreshHosts(ctx, engine)
}

type workspaceSessionStarter struct{ n *Node }

// Keep the complete session.start reply for the caller as raw JSON. Receipt checks need only the session.
func (h workspaceSessionStarter) StartSession(ctx context.Context, params json.RawMessage) (*proto.Session, json.RawMessage, error) {
	var p sessionStartParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, fmt.Errorf("bad params: %w", err)
	}
	if b := localws.LaunchFrom(ctx); b != nil && !b.TaskDispatch() && (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher)) {
		return nil, nil, sessionexec.Refusal("backend_workspace_unsupported", "Desktop launchers are unsupported for non-task backend workspaces.", nil)
	}
	ctx, release, err := h.n.prepareSessionStart(ctx, "session.start", &p, params)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	out, err := h.n.startSession(ctx, "session.start", p)
	if err != nil {
		return nil, nil, err
	}
	reply, _ := out.(map[string]any)
	session, _ := reply["session"].(*proto.Session)
	raw, err := json.Marshal(out)
	return session, raw, err
}

func (n *Node) backendGitCall(ctx context.Context, verb string, params json.RawMessage) (any, error) {
	method := "git." + verb
	// The git.backend.<verb> call has already passed handleMethod's shared admission, and BackendGit holds the
	// workspace lock. Look the registered git.<verb> handler up directly instead of re-entering dispatch.
	if fn, ok := n.methods().request(method); ok {
		return fn(ctx, params)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

type runtimeSessionPort struct {
	n *Node
	h *runtimeowner.Conn
}

func (r *runtimeSessionPort) StopFacts(id string) (row proto.Session, rowOK, listed, closed bool, cause proto.StopCause, hasCause bool) {
	if r == nil || r.h == nil {
		return row, false, false, false, cause, false
	}
	return r.h.StopFacts(id)
}

func (r *runtimeSessionPort) ConfirmClosed(ctx context.Context, id string) (closed, notFound, sameOwner, listed bool, row proto.Session, held bool, err error) {
	if r == nil || r.h == nil || r.h.Peer() == nil {
		return false, false, false, false, proto.Session{}, false, nil
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
	defer cancel()
	var page struct {
		Closed bool `json:"closed"`
	}
	err = r.h.Peer().Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
	row, listed = r.h.Row(id)
	owner, _, _ := r.n.runtimes.Belongs(id)
	held = r.n.runtimeSessionLocallyHeld(id)
	closed = err == nil && page.Closed
	notFound = runtimeextras.RPCCode(err) == codeNotFound
	sameOwner = owner == r.h
	return closed, notFound, sameOwner, listed, row, held, err
}

type runtimeLaunchSource struct{ n *Node }

func (s runtimeLaunchSource) OwnersByPrefix(prefix string) []localws.RuntimeSession {
	conns := s.n.runtimes.ListedByPrefix(prefix)
	out := make([]localws.RuntimeSession, 0, len(conns))
	for _, h := range conns {
		if h == nil {
			out = append(out, nil)
			continue
		}
		out = append(out, &runtimeSessionPort{s.n, h})
	}
	return out
}

func (s runtimeLaunchSource) Held(id string) bool {
	return s.n.runtimeSessionLocallyHeld(id)
}
func (s runtimeLaunchSource) AgentLive(id string) bool {
	_, live := s.n.agent(id)
	return live
}
func (s runtimeLaunchSource) CompanionStarting(id string) bool {
	_, starting := s.n.companionStarting(id)
	return starting
}
func (s runtimeLaunchSource) PendingByPrefix(prefix string) bool {
	_, pending := s.n.runtimes.UnlistedRuntimeByPrefix(prefix)
	return pending
}
func (s runtimeLaunchSource) Route(id string) (localws.RuntimeSession, bool, bool) {
	h, _, known := s.n.runtimes.Belongs(id)
	runtimeID := runtimeowner.SessionID(id)
	if h == nil {
		return nil, known, runtimeID
	}
	return &runtimeSessionPort{s.n, h}, known, runtimeID
}

type launchRecordSource struct{ n *Node }

func (s launchRecordSource) RefreshForLaunch(ctx context.Context) error {
	if err := s.n.RefreshHostInventory(ctx, true); err != nil && !errors.Is(err, scan.ErrNoHost) {
		return err
	}
	return nil
}
func (s launchRecordSource) SwitchingUnderWay(id string) bool {
	return s.n.switching().UnderWay(id)
}
func (s launchRecordSource) StateStamp(id string) localws.LaunchStateStamp {
	if s.n.state == nil {
		return localws.LaunchStateStamp{}
	}
	st, ok := s.n.state.Get(id)
	return localws.NewLaunchStateStamp(ok, st.Cwd(), st.StartedAt(), st.StopCause(), st.StopCauseAt())
}
func (s launchRecordSource) StartingHoldAfter(id string, at int64) bool {
	return s.n.startingSessionHoldAfter(id, at)
}
func (s launchRecordSource) WithinStartWindow(id string, at int64) bool {
	return s.n.withinStartWindowAfter(id, at)
}
func (s launchRecordSource) UnlistedSession(id string) (RecordsLoaded, starting bool, transcript string, desktop bool) {
	RecordsLoaded = s.n.RecordsLoaded()
	if !RecordsLoaded {
		return false, false, "", false
	}
	starting = s.n.StartingSession(id)
	if starting {
		return true, true, "", false
	}
	transcript = s.n.runtimes.TranscriptOf(id)
	if transcript != "" {
		return true, false, transcript, false
	}
	desktop = s.n.desktopSession(id)
	return true, false, "", desktop
}
func (s launchRecordSource) SessionFileCwd(id string) (string, error) {
	f, err := s.n.file(id)
	if err != nil {
		return "", err
	}
	s.n.refresh(id, f)
	return f.Meta().Cwd, nil
}

func (s launchRecordSource) NotFoundReason(id string, err error) string {
	if missing := (noTranscript{}); errors.As(err, &missing) {
		return s.n.readReason(id, missing.id)
	}
	return ""
}

type codexStopSource struct{ n *Node }

func (s codexStopSource) CodexLoaded(id string) bool {
	return s.n.codexLoaded(id)
}
func (s codexStopSource) UnlistedCodex(id string) (bool, string, bool) {
	src, ok := s.n.codexPool.Source(id)
	if !ok || src.Path() == "" {
		return ok, "", false
	}
	return true, metaOf(src.Home(), src.Path()).cwd, s.n.codexRolloutFresh(src.Path())
}

func (n *Node) codexRolloutFresh(path string) bool {
	if info, err := os.Stat(path); path != "" && err == nil {
		m := n.meta(path, info)
		return localws.FreshOpenTurn(m.turnOpen, m.turnClosed, m.turnActivityAt, time.Now(), codexFreshWorking)
	}
	return false
}

func (s codexStopSource) AppServerActive(id string) bool {
	n := s.n
	if n.codexPool == nil {
		return false
	}
	src, known := n.codexPool.Source(id)
	if n.codexBlocked(id) || !known {
		return n.codexBlocked(id)
	}
	return n.codexPool.ServerActive(src)
}

func (s codexStopSource) StopProof(ctx context.Context, id string, idleDaemon bool, stopAt int64, inWindow bool) bool {
	n := s.n
	if n.state == nil || n.codexPool == nil || !n.RecordsLoaded() {
		return false
	}
	clear := func(ctx context.Context) bool {
		if !idleDaemon {
			return n.stopBaseClear(ctx, id, inWindow)
		}
		return !n.switching().UnderWay(id) && !n.startingSessionHoldAfter(id, stopAt) && !n.withinStartWindowAfter(id, stopAt) &&
			!n.resumePending(id) && !n.uncertainResumes.Settling(id, time.Now()) && !s.AppServerActive(id)
	}
	observe := func(ctx context.Context, fn func(context.Context) bool) bool {
		return n.execution().ObserveIdle(ctx, id, fn)
	}
	records := launchRecordSource{n}
	return localws.RunStableStopProof(ctx, observe, func() localws.LaunchStateStamp { return records.StateStamp(id) }, clear, records.RefreshForLaunch, func(ctx context.Context) bool {
		src, ok := n.codexPool.Source(id)
		if !ok || !rolloutUUID(src.Thread()) || src.Home() == "" || !n.codexPool.MatchesSourceID(id, src) ||
			n.codexRolloutFresh(src.Path()) || codexAppOriginIn(src, nil) && n.codexDesktopConflict(src, true, nil) {
			return false
		}
		if !idleDaemon {
			return n.codexThreadUnheld(ctx, id, src)
		}
		if src.Path() == "" || n.runtimes.HoldsNativeThread(id, src.Thread()) || n.codexWriterLockHeldIn(src, nil) {
			return false
		}
		ready := n.codexPool.ReadyHome(src.Home())
		if !ready {
			return false
		}
		if n.takeovers.writers != nil {
			writers, err := n.takeovers.writers(src)
			return err == nil && len(writers) == 0
		}
		hostproc.InvalidateProcSnapshot()
		open, complete := n.codexOpenNow(src.Path(), true)
		return !open && complete
	})
}
