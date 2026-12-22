package memoryread

import (
	"context"
	"slices"
	"strings"
	"time"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func recordKind(kind wire.MemoryRecordKind) wire.MemoryRecordKind {
	switch kind {
	case wire.MemoryRecordNote, wire.MemoryRecordFact, wire.MemoryRecordPreference, wire.MemoryRecordFeedback,
		wire.MemoryRecordRule, wire.MemoryRecordDecision, wire.MemoryRecordExperience, wire.MemoryRecordLesson:
		return kind
	}
	return wire.MemoryRecordUnknown
}

func recordStatus(status wire.MemoryRecordStatus) wire.MemoryRecordStatus {
	switch status {
	case wire.MemoryRecordSaved, wire.MemoryRecordActive, wire.MemoryRecordPublished, wire.MemoryRecordSuperseded,
		wire.MemoryRecordExpired, wire.MemoryRecordWrong, wire.MemoryRecordStale:
		return status
	}
	return wire.MemoryRecordUnknownStatus
}

func (p recordView) readFiles(ctx context.Context, q recordQuery, c *recordCollection) error {
	var res struct {
		Files []struct {
			memoryFileWire
			Card *wire.MemoryCard `json:"card,omitempty"`
		} `json:"files"`
		RevisionDelete bool `json:"supports_revision_delete"`
	}
	op := map[string]any{"op": "list", "space": q.space, "cards": true, "record_projection": true}
	if err := p.Memory(ctx, op, &res); err != nil {
		return err
	}
	for _, f := range res.Files {
		if f.Name == "" || f.Name == memoryIndexFile || !strings.HasSuffix(f.Name, ".md") || strings.ContainsAny(f.Name, "/\\\x00") || q.key != nil && f.Name != q.key.ID {
			continue
		}
		description, category := memoryFrontmatter(f.Content)
		row := wire.MemoryRecord{Kind: wire.MemoryRecordNote, Status: wire.MemoryRecordSaved,
			Title: strings.NewReplacer("-", " ", "_", " ").Replace(strings.TrimSuffix(f.Name, ".md")),
			Text:  f.Content, Description: description, Category: category, UpdatedAt: f.UpdatedAt,
			Scope:  wire.MemoryRecordScope{Kind: wire.MemoryScopeSpace},
			Source: wire.MemoryRecordSource{Location: f.Name}}
		if f.Card != nil {
			row.Title, row.Text, row.Description, row.Category = f.Card.Title, f.Card.Body, f.Card.Description, f.Card.Category
			row.Revision = f.Card.Revision
			if row.Revision != "" {
				row.Actions.Correct = wire.MemoryCorrectEdit
				if res.RevisionDelete {
					row.Actions.Forget = wire.MemoryForgetFile
				}
			}
		}
		if kind := recordKind(wire.MemoryRecordKind(row.Category)); kind != wire.MemoryRecordUnknown {
			row.Kind = kind
		}
		c.add(recordKey{Source: wire.MemorySourceFile, Space: q.space, ID: f.Name}, row)
	}
	return nil
}

func ledgerProjects(e proto.AssistantEntry) []wire.MemoryRecordRef {
	var refs []wire.MemoryRecordRef
	add := func(id, name string) {
		if id != "" && !slices.ContainsFunc(refs, func(ref wire.MemoryRecordRef) bool { return string(ref.ID) == id }) {
			if name == "" {
				name = id
			}
			refs = append(refs, wire.MemoryRecordRef{ID: wire.MemoryRecordRefID(id), Name: name})
		}
	}
	for _, id := range e.Scope.Project {
		add(id, "")
	}
	if e.Where != nil {
		reincluded := func(id string) bool {
			return slices.ContainsFunc(e.Where.Reincluded, func(place proto.AssistantEntryPlace) bool {
				return place.Kind == proto.AssistantEntryPlaceProject && string(place.ID) == id
			})
		}
		for _, place := range e.Where.Places {
			if place.Kind == proto.AssistantEntryPlaceProject {
				add(string(place.ID), place.Name)
			}
		}
		for _, place := range e.Where.Reincluded {
			if place.Kind == proto.AssistantEntryPlaceProject {
				add(string(place.ID), place.Name)
			}
		}
		refs = slices.DeleteFunc(refs, func(ref wire.MemoryRecordRef) bool {
			return !reincluded(string(ref.ID)) && slices.ContainsFunc(e.Where.Excluded, func(place proto.AssistantEntryPlace) bool {
				return place.Kind == proto.AssistantEntryPlaceProject && string(place.ID) == string(ref.ID)
			})
		})
	}
	return refs
}

func projectLedgerEntry(e proto.AssistantEntry) wire.MemoryRecord {
	row := wire.MemoryRecord{
		Kind: recordKind(wire.MemoryRecordKind(e.Type)), Status: recordStatus(wire.MemoryRecordStatus(e.Status)),
		Text: e.Text, UpdatedAt: e.At, Revision: string(e.ID),
		Scope: wire.MemoryRecordScope{Kind: wire.MemoryScopeSpace, Projects: ledgerProjects(e), Machines: e.Scope.Machine,
			Executor: e.Scope.Executor, Personal: e.Scope.Personal, Where: e.Where, Who: e.Who, When: e.When},
		Source: wire.MemoryRecordSource{Quote: e.Quote, Location: e.Source.File},
	}
	if e.Rule != nil {
		row.Source.Name = e.Rule.Rulebook
	}
	if e.Fact != nil {
		row.Source.Name = e.Fact.Book
	}
	switch {
	case len(row.Scope.Projects) != 0:
		row.Scope.Kind = wire.MemoryScopeProject
	case len(e.Scope.Machine) != 0 || e.Scope.Personal || e.Scope.Executor != "" && e.Scope.Executor != "any" ||
		e.Where != nil || e.Who != nil || e.When != nil:
		row.Scope.Kind = wire.MemoryScopeLimited
	}
	if e.Status == proto.AssistantEntryStatusActive && e.Rule == nil && e.Fact == nil && e.ExtID == "" {
		row.Actions.Correct = wire.MemoryCorrectMarkWrong
	}
	return row
}

func (p recordView) readLedger(ctx context.Context, q recordQuery, c *recordCollection) error {
	params := proto.AssistantEntriesParams{Status: proto.AssistantEntryStatusAll, Limit: 200}
	switch q.status {
	case wire.MemoryRecordCurrent:
		params.Status = proto.AssistantEntryStatusActive
	case wire.MemoryRecordActive, wire.MemoryRecordSuperseded, wire.MemoryRecordExpired, wire.MemoryRecordWrong:
		params.Status = proto.AssistantEntryStatus(q.status)
	}
	if kind := proto.AssistantEntryType(q.kind); kind.Valid() {
		params.Type = kind
	}
	id := ""
	if q.key != nil {
		id = q.key.ID
	}
	for {
		page, err := p.ListMemoryRecords(ctx, params, q.space, id)
		if err != nil {
			return err
		}
		var refs [][2]string
		for _, e := range page.Entries {
			if e.OriginSpace == q.space && e.Source.Machine != "" && e.Source.Session != "" {
				refs = append(refs, [2]string{e.Source.Machine, e.Source.Session})
			}
		}
		spaces, err := p.SourceConversationSpaces(ctx, refs)
		if err != nil {
			return err
		}
		for _, e := range page.Entries {
			// The storage query filters before pagination. Recheck the
			// partition here before accepting a row from any adapter.
			if e.OriginSpace != q.space || id != "" && id != string(e.ID) {
				continue
			}
			// A conversation can be assigned to a private space after a
			// ledger entry was recorded. Its text and quote follow that
			// boundary, including when the conversation cannot be resolved.
			if e.Source.Session != "" {
				if space, known := spaces[[2]string{e.Source.Machine, e.Source.Session}]; !known || space != q.space {
					continue
				}
			}
			row := projectLedgerEntry(e)
			if q.key != nil && e.Source.Machine != "" && e.Source.Session != "" &&
				p.ConversationInSpace(ctx, q.space, e.Source.Machine, e.Source.Session) {
				row.Source.Machine, row.Source.Session, row.Source.Message = e.Source.Machine, e.Source.Session, e.Source.Message
			}
			c.add(recordKey{Source: wire.MemorySourceLedger, Space: q.space, ID: string(e.ID)}, row)
		}
		if !page.HasMore || len(page.Entries) == 0 || id != "" {
			return nil
		}
		if page.After == "" || page.After == params.After {
			return errRecordUnavailable
		}
		params.After = page.After
	}
}

func (p recordView) readKnowledge(ctx context.Context, q recordQuery, c *recordCollection) {
	e, err := p.Knowledge(ctx)
	if err != nil || e == nil {
		c.addUnavailable(wire.MemorySourceKnowledge)
		return
	}
	c.engine = e
	project := q.project
	if q.key != nil {
		switch q.key.Source {
		case wire.MemorySourceProjectLesson, wire.MemorySourceProjectMemory:
			project = q.key.Container
		case wire.MemorySourceAgentNote:
			if q.key.Container == kb.KindProject {
				project = q.key.ID
			}
		}
	}
	projects, err := e.Store.ProjectsContext(ctx)
	if err != nil {
		c.addUnavailable(wire.MemorySourceKnowledge)
		return
	}
	writable := p.KnowledgeWritable(ctx) && !e.Store.ReadOnly()
	for _, v := range projects {
		if ctx.Err() != nil {
			return
		}
		sensitive, _ := kb.SensitivityOfTagging(v.Tagging)
		// Shared KB records do not carry origin-space coordinates. Keep
		// sensitive entities out of this main-space projection.
		if sensitive || v.Status == "ignored" || v.Status == "merged" || kb.SafeID(v.Slug) != v.Slug {
			continue
		}
		c.projects[wire.MemoryRecordRefID(v.Slug)] = v.Name
		if project != "" && v.Slug != project {
			continue
		}
		if q.wants(wire.MemorySourceProjectMemory) {
			p.readProjectMemory(ctx, e, v, writable && v.Mode != "reference-only", q, c)
		}
		if q.wants(wire.MemorySourceProjectLesson) {
			p.readProjectLessons(ctx, e, v, writable && v.Mode != "reference-only", q, c)
		}
	}
	if q.wants(wire.MemorySourceAgentNote) {
		p.readNotes(ctx, e, q, c)
	}
}

func projectRecordScope(project *kb.Project) wire.MemoryRecordScope {
	return wire.MemoryRecordScope{Kind: wire.MemoryScopeProject, Projects: []wire.MemoryRecordRef{{ID: wire.MemoryRecordRefID(project.Slug), Name: project.Name}}}
}

func projectRecordSource(p *kb.Project) wire.MemoryRecordSource {
	return wire.MemoryRecordSource{Name: p.Name, Location: kb.KindProject + "/" + p.Slug + "/memory.jsonl", KBKind: kb.KindProject, KBID: wire.KBEntityID(p.Slug)}
}

func (p recordView) readProjectMemory(ctx context.Context, e *kb.Engine, project *kb.Project, writable bool, q recordQuery, c *recordCollection) {
	entries, err := e.ProjectMemoryForView(project.Slug)
	if err != nil {
		c.addUnavailable(wire.MemorySourceProjectMemory)
		return
	}
	for _, v := range entries {
		if q.key != nil && q.key.ID != v.ID {
			continue
		}
		kind := wire.MemoryRecordExperience
		if v.Kind == kb.ProjectMemoryDecision {
			kind = wire.MemoryRecordDecision
		}
		at, _ := time.Parse(time.RFC3339Nano, v.RecordedAt)
		row := wire.MemoryRecord{Kind: kind, Status: wire.MemoryRecordActive, Text: v.Text, Category: v.Kind,
			UpdatedAt: at, Revision: v.ID, Scope: projectRecordScope(project), Source: projectRecordSource(project)}
		if writable {
			row.Actions.Forget = wire.MemoryForgetRetire
		}
		if q.key != nil && v.TodoID != "" {
			row.Source.TodoIDs = p.VisibleTodos(ctx, []string{v.TodoID})
		}
		c.add(recordKey{Source: wire.MemorySourceProjectMemory, Container: project.Slug, ID: v.ID}, row)
	}
}

func (p recordView) readProjectLessons(ctx context.Context, e *kb.Engine, project *kb.Project, writable bool, q recordQuery, c *recordCollection) {
	lessons, err := e.ProjectLessonsForView(project.Slug)
	if err != nil {
		c.addUnavailable(wire.MemorySourceProjectLesson)
		return
	}
	now := time.Now()
	for _, l := range lessons.Live {
		if q.key != nil && q.key.ID != l.ID {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, l.LastSeenAt)
		if at.IsZero() {
			at, _ = time.Parse(time.RFC3339Nano, l.RecordedAt)
		}
		row := wire.MemoryRecord{Kind: wire.MemoryRecordLesson, Status: wire.MemoryRecordActive, Text: l.Conclusion,
			Category: l.Kind, UpdatedAt: at, Revision: l.ID, Scope: projectRecordScope(project), Source: projectRecordSource(project)}
		if kb.LessonStale(l, now) {
			row.Status = wire.MemoryRecordStale
		}
		if writable {
			row.Actions = wire.MemoryRecordActions{Correct: wire.MemoryCorrectEdit, Forget: wire.MemoryForgetRetire, MaxCharacters: kb.LessonTextMax}
		}
		if q.key != nil {
			row.Source.TodoIDs = p.VisibleTodos(ctx, l.Sources)
		}
		c.add(recordKey{Source: wire.MemorySourceProjectLesson, Container: project.Slug, ID: l.ID}, row)
	}
}

func (p recordView) readNotes(ctx context.Context, e *kb.Engine, q recordQuery, c *recordCollection) {
	kind, slug := "", ""
	if q.key != nil {
		kind, slug = q.key.Container, q.key.ID
	} else if q.project != "" {
		kind, slug = kb.KindProject, q.project
	}
	rows, err := kb.PublishedAgentNotes(ctx, p.KnowledgeDir(), kind, slug)
	if err != nil {
		c.addUnavailable(wire.MemorySourceAgentNote)
		return
	}
	for _, n := range rows {
		sensitive, _, exists := e.EntitySensitivity(n.Kind, n.Slug)
		if sensitive {
			continue
		}
		row := wire.MemoryRecord{Kind: wire.MemoryRecordRule, Status: wire.MemoryRecordPublished, Title: n.Title, Text: n.Text,
			UpdatedAt: n.UpdatedAt, Scope: wire.MemoryRecordScope{Kind: wire.MemoryScopeTopic, Always: n.Always, Repos: n.Repos, Dirs: n.Dirs},
			Source: wire.MemoryRecordSource{Location: n.Kind + "/" + n.Slug + "/agent-notes.md"}}
		if n.Kind == kb.KindProject {
			name, known := c.projects[wire.MemoryRecordRefID(n.Slug)]
			if exists && !known {
				continue // A hidden or retired project has no published view here.
			}
			if name == "" {
				name = n.Slug
			}
			row.Scope.Kind = wire.MemoryScopeProject
			row.Scope.Projects = []wire.MemoryRecordRef{{ID: wire.MemoryRecordRefID(n.Slug), Name: name}}
			row.Source.Name = name
		} else {
			name := n.Slug
			if topic, ok := e.Store.Topic(n.Slug); ok && topic.Name != "" {
				name = topic.Name
			}
			row.Scope.Topic = &wire.MemoryRecordRef{ID: wire.MemoryRecordRefID(n.Slug), Name: name}
			row.Source.Name = name
		}
		if n.Always {
			row.Scope.Kind = wire.MemoryScopeSpace
		}
		if exists {
			row.Source.KBKind, row.Source.KBID = n.Kind, wire.KBEntityID(n.Slug)
		}
		c.add(recordKey{Source: wire.MemorySourceAgentNote, Container: n.Kind, ID: n.Slug}, row)
	}
}
