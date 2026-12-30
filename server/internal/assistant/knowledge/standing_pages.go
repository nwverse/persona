package knowledge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type standingWriter interface {
	StandingProjects() ([]string, bool)
	MaintainStanding(context.Context, kbwire.EventConsumer, map[string][]string) error
}

func (c *Component) maintainStanding(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer) {
	w, ok := c.memoryRetainer.(standingWriter)
	if !ok {
		return
	}
	projects, on := w.StandingProjects()
	if !on {
		return
	}
	grants := c.StandingEvidence(ctx, e, projects)
	if grants != nil && w.MaintainStanding(ctx, consumer, grants) != nil {
		c.host.Logf("memory: standing page maintenance deferred")
	}
}

// Each grant binds an original source to one project (empty for global
// rules). Where source IDs are reused, only current content is authorized.
func (c *Component) StandingEvidence(ctx context.Context, e *kb.Engine, projects []string) map[string][]string {
	if e == nil {
		return nil
	}
	out := map[string][]string{"global": {""}}
	for _, slug := range projects {
		slug = strings.TrimSpace(slug)
		if slug == "" || !e.Store.ConversationProjectAllowed(slug) || e.ArchiveHidden(kb.KindProject, slug) {
			continue
		}
		p, ok, err := e.Store.ProjectStrict(slug)
		if err != nil || !ok {
			return nil
		}
		decisions, summary := e.Store.CurrentProjectEvidence(slug)
		grant := []string{slug, ""}
		for _, d := range decisions {
			if d != summary.Digest {
				grant = append(grant, d)
			}
		}
		out["project:"+slug] = grant
		for _, id := range p.Chats {
			chat, ok, err := e.Store.ChatStrict(id)
			if err == nil && ok && (chat.Kind == "dm" || chat.Kind == "group") && slices.Equal(chat.Projects, []string{slug}) && len(chat.SensitiveCategories) == 0 && !kb.AutomatedFeed(chat) && !e.ArchiveHidden(kb.KindChat, id) {
				out[string(kb.ChatRetainSourceID(chat))] = []string{slug}
			}
		}
	}
	items, err := e.Store.ItemsContext(ctx, kb.KindDoc)
	if err != nil {
		return nil
	}
	for _, item := range items {
		if !kb.IsUserRemember(item) || e.ArchiveHidden(kb.KindDoc, item.ID) {
			continue
		}
		doc, ok, err := e.Store.ItemStrict(kb.KindDoc, item.ID)
		if err != nil || !ok || !kb.IsUserRemember(doc) || len(doc.SensitiveCategories) > 0 || kb.DocSensitive(kb.SensitivityOfItem(doc)) || len(doc.Projects) > 1 {
			continue
		}
		project := ""
		if len(doc.Projects) == 1 {
			project = doc.Projects[0]
			if out["project:"+project] == nil {
				continue
			}
		}
		out[kb.RememberSource(doc)] = []string{project, fmt.Sprintf("%x", sha256.Sum256([]byte(doc.Content)))}
	}
	w, ok := c.memoryRetainer.(conversationWriter)
	reader, readable := c.host.(conversationReader)
	if ok && readable {
		selected := w.ConversationSources(c.memoryRetainer.MemoryRetainConsumer())
		for session, project := range c.boundConversations(ctx, e, selected, "standing", func(s map[string]string) map[string]error { return reader.MemoryReadable(ctx, s) }) {
			if project == "" || out["project:"+project] != nil {
				out[ext.ExperimentalConversationSource(project, session)] = []string{project}
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}
