package memorydream

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/wireids"
)

const reflectProjectsPerTick = 8

func (c *Component) reflectEnabled(ctx context.Context) bool {
	return ctx.Err() == nil && c.host.Binding(ctx).dreaming && !c.host.Hello(ctx).Assistant.Standby
}

// reflectProjects maintains the built-in project log. Each pass works against the current locked versions of a
// bounded number of projects. The existing owner switch also gates the final append.
func (c *Component) reflectProjects(ctx context.Context) {
	if !c.reflectEnabled(ctx) || !c.reflectMu.TryLock() {
		return
	}
	defer c.reflectMu.Unlock()
	knowledge := c.host.Knowledge()
	if knowledge == nil || !knowledge.Writable(ctx) {
		return
	}
	e, err := knowledge.Get(ctx)
	if err != nil || e == nil || e.Store == nil || e.Store.ReadOnly() {
		return
	}
	projects, err := e.Store.ProjectsContext(ctx)
	if err != nil || len(projects) == 0 {
		return
	}
	slices.SortFunc(projects, func(a, b *kb.Project) int { return cmp.Compare(a.Slug, b.Slug) })
	start := 0
	for start < len(projects) && projects[start].Slug <= c.reflectCursor {
		start++
	}
	for i := 0; i < min(len(projects), reflectProjectsPerTick); i++ {
		if !c.reflectEnabled(ctx) {
			return
		}
		p := projects[(start+i)%len(projects)]
		c.reflectCursor = p.Slug
		if p.Status == "ignored" || p.Status == "merged" {
			continue
		}
		err := e.UpdateProjectReflection(ctx, p.Slug, func(history []kb.ProjectMemoryRecord) []kb.ProjectMemoryRecord {
			if !c.reflectEnabled(ctx) {
				return nil
			}
			plan := planProjectReflection(p.Slug, history, time.Now().UTC())
			if !c.reflectEnabled(ctx) {
				return nil
			}
			return plan
		})
		if err != nil && ctx.Err() == nil {
			c.host.Logf("memory reflection: project %s: %v", p.Slug, err)
		}
	}
}

func reflectID(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return "reflect-" + hex.EncodeToString(h.Sum(nil)[:16])
}

func reflectText(text string) string { return strings.Join(strings.Fields(text), " ") }

// reflectHeads keeps the source records, including proposal receipts, separate from the supersedes projection.
func reflectHeads(history []kb.ProjectMemoryRecord) (map[string]kb.ProjectMemoryRecord, map[string]kb.ProjectMemoryRecord) {
	byID, successors := make(map[string]kb.ProjectMemoryRecord), make(map[string]kb.ProjectMemoryRecord)
	for _, r := range history {
		byID[r.ID] = r
		if r.SupersedesID != "" {
			successors[r.SupersedesID] = r
		}
	}
	for _, r := range history {
		if d, ok := legacyReflectDecision(r); ok {
			byID[d.ID] = d
			if next, hidden := successors[r.ID]; hidden {
				successors[d.ID] = next
			}
		}
	}
	return byID, successors
}

// Earlier project logs kept a decision on the outcome itself. Use the same synthetic ID that the existing
// project dispatch and retirement readers use, so an inline inference can be held without retiring its outcome.
func legacyReflectDecision(r kb.ProjectMemoryRecord) (kb.ProjectMemoryRecord, bool) {
	if (r.Type != "" && r.Type != kb.ProjectMemoryOutcome) || r.Decision == "" {
		return kb.ProjectMemoryRecord{}, false
	}
	r.Type, r.ID, r.Conclusion = kb.ProjectMemoryDecision, r.ID+":legacy-decision", ""
	if r.SupersedesID != "" {
		r.SupersedesID += ":legacy-decision"
	}
	return r, true
}

func ownerMemory(r kb.ProjectMemoryRecord) bool {
	return r.Origin == kb.OriginHuman || r.Verification == kb.ProjectMemoryOwner
}

func verifiedMemory(r kb.ProjectMemoryRecord) bool {
	return ownerMemory(r) || r.Verification == kb.ProjectMemoryAccepted
}

func memoryAuthority(r kb.ProjectMemoryRecord) int {
	if ownerMemory(r) {
		return 2
	}
	if verifiedMemory(r) {
		return 1
	}
	return 0
}

func gcState(r kb.ProjectMemoryRecord, now time.Time) assistantwire.MemoryReflectState {
	if kb.ProjectMemoryExpired(r, now) {
		return assistantwire.MemoryReflectStateRetired
	}
	if ownerMemory(r) || r.Type == kb.ProjectMemoryLesson || r.Decision != "" && verifiedMemory(r) {
		return ""
	}
	at, ok := kb.LessonLastSeen(r)
	if !ok || now.Sub(at) <= kb.LessonFresh {
		return ""
	}
	if !verifiedMemory(r) {
		return assistantwire.MemoryReflectStateDormant
	}
	if r.Type == "" || r.Type == kb.ProjectMemoryOutcome {
		return assistantwire.MemoryReflectStateStale
	}
	return ""
}

func reflectRetirement(project string, r kb.ProjectMemoryRecord, state assistantwire.MemoryReflectState, sources []string, now time.Time) kb.ProjectMemoryRecord {
	typ := kb.ProjectMemoryRetired
	if r.Type == kb.ProjectMemoryLesson {
		if state == assistantwire.MemoryReflectStateMerged {
			typ = kb.ProjectMemoryLessonMerged
		} else {
			typ = kb.ProjectMemoryLessonRetired
		}
	}
	return kb.ProjectMemoryRecord{ID: reflectID(project, string(state), r.ID), Type: typ, SupersedesID: r.ID,
		Origin: kb.OriginAgent, RecordedAt: now.Format(time.RFC3339Nano), ReflectState: state, ReflectSources: sources,
		Reason: "memory reflection: " + string(state)}
}

func planProjectReflection(project string, history []kb.ProjectMemoryRecord, now time.Time) []kb.ProjectMemoryRecord {
	byID, successors := reflectHeads(history)
	var live, out []kb.ProjectMemoryRecord
	for _, r := range history {
		if _, hidden := successors[r.ID]; hidden || r.ID == "" {
			continue
		}
		switch r.Type {
		case "", kb.ProjectMemoryOutcome, kb.ProjectMemoryDecision, kb.ProjectMemoryPitfall, kb.ProjectMemoryLesson:
			if state := gcState(r, now); state != "" && r.Type != kb.ProjectMemoryLesson {
				out = append(out, reflectRetirement(project, r, state, nil, now))
				continue
			}
			live = append(live, r)
			if decision, ok := legacyReflectDecision(r); ok {
				if _, hidden := successors[decision.ID]; !hidden {
					live = append(live, decision)
				}
			}
		}
	}
	merged, live := mergeProjectSummaries(project, live, now)
	out = append(out, merged...)
	slices.SortStableFunc(live, func(a, b kb.ProjectMemoryRecord) int { return cmp.Compare(a.RecordedAt, b.RecordedAt) })
	// Claim identity is the recorded question in this project. A changed answer to the same question is a
	// possible semantic conflict, even if the new version arrived later. A real supersedes link has already
	// removed its predecessor from live.
	claims := map[string][]kb.ProjectMemoryRecord{}
	var held []kb.ProjectMemoryRecord
	holds := map[string][]string{}
	for _, r := range live {
		if r.Type != kb.ProjectMemoryDecision || reflectText(r.Question) == "" || reflectText(r.Decision) == "" {
			continue
		}
		key := strings.ToLower(reflectText(r.Question))
		for _, old := range claims[key] {
			if reflectText(old.Decision) == reflectText(r.Decision) {
				continue
			}
			id := reflectID(project, kb.ProjectMemoryReflectConflict, old.ID, r.ID)
			if _, exists := byID[id]; !exists {
				out = append(out, kb.ProjectMemoryRecord{ID: id, Type: kb.ProjectMemoryReflectConflict,
					RecordedAt: now.Format(time.RFC3339Nano), ReflectSources: []string{old.ID, r.ID}})
			}
			if memoryAuthority(old) != memoryAuthority(r) {
				weak := r
				if memoryAuthority(r) > memoryAuthority(old) {
					weak = old
				}
				if len(holds[weak.ID]) == 0 {
					held = append(held, weak)
				}
				holds[weak.ID] = append(holds[weak.ID], id)
			}
		}
		claims[key] = append(claims[key], r)
	}
	for _, r := range held {
		out = append(out, reflectRetirement(project, r, assistantwire.MemoryReflectStateDormant, holds[r.ID], now))
	}
	for _, group := range groupedSOPs(live, now) {
		id := reflectID(append([]string{project, kb.ProjectMemoryReflectSkill}, group.ids...)...)
		if _, exists := byID[id]; !exists {
			out = append(out, kb.ProjectMemoryRecord{ID: id, Type: kb.ProjectMemoryReflectSkill,
				RecordedAt: now.Format(time.RFC3339Nano), ReflectSources: group.ids})
		}
	}
	return out
}

// mergeProjectSummaries preserves the original versions and records the union of their source references before
// retiring exact duplicates. Different scopes, trust, expiry, or different text never share a merge group.
func mergeProjectSummaries(project string, live []kb.ProjectMemoryRecord, now time.Time) ([]kb.ProjectMemoryRecord, []kb.ProjectMemoryRecord) {
	type key struct{ typ, kind, text, verification, origin, expires, procedure string }
	groups := map[key][]kb.ProjectMemoryRecord{}
	var order []key
	var retained, out []kb.ProjectMemoryRecord
	for _, r := range live {
		if (r.Type != "" && r.Type != kb.ProjectMemoryOutcome && r.Type != kb.ProjectMemoryLesson) || r.Decision != "" || ownerMemory(r) || reflectText(r.Conclusion) == "" {
			retained = append(retained, r)
			continue
		}
		typ := cmp.Or(r.Type, kb.ProjectMemoryOutcome)
		procedure := ""
		if r.SOP != nil {
			procedure = procedureKey(r.SOP.Procedure)
		}
		k := key{typ, r.Kind, reflectText(r.Conclusion), r.Verification, r.Origin, r.ExpiresAt, procedure}
		if len(groups[k]) == 0 {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	for _, k := range order {
		group := groups[k]
		keep := group[len(group)-1]
		if len(group) == 1 {
			retained = append(retained, keep)
			continue
		}
		// On a retry after a partially appended batch, the surviving merge version already names its inputs.
		merged := keep
		for _, r := range group[:len(group)-1] {
			merged.Links = union(merged.Links, r.Links...)
			merged.Sources = union(merged.Sources, r.Sources...)
			merged.Sources = union(merged.Sources, r.TodoID)
			merged.ReflectSources = union(merged.ReflectSources, r.ReflectSources...)
			merged.ReflectSources = union(merged.ReflectSources, r.ID)
			merged.SOP = kb.MergeReflectCases(merged.SOP, r.SOP)
			merged.Seen = max(merged.Seen, r.Seen)
			if r.FirstSeenAt != "" && (merged.FirstSeenAt == "" || r.FirstSeenAt < merged.FirstSeenAt) {
				merged.FirstSeenAt = r.FirstSeenAt
			}
		}
		if !slices.Equal(keep.ReflectSources, merged.ReflectSources) {
			merged.ReflectSources = union(merged.ReflectSources, keep.ID)
			merged.Sources = union(merged.Sources, keep.TodoID)
			if merged.Type == kb.ProjectMemoryLesson {
				merged.Seen = max(merged.Seen, len(merged.Sources))
			}
			merged.ID = reflectID(append([]string{project, "merge"}, merged.ReflectSources...)...)
			merged.SupersedesID = keep.ID
			out = append(out, merged)
		}
		for _, duplicate := range group[:len(group)-1] {
			out = append(out, reflectRetirement(project, duplicate, assistantwire.MemoryReflectStateMerged, []string{merged.ID}, now))
		}
		retained = append(retained, merged)
	}
	return out, retained
}

func union(values []string, incoming ...string) []string {
	out := slices.Clone(values)
	for _, value := range incoming {
		if value != "" && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func validSOPSource(r kb.ProjectMemoryRecord, now time.Time) bool {
	if r.Type != kb.ProjectMemoryLesson || r.SOP == nil || kb.LessonStale(r, now) || !ValidProcedure(r.SOP.Procedure) {
		return false
	}
	if r.SOP.OwnerRequested && ownerMemory(r) {
		return true
	}
	return r.Verification == kb.ProjectMemoryAccepted
}

func eligibleSOP(sop *assistantwire.MemoryReflectSOP) bool {
	if sop == nil {
		return false
	}
	if sop.OwnerRequested {
		return true
	}
	cases := map[string]bool{}
	for _, c := range sop.Cases {
		if _, err := time.Parse(time.RFC3339Nano, c.ReviewedAt); err == nil && c.TodoID != "" && c.Criterion != "" && c.Evidence != "" {
			cases[string(c.TodoID)] = true
		}
	}
	return len(cases) >= 3
}

type sopGroup struct {
	ids []string
	sop *assistantwire.MemoryReflectSOP
}

func procedureKey(p assistantwire.MemoryReflectProcedure) string {
	body, _ := json.Marshal(p)
	return string(body)
}

// groupedSOPs admits matching procedures within one project, even when the task retrospectives described the
// lesson in different words. A repeated task or repeated review contributes at most one verified case.
func groupedSOPs(live []kb.ProjectMemoryRecord, now time.Time) []*sopGroup {
	groups := map[string]*sopGroup{}
	var order []*sopGroup
	for _, r := range live {
		if !validSOPSource(r, now) {
			continue
		}
		sop := *r.SOP
		sop.OwnerRequested = sop.OwnerRequested && ownerMemory(r)
		key := procedureKey(sop.Procedure)
		group := groups[key]
		if group == nil {
			group = &sopGroup{}
			groups[key] = group
			order = append(order, group)
		}
		group.ids = append(group.ids, r.ID)
		group.sop = kb.MergeReflectCases(group.sop, &sop)
	}
	return slices.DeleteFunc(order, func(g *sopGroup) bool { return !eligibleSOP(g.sop) })
}

// ValidProcedure ensures every section is explicit. Empty permission lists are allowed for a procedure that needs
// no new grants; the proposal itself can never confer permissions.
func ValidProcedure(p assistantwire.MemoryReflectProcedure) bool {
	if len(p.Steps) == 0 || len(p.Steps) > 12 || len(p.Preconditions) == 0 || len(p.Exceptions) == 0 || p.Permissions == nil {
		return false
	}
	for _, field := range [][]string{p.Preconditions, p.Steps, p.Exceptions, p.Permissions, {p.Success, p.Rollback, p.Regression}} {
		if len(field) > 12 {
			return false
		}
		for _, text := range field {
			if strings.TrimSpace(text) == "" || len(text) > 2000 || lessonHasSecret(text) {
				return false
			}
		}
	}
	return true
}

// ProjectProposals resolves retained proposal references for the owner. Changed, expired or deleted versions cannot
// produce a new importable draft. The earlier snapshots are still available through the log's history.
func ProjectProposals(project string, history []kb.ProjectMemoryRecord, now time.Time) []assistantwire.MemoryReflectProposal {
	byID, successors := reflectHeads(history)
	out := []assistantwire.MemoryReflectProposal{}
	for _, r := range history {
		p := assistantwire.MemoryReflectProposal{ID: assistantwire.MemoryReflectProposalID(r.ID), Project: project, CreatedAt: r.RecordedAt, Status: assistantwire.MemoryReflectProposalStatusPending}
		switch r.Type {
		case kb.ProjectMemoryReflectConflict:
			p.Kind = assistantwire.MemoryReflectProposalKindConflict
		case kb.ProjectMemoryReflectSkill:
			p.Kind = assistantwire.MemoryReflectProposalKindSkill
		default:
			continue
		}
		if _, rejected := successors[r.ID]; rejected {
			p.Status = assistantwire.MemoryReflectProposalStatusRejected
		}
		for _, id := range r.ReflectSources {
			source, found := byID[id]
			next, changed := successors[id]
			heldForProposal := p.Kind == assistantwire.MemoryReflectProposalKindConflict && next.ReflectState == assistantwire.MemoryReflectStateDormant && slices.Contains(next.ReflectSources, r.ID)
			if !found || changed && !heldForProposal || kb.ProjectMemoryExpired(source, now) {
				if p.Status == assistantwire.MemoryReflectProposalStatusPending {
					p.Status = assistantwire.MemoryReflectProposalStatusObsolete
				}
			}
			if !found {
				continue
			}
			text := source.Conclusion
			if p.Kind == assistantwire.MemoryReflectProposalKindConflict {
				p.Claim, text = source.Question, source.Decision
			} else {
				p.Claim = source.Conclusion
				if validSOPSource(source, now) {
					sop := *source.SOP
					sop.OwnerRequested = sop.OwnerRequested && ownerMemory(source)
					p.Sop = kb.MergeReflectCases(p.Sop, &sop)
				} else if p.Status == assistantwire.MemoryReflectProposalStatusPending {
					p.Status = assistantwire.MemoryReflectProposalStatusObsolete
				}
			}
			p.Versions = append(p.Versions, assistantwire.MemoryReflectVersion{ID: assistantwire.MemoryReflectVersionID(id), Text: text, ObservedAt: source.RecordedAt,
				Verification: source.Verification, TodoID: wireids.TodoID(source.TodoID), Agent: source.Agent, Origin: source.Origin,
				Supersedes: assistantwire.MemoryReflectVersionID(source.SupersedesID), Links: source.Links})
		}
		if p.Kind == assistantwire.MemoryReflectProposalKindSkill && !eligibleSOP(p.Sop) && p.Status == assistantwire.MemoryReflectProposalStatusPending {
			p.Status = assistantwire.MemoryReflectProposalStatusObsolete
		}
		out = append(out, p)
	}
	slices.Reverse(out)
	return out
}
