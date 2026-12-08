package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// A dispatched task's first message carries the memory entries it may use (#13532, scene 3, docs/assistant/health.md
// "Memory by scene"): facts selected by the task's words and, with H3, the worker's applicable standing rules whole.
// Sensitive entries still require OwnerStarted and every category in the confirmed MemoryTopic; the to-do brief
// notes the carried ids once the start went through.

// handOffMemory is what task t, handed to machine, carries of the ledger and the memory extension's entries: entries
// for any executor that apply on machine, and personal ones (every one of the extension's) on the owner's own computer.
func (s *Service) handOffMemory(ctx context.Context, t PlanTask, machine string) assembled {
	if s.memoryEntrySrc() == nil && s.memoryExtension == nil {
		return assembled{}
	}
	personal := machine != "" && machine == s.settings(ctx).MachineID
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "any", Machine: []string{machine}}}
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	if err != nil {
		s.logf("task %s: memory: %v", t.TodoID, err)
	}
	ext := s.memoryExtensionEntries(ctx, personal)
	all, info := s.memorySources(ctx, entries, ext)
	if len(all) == 0 {
		return assembled{}
	}
	rulesOn := memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	t.Project = s.handoffProject(ctx, t, machine, rulesOn)
	f := assembleFor{Role: assembleHandOff, Query: strings.TrimSpace(t.Title + "\n" + t.Prompt)}
	s.checkMemoryApplicability(ctx, &f, t.Supervisor, "worker", t.Project)
	if f.MemoryCheck && t.TodoID != "" {
		f.MemoryPlace = memoryapp.CurrentPlace(f.MemoryPlace[memoryapp.PlaceSystem], f.MemoryPlace[memoryapp.PlaceSpace], f.MemoryPlace[memoryapp.PlaceProject], t.TodoID)
	}
	if t.OwnerStarted && t.Parent == "" && len(t.MemoryTopic) > 0 {
		f.Topic, f.TopicKnown = t.MemoryTopic, true
	}
	if !rulesOn {
		a := assembleEntries(all, f, info)
		a.project = t.Project
		return a
	}
	f.ExtensionStanding = ext.standingBudget(s.memoryExtensionStandingBytes(ctx))
	ruleIDs := make([]string, 0, len(ext.Entries))
	for _, e := range ext.Entries {
		if e.Standing {
			ruleIDs = append(ruleIDs, memoryExtensionIDPrefix+e.ID)
		}
	}
	rules, facts := memoryapp.PartitionHandoff(all, ruleIDs)
	rf := f
	rf.Role = assembleHandOffRules
	ra := assembleEntries(rules, rf, info)
	fa := assembleEntries(facts, f, info)
	return assembled{Entries: memoryapp.MergeHandoff(ra.Entries, fa.Entries), Sensitive: memoryapp.MergeIDs(ra.Sensitive, fa.Sensitive), project: t.Project}
}

// handoffProject keeps an explicit project; otherwise H3 resolves a unique directory match, failing open on none or several.
func (s *Service) handoffProject(ctx context.Context, t PlanTask, machine string, rulesOn bool) string {
	if p := strings.TrimSpace(t.Project); p != "" {
		return p
	}
	if !rulesOn || machine == "" || strings.TrimSpace(t.Cwd) == "" || s.knowledge == nil {
		return ""
	}
	return memoryapp.UniqueProjectSlug(s.knowledge.ProjectSlugsForDir(ctx, machine, t.Cwd))
}

// handOffMemoryContext is the context block of the entries task t carries to machine, empty when none, and the
// entries themselves: the caller notes them in the to-do's brief once the start went through (noteHandOffMemory).
func (s *Service) handOffMemoryContext(ctx context.Context, t PlanTask, machine string) (string, assembled) {
	a := s.handOffMemory(ctx, t, machine)
	if len(a.Entries) == 0 {
		return "", assembled{}
	}
	s.journalMemory(ctx, t.Supervisor, "worker", "handoff", a.Entries, a.project, t.TodoID)
	return s.renderMemoryEntries(ctx, a), a
}

// renderMemoryEntries is the context block of a's entries, in the answer language.
func (s *Service) renderMemoryEntries(ctx context.Context, a assembled) string {
	return memoryapp.RenderEntries(a.Entries, answerLanguage(s.hello(ctx).Locale))
}

// noteHandOffMemory writes into to-do todoID's brief which entries its first message carried, once the start went
// through, and once per set: a start tried again with the same entries notes nothing more. A to-do with no brief yet keeps no note (logged).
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
