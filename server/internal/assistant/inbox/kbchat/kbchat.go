// Package kbchat is the Inbox's side of knowledge-base chats: which listed items a chat received and which knowledge
// base chat an item came from. It reads the source desk's listed rows and the knowledge base's chat store; it applies
// no visibility filter of its own because these answers serve the owner's page, not an AI model.
//
//persona:layer application
package kbchat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Host supplies Inbox readiness and the opened knowledge-base engine.
type Host interface {
	Ready(ctx context.Context) error
	Knowledge(ctx context.Context) (*kb.Engine, error)
}

// Chats reads the Inbox rows joined to knowledge-base chats.
type Chats struct {
	desk *source.Desk
	host Host
}

// New binds the chat reads to the source desk and the assistant's knowledge base.
func New(desk *source.Desk, host Host) *Chats { return &Chats{desk: desk, host: host} }

// Ref is the knowledge base chat an item came from. Its id and page path leave only through the accessors, so the
// application package adds no exported-field record; the root converts them to the unchanged detail-page JSON shape.
type Ref struct {
	id   string
	path string
}

// ID is the knowledge base chat's id.
func (r *Ref) ID() string { return r.id }

// Path is the deep link of the chat's page.
func (r *Ref) Path() string { return r.path }

// OfChat is chat c's items as the Inbox lists them (sources=all: open, and the done ones the list still has), open
// first, each group newest first, at most knowledge.ChatInboxMost, each with what it received (said). nil when the
// Inbox has none of c's, or cannot be read.
func (c *Chats) OfChat(ctx context.Context, chat *kb.Chat) []knowledge.ChatInboxItem {
	if c.host.Ready(ctx) != nil {
		return nil
	}
	byID := map[string]*assistantwire.KBChatInboxItem{}
	said := map[string][]knowledge.InboxSaid{}
	var out []*assistantwire.KBChatInboxItem
	// Joined on the row itself, not its survivor: the survivor is listed on the chat of each row it stands for and
	// takes there what that row received, which is what that chat's recent holds (a member keeps its own chain, and
	// its source keeps collecting into it, followMerged). No visibility filter: that boundary keeps content from the
	// AI, not from the owner, whose Inbox list has a quarantined item too (inboxListAt), and this asks no model.
	for _, r := range c.desk.RowsOfChat(chat, knowledge.ChatConnector(chat)) {
		shown := r.Shown()
		x := byID[shown.ID]
		if x == nil {
			x = &assistantwire.KBChatInboxItem{ID: assistantwire.KBChatInboxItemID(shown.ID), Title: shown.Title, Tier: shown.Tier,
				Status: assistantwire.KBChatInboxStatus(shown.Section()), Summary: shown.Summary,
				Preview: textfmt.Clip(textfmt.OneLine(shown.Preview), chainMessageText), UpdatedAt: shown.UpdatedAt,
				DoneAt: doneAtOf(shown)}
			byID[shown.ID] = x
			out = append(out, x)
		}
		said[shown.ID] = append(said[shown.ID], inboxSaidOf(r.Row())...)
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, func(x, y *assistantwire.KBChatInboxItem) int {
		if x.DoneAt.IsZero() != y.DoneAt.IsZero() {
			if x.DoneAt.IsZero() {
				return -1
			}
			return 1
		}
		return inboxview.CompareListRows(x.UpdatedAt, string(x.ID), y.UpdatedAt, string(y.ID))
	})
	out = out[:min(len(out), knowledge.ChatInboxMost)]
	list := make([]knowledge.ChatInboxItem, len(out))
	for i, x := range out {
		list[i] = knowledge.NewChatInboxItem(*x, said[string(x.ID)])
	}
	return list
}

// ItemChat is the knowledge base chat it came from, when the knowledge base has one: the chat its connector archives
// its thread under, or the one the source directory names. nil without, or with the knowledge base off or not open.
//
// The connector's chat is "<source>-<thread>" (kb.ChatID), where source is the connector's id or one of its manifest's
// ArchiveSources (connectorwire.ChatBatch.Source), and the chat keeps the connector as its Connector whichever name it
// is filed under. So it is looked up under the connector's id first, then among the chats whose id ends in "-<thread>",
// each held to source.Directory.OfChat (its Connector and SourceID). A chat whose id kb.SafeID cut short is not found
// that way.
func (c *Chats) ItemChat(ctx context.Context, it *record.InboxItem) *Ref {
	var ids []string
	thread := ""
	if x := it.Connector; x != nil && x.Thread != "" {
		thread = x.Thread
		ids = append(ids, kb.ChatID(it.Source, thread))
	}
	if id := c.desk.KBChat(it); id != "" {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	e, _ := c.host.Knowledge(ctx)
	if e == nil {
		return nil
	}
	found := func(id string) *Ref {
		if chat, ok := e.Store.Chat(id); ok && c.desk.OfChat(it, chat, knowledge.ChatConnector(chat)) {
			return &Ref{id: chat.ID, path: deeplink.KnowledgeEntry(kb.KindChat, chat.ID)}
		}
		return nil
	}
	for _, id := range ids {
		if chat := found(id); chat != nil {
			return chat
		}
	}
	if thread == "" {
		return nil
	}
	suffix := kb.SafeID("-" + thread) // what kb.ChatID ends in, whatever the source before it
	for _, id := range e.Store.IDs(kb.KindChat) {
		if strings.HasSuffix(id, suffix) && !slices.Contains(ids, id) {
			if chat := found(id); chat != nil {
				return chat
			}
		}
	}
	return nil
}

const chainMessageText = 200 // characters of one received message preview

// doneAtOf is it's done time for a view of it (zero while it is open).
func doneAtOf(it *record.InboxItem) time.Time {
	if it.DoneAt == nil {
		return time.Time{}
	}
	return *it.DoneAt
}

// inboxSaidOf is what it received, by its chain's received entries.
func inboxSaidOf(it *record.InboxItem) []knowledge.InboxSaid {
	var out []knowledge.InboxSaid
	from := it.StartedAt
	for _, e := range it.Chain {
		if e.Kind != record.ChainReceived {
			continue
		}
		for _, m := range e.Messages {
			sender, at, to := m.Sender, from, e.At
			if sender == "" {
				sender = e.Sender
			}
			if m.At != nil {
				at, to = *m.At, *m.At
			}
			out = append(out, knowledge.NewInboxSaid(sender, m.Text, at, to))
		}
		from = e.At
	}
	return out
}
