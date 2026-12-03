package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// These reasons go to the supervisor's prompt.
const (
	whyReviewParked     = "任务已停泊，交主管验收"            // i18n-ignore: supervisor prompt
	whyReviewReadonly   = "当前任务为只读"                // i18n-ignore: supervisor prompt
	whyReviewResearch   = "当前任务为调研模式（research）"    // i18n-ignore: supervisor prompt
	whyReviewCoordinate = "当前任务为协调模式（coordinate）"  // i18n-ignore: supervisor prompt
	whyReviewLoop       = "任务 Agent 有活跃的 /loop"    // i18n-ignore: supervisor prompt
	whyReviewUnknown    = "无法核实任务绑定的 Agent 和工作树"   // i18n-ignore: supervisor prompt
	whyReviewMain       = "任务在仓库的主工作区，无法归属未提交改动"   // i18n-ignore: supervisor prompt
	whyReviewNoOwner    = "该工作树没有可核实的任务独占归属"       // i18n-ignore: supervisor prompt
	whyReviewShared     = "其他活跃会话或未结束任务也使用此工作树"    // i18n-ignore: supervisor prompt
	whyReviewMoved      = "本轮评审绑定的 Worker 或工作树已变更" // i18n-ignore: supervisor prompt
	whyReviewDisabled   = "自动代码审查已关闭"              // i18n-ignore: supervisor prompt
	whyReviewSkip       = "已跳过自动代码审查："             // i18n-ignore: supervisor prompt
)

// autoReviewTarget finds the worker whose Git tree the task can account for.
// Inspect every current worker for a loop and the target node's whole inventory
// for other sessions. A verified directory alone says nothing about ownership.
func (s *Service) autoReviewTarget(ctx context.Context, t Todo) (proto.Session, string) {
	if t.Supervision.state(t) == reviewParked {
		return proto.Session{}, whyReviewParked
	}
	p, i, err := s.currentPlanAssignment(ctx, t)
	if err != nil || p.State != planStarted {
		return proto.Session{}, whyReviewNoOwner
	}
	task := p.Tasks[i]
	if task.Readonly {
		return proto.Session{}, whyReviewReadonly
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	switch brief.WorkModeNow {
	case assistantwire.WorkModeResearch:
		return proto.Session{}, whyReviewResearch
	case assistantwire.WorkModeCoordinate:
		return proto.Session{}, whyReviewCoordinate
	}
	lists := machineSessions{}
	agents := s.taskAgentsIn(ctx, t, lists)
	gone := supersededAgents(t, agents)
	for _, c := range currentTaskAgents(agents, gone) {
		if c.Loop != nil {
			return proto.Session{}, whyReviewLoop
		}
	}
	if !taskAgentsSettledCurrent(t, agents, gone) {
		return proto.Session{}, whyReviewUnknown
	}
	c := pickTaskAgent(currentTaskAgents(agents, gone))
	key := s.taskDirKey(ctx, c.MachineID)
	root := key(c.Worktree)
	if c.MachineID == "" || c.SessionID == "" || !proto.NodeAbs(c.RepoRoot) || !proto.NodeAbs(c.Worktree) ||
		!nodePathWithin(key(cmp.Or(c.WorkspaceCwd, c.Cwd)), root) {
		return proto.Session{}, whyReviewUnknown
	}
	// RepoRoot can come from the runtime's project grouping. Ask Git on the
	// node to distinguish a linked tree from the repository's main checkout.
	qctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var git proto.WorktreeStatus
	if err := s.call(qctx, c.MachineID, "worktree.status", map[string]string{"cwd": c.Worktree}, &git); err != nil || key(git.Path) != root {
		return proto.Session{}, whyReviewUnknown
	}
	if !git.Worktree {
		return proto.Session{}, whyReviewMain
	}
	if !proto.NodeAbs(git.Root) || key(git.Root) == root {
		return proto.Session{}, whyReviewUnknown
	}
	w := task.WorkspaceResolved
	machine := s.effectiveBoardMachine(c.MachineID)
	if w == nil || task.Workspace == nil || w.Shared || !proto.NodeAbs(w.Path) || s.effectiveBoardMachine(w.Machine) != machine {
		return proto.Session{}, whyReviewNoOwner
	}
	bound := key(w.Path)
	// The node can report the same root through the session's original cwd alias.
	matches := bound == root || bound == key(c.Cwd) && key(c.WorkspaceCwd) == root
	prepared := task.Workspace.Mode == workspaceNew && (w.Created || w.Reused) && matches
	if task.usesPreparedWorkspace() {
		prepared = prepared || slices.ContainsFunc(w.Repositories, func(repo BackendLaunchRepository) bool {
			return key(repo.AbsolutePath) == root && repo.ResolvedCommit != ""
		})
	}
	if !prepared {
		s.tasks.mu.Lock()
		claim := s.tasks.workspaceClaims[machine+"\x00"+bound]
		s.tasks.mu.Unlock()
		if !matches || task.Workspace.Mode != workspaceExisting || task.WorkspaceInferred || claim != t.ID {
			return proto.Session{}, whyReviewNoOwner
		}
	}
	list, ok := lists[c.MachineID]
	if !ok || list.err != nil {
		return proto.Session{}, whyReviewUnknown
	}
	if s.reviewTreeOccupied(ctx, t.ID, c, bound, list.list) {
		return proto.Session{}, whyReviewShared
	}
	return c, ""
}

// Check the machine's current sessions and task bindings against the physical
// tree. A peer's known Git root distinguishes nested independent worktrees too.
func (s *Service) reviewTreeOccupied(ctx context.Context, todoID string, worker proto.Session, bound string, list []proto.Session) bool {
	key := s.taskDirKey(ctx, worker.MachineID)
	root := key(worker.Worktree)
	var nested []string
	for _, row := range list {
		if dir := key(row.Worktree); dir != root && nodePathWithin(dir, root) {
			nested = append(nested, dir)
		}
	}
	usesPath := func(path string) bool {
		dir := key(path)
		return (nodePathWithin(dir, root) || nodePathWithin(dir, bound)) && !slices.ContainsFunc(nested, func(other string) bool {
			return nodePathWithin(dir, other)
		})
	}
	usesTree := func(row proto.Session) bool {
		if proto.NodeAbs(row.Worktree) {
			return key(row.Worktree) == root
		}
		return usesPath(cmp.Or(row.WorkspaceCwd, row.Cwd))
	}
	for _, other := range list {
		if other.SessionID == worker.SessionID || (other.Status == proto.StatusOffline || other.Status == proto.StatusInterrupted) &&
			!other.Starting && !other.BackgroundWorking && other.Loop == nil {
			continue
		}
		if usesTree(other) {
			return true
		}
	}
	machine := s.effectiveBoardMachine(worker.MachineID)
	s.tasks.mu.Lock()
	for claim, owner := range s.tasks.workspaceClaims {
		if dir, ok := strings.CutPrefix(claim, machine+"\x00"); ok && owner != todoID && usesPath(dir) {
			s.tasks.mu.Unlock()
			return true
		}
	}
	s.tasks.mu.Unlock()
	for _, other := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.ID != todoID && t.DoneAt == nil }) {
		for _, link := range other.Agents {
			if !link.active() || s.effectiveBoardMachine(link.MachineID) != machine {
				continue
			}
			if row, ok := findListedSession(list, link.SessionID); ok {
				if usesTree(row) {
					return true
				}
			} else if usesPath(link.Cwd) {
				return true
			}
		}
	}
	return false
}

// A run stays tied to its reviewed worker and source tree across a restart.
func (s *Service) autoReviewSource(ctx context.Context, t Todo, run AutoReview) (proto.Session, string) {
	if !s.reviewConfig(ctx).On() {
		return proto.Session{}, whyReviewDisabled
	}
	c, why := s.autoReviewTarget(ctx, t)
	if why == "" && (c.SessionID != run.workerSessionID || c.MachineID != run.MachineID || proto.NodeKey(c.Worktree) != proto.NodeKey(run.Cwd)) {
		why = whyReviewMoved
	}
	return c, why
}
