package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/duphints"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func planRepositoryReferences(t PlanTask) (map[string]bool, error) {
	return repository.PlanReferences(t.Title + "\n" + t.Goal + "\n" + t.Prompt)
}

func (s *Service) previewPlanParents(ctx context.Context, machine, self string, tasks []PlanTask) (string, error) {
	return dispatchmatch.PreviewPlanParents(len(tasks),
		func(i int) (string, string, string) { return tasks[i].ReuseTodo, tasks[i].Continues, tasks[i].PartOf },
		func(i int) (map[string]bool, error) { return planRepositoryReferences(tasks[i]) },
		s.models().PlanLaunchHints(ctx, func() bool {
			row, ok := s.nodeSession(machine, self)
			ctx := context.WithValue(ctx, callerSpaceSnapshotKey{}, callerSpaceSnapshot{machine, self, row, ok})
			if _, known := s.callerSpaceKnown(ctx, machine, self, false); !known || !s.extensionDiscoveryScope(ctx, machine, self) {
				return false
			}
			if s.callerRestrictions(ctx, s.canonical(machine), self) != (callerRestrictions{}) {
				return false
			}
			_, err := s.toolVisibilityRefusal(ctx, machine, self, "machines_list", true)
			return err == nil
		}, func(i int) (string, string, string, string) {
			t := &tasks[i]
			return placementrank.NormalizeAutoMachine(t.Machine), t.Runtime, t.Channel, t.Launcher
		}),
		func(refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error {
			return s.findPlanParents(ctx, machine, self, tasks, refs, needsLinks, result)
		})
}

func (b *todoBook) planParentCandidates(currentID, self string, isLeader bool, recentSince time.Time) (book map[string]Todo, owned []string, recent []Todo, openAgents map[[2]string]bool, latestDone map[[2]string]time.Time) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PlanParentCandidates(b.todos, b.activeBySession, currentID, self, isLeader, recentSince)
}

func (s *Service) findPlanParents(ctx context.Context, machine, self string, tasks []PlanTask, refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error {
	if self == "" {
		return nil
	}
	now, wantParents := time.Now(), slices.ContainsFunc(refs, func(r map[string]bool) bool { return r != nil })
	current, _ := s.todoOfSession(ctx, machine, self)
	isHost, isLeader := s.hostDirs(ctx), s.supervisionRoleOf(ctx, self).IsLeader()
	book, matchIDs, recentTodos, openAgents, latestDone := s.todos.planParentCandidates(current.ID, self, isLeader, now.Add(-dispatchRecentClose))
	var request *briefs.BriefRequest
	var selected map[string]bool
	var batch map[string]*briefs.Entry
	if wantParents {
		if request = s.briefOrigin(ctx, machine, self).Request; request != nil && request.MessageID != "" && request.Conversation != "" {
			links := s.briefLinksWith(nil)
			selected = records.ConversationTodos(matchIDs, current.ID, request.Conversation, links.Of(), links.Convs())
			var err error
			if batch, err = s.tbriefs.Batch(ctx, s, links.Of(), selected); err != nil {
				return err
			}
		}
	}
	parents, recList := todobook.ParentPreviewRecords(ctx, book, recentTodos, s.stages().All)
	return dispatchmatch.RunParentPreview(len(tasks), refs, dispatchmatch.NewParentPreviewHost(
		wantParents, needsLinks, current.ID, matchIDs, parents,
		func(id string) string { return book[id].Title },
		func(id string) bool { return book[id].DoneAt != nil },
		func(id string) []string { l, _ := s.savedPlanRepositoryLinks(ctx, id); return l },
		func(id string) string {
			if id == current.ID {
				return "Source session is bound to this open task."
			}
			if selected[id] {
				if brief, ok := s.tbriefs.From(s, id, batch); ok && brief.Request != nil && brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID {
					return "Task brief cites the same owner message."
				}
			}
			return ""
		},
		func(i int, root string) bool { return slices.Contains(cleanIDs(tasks[i].After), root) },
		func(i int, id string) (bool, bool) {
			t := book[id]
			return duphints.SimilarTodoTitle(dupTask(tasks[i]), todobook.DuplicateTodo(&t), isHost)
		},
		recList,
		func(ids []string) (map[string]bool, error) {
			v, err := s.todoVerdictsReadFor(ctx, ids, nil, nil, func(p sceneuse.TrackPolicy) bool { return p.DeniesMainRead() })
			out := make(map[string]bool, len(v))
			for id, verdict := range v {
				out[id] = verdict == todoShown
			}
			return out, err
		},
		func() []dispatchmatch.RecentWorkerTask {
			out := make([]dispatchmatch.RecentWorkerTask, len(tasks))
			for i, t := range tasks {
				mode, dir := dispatchmatch.EffectiveWorkspaceDir(t.Cwd, t.Workspace)
				agy := ""
				if t.AgyMode != nil {
					agy = *t.AgyMode
				}
				bc, err := t.BoundaryConstraints.Normalize()
				if err != nil {
					continue
				}
				var tier *assistantwire.ModelTier
				if strings.TrimSpace(t.Tier) != "" {
					if _, rt, found, err := s.models().RolePolicy(ctx, t.Tier); err == nil && found {
						tier = &rt
					}
				}
				out[i] = dispatchmatch.NewRecentWorkerTask(placementrank.NormalizeAutoMachine(t.Machine), dir, mode, t.ReuseTodo, t.Continues).
					WithLifecycle(t.Role, t.TaskType, t.OwnerStep, t.Pool, agy, len(cleanIDs(t.After)), t.RolePipeline != nil && t.RolePipeline.Enabled, t.DelegatedReadScopes != nil).
					WithExecution(t.Readonly, t.Runtime, t.Launcher, t.Channel, t.Model, t.Host, t.Permission, t.Capability, bc).
					WithPlacement(t.PlacementConstraints).WithTier(t.Tier, tier)
			}
			return out
		},
		func() dispatchmatch.RecentWorkerProbe {
			devs, hubID, callerSpace := s.devices(ctx), s.settings(ctx).MachineID, s.agentCallerSpace(ctx, machine, self)
			return dispatchmatch.NewRecentWorkerProbe(openAgents, latestDone,
				func(mid string) (Device, bool) {
					if d, ok := machineNamed(devs, mid); ok {
						return d, true
					}
					return machineNamed(devs, s.canonical(mid))
				},
				func(d Device) bool { return d.Kind == "local" || d.ID == hubID },
				func(mid string) []proto.Session { l, _ := s.sessions(ctx, mid); return l }, sessionNamesID,
				func(d Device, sess proto.Session) bool {
					ts := runSpace(sess)
					if ts != "" && ts != callerSpace && s.trackPolicy(ctx, ts).DeniesMainRead() {
						return false
					}
					if ts != callerSpace && !s.custodyAuthorize(ctx, machine, self, d.ID, sess.SessionID, ts, custody.ActionSend()).Allows() {
						return false
					}
					return s.outboundGate().WorkspaceSend(ctx, machine, self, d.ID, sess.SessionID) &&
						s.externalSessionRefusal(ctx, self, d, sess) == nil && s.leadTakeAllowed(ctx, self, d, sess) == nil
				},
				func(mid, sid string) *proto.BoundaryConstraints { return s.sessionBoundaryConstraints(ctx, mid, sid) },
				contextFull, stoppedAgent, isHost, func(a, b string) bool { return s.samePlanScopeMachine(ctx, a, b) })
		},
		func() time.Time { return now }, dispatchRecentClose,
	), result)
}

// checkPlanRepositoryDuplicateWarnings records repository links already bound to open to-dos as non-blocking
// receipt hints. It never refuses a plan for sharing a link; malformed or credential-bearing URLs are input
// validation errors and still returned.
func (s *Service) checkPlanRepositoryDuplicateWarnings(ctx context.Context, tasks []PlanTask, skip map[int]bool) ([]string, error) {
	return s.scanPlanRepositoryDuplicates(ctx, tasks, skip)
}

func (s *Service) scanPlanRepositoryDuplicates(ctx context.Context, tasks []PlanTask, skip map[int]bool) ([]string, error) {
	return todobook.RepositoryWarnings(len(tasks), skip, func(i int) todobook.RepositoryTask {
		t := &tasks[i]
		return todobook.NewRepositoryTask(t.Title, t.Continues, t.ReuseTodo, t.Skipped, &t.RepositoryDuplicateWarnings)
	}, func(i int) (map[string]bool, error) { return planRepositoryReferences(tasks[i]) }, func() []Todo { return s.todos.openWork(true) }, func(id string) ([]string, error) { return s.savedPlanRepositoryLinks(ctx, id) }, s.logf)
}

func (s *Service) savedPlanRepositoryLinks(ctx context.Context, id string) ([]string, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, errors.New("repository links are unavailable")
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read repository links for to-do %s: %w", id, err)
	}
	var links []string
	for _, repo := range set.Repositories {
		for _, link := range repo.Links {
			links = append(links, link.CanonicalURL)
		}
	}
	return links, nil
}
