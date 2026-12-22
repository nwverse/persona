package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) handOffMemory(ctx context.Context, t PlanTask, machine string) assembled {
	if s.memoryEntrySrc() == nil && s.memoryExtension == nil || s.visitorTodo(ctx, t.TodoID) != "" { // a visitor's Agent gets none
		return assembled{}
	}
	personal := machine != "" && machine == s.settings(ctx).MachineID
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "any", Machine: []string{machine}}}
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	if err != nil {
		s.logf("task %s: memory: %v", t.TodoID, err)
	}
	ext := s.memoryExtensionEntries(ctx, personal)
	rulesOn := memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	project := t.Project
	if rulesOn && strings.TrimSpace(project) == "" {
		dir := t.Cwd
		if dir == "" && t.WorkspaceResolved != nil {
			dir = t.WorkspaceResolved.Path // the prepared workspace is the directory the task actually runs in
		}
		project = ""
		if machine != "" && strings.TrimSpace(dir) != "" && s.knowledge != nil {
			project = memoryapp.UniqueProjectSlug(s.knowledge.ProjectSlugsForDir(ctx, machine, dir))
		}
	}
	t.Project = project
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: strings.TrimSpace(t.Title + "\n" + t.Prompt)}
	s.checkMemoryApplicability(ctx, &f, cmp.Or(t.Origin, t.Supervisor), "worker", t.Project)
	f.handoffRules = rulesOn
	if f.MemoryCheck && t.TodoID != "" {
		f.MemoryPlace = memoryapp.CurrentPlace(f.MemoryPlace[memoryapp.PlaceSystem], f.MemoryPlace[memoryapp.PlaceSpace], f.MemoryPlace[memoryapp.PlaceProject], t.TodoID)
	}
	if t.OwnerStarted && t.Parent == "" && len(t.MemoryTopic) > 0 {
		f.Topic, f.TopicKnown = t.MemoryTopic, true
	}
	a := s.assembleMemorySources(ctx, f, entries, ext, personal, recallMode())
	a.project = t.Project
	return a
}

func (s *Service) handOffMemoryContext(ctx context.Context, t PlanTask, machine string) (string, assembled) {
	a := s.handOffMemory(ctx, t, machine)
	if len(a.Entries) == 0 {
		return "", assembled{}
	}
	s.journalMemory(ctx, t.Supervisor, "worker", "handoff", a.Entries, a.project, t.TodoID)
	return s.renderMemoryEntries(ctx, a), a
}
func (s *Service) renderMemoryEntries(ctx context.Context, a assembled) string {
	return memoryapp.RenderEntries(a.Entries, answerLanguage(s.hello(ctx).Locale))
}

func (s *Service) noteHandOffMemory(ctx context.Context, todoID string, a assembled) {
	brief, ok := s.briefOfTodo(todoID)
	if todoID == "" || !ok {
		s.logf("task %s: memory: %d entries carried, no brief to note them in", todoID, len(a.Entries))
		return
	}
	ids, sensitive := memoryapp.EntryIDs(a.Entries), slices.Clone(a.Sensitive)
	if _, _, err := s.changeBrief(ctx, brief.ID, func(tb *taskBrief) bool {
		for i := len(tb.st.Log) - 1; i >= 0; i-- {
			if e := tb.st.Log[i]; e.Kind == briefEventMemory && e.Todo == todoID {
				if slices.Equal(e.Entries, ids) {
					return false
				}
				break
			}
		}
		tb.st.Log = append(tb.st.Log, BriefEvent{At: time.Now().UTC(), Kind: briefEventMemory, Todo: todoID, Entries: ids,
			SensitiveEntries: sensitive})
		return true
	}); err != nil {
		s.logf("task %s: memory: note in brief: %v", todoID, err)
	}
}
