package memoryapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisionScope is the current task and recipient binding verified by the manager.
type SupervisionScope struct {
	machine, space, project, task, role string
}

func NewSupervisionScope(machine, space, project, task, role string) SupervisionScope {
	return SupervisionScope{machine: machine, space: space, project: project, task: task, role: role}
}

func (s SupervisionScope) Space() string { return s.space }

func (s SupervisionScope) LedgerParams() proto.AssistantEntriesParams {
	filter := &proto.AssistantEntryScopeFilter{Machine: []string{s.machine}}
	if s.project != "" {
		filter.Project = []string{s.project}
	}
	return proto.AssistantEntriesParams{Scope: filter, Status: proto.AssistantEntryStatusActive, Limit: 100}
}

func (s SupervisionScope) Assembly(scene Scene, query string, now time.Time, lang string, activeTask func(string) bool) Assembly {
	return NewAssembly(scene.ForTask(), RoleRecall, query).
		WithSource(s.space, true, nil, false).
		WithMemory(true, CurrentPlace(SystemPersona, s.space, s.project, s.task), s.role == "main", s.role, now, lang, activeTask)
}

// SupervisionEntries filters original projections before a renderer can attach provenance
// or rewrite an extension executor. Unknown release and source information grant nothing.
func (s SupervisionScope) SupervisionEntries(ledger []proto.AssistantEntry, ext []Entry, f Assembly, tagged, decisionsOnly bool, ledgerUse, extUse func(proto.AssistantEntry) sceneuse.InfoUse, rule func(sceneuse.InfoUse, sceneuse.Scene) sceneuse.UsageRule) []proto.AssistantEntry {
	var authorities, relevant []proto.AssistantEntry
	consider := func(e proto.AssistantEntry, u sceneuse.InfoUse, authority bool) {
		if e.ID == "" || e.Text == "" || e.Status != proto.AssistantEntryStatusActive ||
			!e.ExpiresAt.IsZero() && !f.memoryNow.Before(e.ExpiresAt) ||
			e.OriginSpace != s.space || u.SourceTrack != s.space || !u.Known ||
			rule(u, sceneuse.SceneSourceTrack) != sceneuse.UsageAllow ||
			!located(e.Where, f.memoryPlace, f.memoryMain, f.scene.params.Projects, false) ||
			!whoAllows(e.Who, s.role) || !whenAllows(e.When, f.memoryNow, f.memoryTodoClosed) {
			return
		}
		if authority {
			authorities = append(authorities, e)
		} else if !decisionsOnly && EntryRelevant(e, f.query) {
			relevant = append(relevant, e)
		}
	}
	if s.role != "worker" {
		for _, e := range slices.Backward(ledger) {
			verified := e.By == "user" && e.Trust == "user_verbatim"
			decision := verified && e.Type == proto.AssistantEntryTypeDecision && e.Decision != nil && len(e.Decision.Selected) > 0
			authority := verified && e.Type == proto.AssistantEntryTypeRule || decision && EntryRelevant(e, f.query)
			if e.Scope.Executor != "assistant" && (e.Scope.Executor != "system" || !decision) ||
				e.Scope.Personal && !decision ||
				len(e.Scope.Machine) > 0 && !slices.Contains(e.Scope.Machine, s.machine) ||
				len(e.Scope.Project) > 0 && (s.project == "" || !slices.Contains(e.Scope.Project, s.project)) {
				continue
			}
			consider(e, ledgerUse(e), authority)
		}
	}
	if !tagged || decisionsOnly {
		return append(authorities, relevant...)
	}
	for _, raw := range slices.Backward(ext) {
		if !f.scene.Includes(raw) {
			continue
		}
		e := raw.Assistant(f.memoryLang)
		u := extUse(e)
		if e.Scope.Personal || s.role == "worker" && (rule(u, sceneuse.SceneHandOff) > sceneuse.UsageRelevant || !s.workerRelease(e)) {
			continue
		}
		consider(e, u, false)
	}
	return append(authorities, relevant...)
}

func (s SupervisionScope) workerRelease(e proto.AssistantEntry) bool {
	if e.Who == nil || e.Who.Mode != proto.AssistantEntryApplicabilityLimited || !slices.Contains(e.Who.Executors, "worker") ||
		e.Where == nil || e.Where.Mode != proto.AssistantEntryApplicabilityLimited {
		return false
	}
	return slices.ContainsFunc(e.Where.Places, func(p proto.AssistantEntryPlace) bool {
		id := strings.TrimSpace(string(p.ID))
		return id != "" && (p.Kind == proto.AssistantEntryPlaceTask && id == s.task ||
			p.Kind == proto.AssistantEntryPlaceProject && id == s.project)
	})
}
