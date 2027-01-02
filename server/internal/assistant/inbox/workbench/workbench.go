// Package workbench owns the Inbox as the Lark workbench reads it: the open list in workbench order, its read-time
// task status lines, and the card item rendered after a draft. The ledger supplies visibility-filtered copies; the
// root supplies fresh configuration and the task readers, never a wide Service surface.
//
//persona:layer application
package workbench

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host supplies fresh visibility settings and the task/todo projections. Store through platform.Base is the binding
// reader's durable store; Logf reports a failed optional projection.
type Host interface {
	platform.Base

	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool
	// Language is the request's language, else the owner's.
	Language(ctx context.Context) i18n.Lang
	TodoLinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error)
	TodoSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error)
}

// Workbench projects ledger items for the Lark cards.
type Workbench struct {
	book *ledger.Book
	host Host
}

// New binds the workbench projection to the ledger and the root's task/settings facts.
func New(book *ledger.Book, host Host) *Workbench { return &Workbench{book: book, host: host} }

// Project returns the open non-noise Inbox in workbench order and, when projectLimit != 0, single-batch project
// read-time task status lines for the first projectLimit eligible items (<0: all).
func (w *Workbench) Project(ctx context.Context, lang i18n.Lang, projectLimit int, items []record.InboxItem) []assistantwire.WorkbenchItem {
	var out []assistantwire.WorkbenchItem
	for _, it := range items {
		if it.DoneAt == nil && it.Tier != record.TierNoise {
			out = append(out, CardItem(it))
		}
	}
	inboxview.SortWorkbenchItems(out)
	limit := inboxview.WorkbenchProjectLimit(len(out), projectLimit)
	if limit == 0 {
		return out
	}
	fullCfg, err := w.host.FreshConfig(ctx)
	if err != nil {
		w.host.Logf("inbox: workbench visibility settings: %v", err)
		return out
	}
	visCfg := fullCfg.Visibility
	providerAllowed := w.host.Providers(visCfg)
	var ids []string
	var hints inboxview.Hints
	for i := range limit {
		ids = append(ids, out[i].ID)
	}
	readable := w.book.ReadableCopies(ids, visCfg, providerAllowed)
	ids = ids[:0]
	for i := range readable {
		ids = append(ids, readable[i].ID)
		hints.Capture(readable[i].ID, readable[i].Viewed())
	}
	if len(ids) == 0 {
		return out
	}
	if lang == "" {
		lang = w.host.Language(ctx)
	}
	if err := inboxview.ProjectWorkbenchStatusLines(ctx, lang, out[:limit], ids, hints, w.host.TodoLinkReader(),
		inboxview.BindingsReader(w.host.Store()), w.host.TodoSummaries); err != nil {
		w.host.Logf("inbox: workbench task status projection: %v", err)
	}
	return out
}

// DraftCard renders the item a card's button names. When a draft was published at publishedVersion, the live item
// must still carry that exact suggestion version and text: a replacement installed while it generated must never lend
// its newer version to the older generated text. A transient result has no publication version and must not borrow a
// mirror installed while it generated either.
func DraftCard(live record.InboxItem, liveOK bool, text string, publishedVersion int, err error) (assistantwire.WorkbenchItem, error) {
	if publishedVersion > 0 && err == nil {
		g := record.CurrentSuggestion(&live)
		if !liveOK || g == nil || g.Kind != record.SuggestReply || g.Version != publishedVersion || g.Text != text {
			err = record.ErrSuggestionStale
		}
	}
	card := CardItem(live)
	if liveOK && publishedVersion == 0 && err == nil {
		card.ReplyVersion = 0
	}
	return card, err
}

// CardItem is an Inbox item as the workbench's cards show it, open or done within ledger.KeepDone.
func CardItem(it record.InboxItem) assistantwire.WorkbenchItem {
	w := assistantwire.WorkbenchItem{ID: it.ID, Source: it.Source, AccountName: it.AccountName, Title: it.Title,
		Sender: it.Sender, Preview: it.Preview, Summary: it.Summary, Recap: it.Recap, Tier: it.Tier, Urgent: it.Urgent,
		UpdatedAt: it.UpdatedAt, Done: it.DoneAt != nil, Mail: it.Mail != nil, Lark: it.Lark != nil, Connector: it.Connector != nil}
	if g := record.CurrentSuggestion(&it); g != nil && g.Kind == record.SuggestReply {
		w.ReplyVersion = g.Version
	}
	if c := it.Connector; c != nil {
		w.ConnectorLabel, w.ConnectorCanReply, w.ConnectorReplyTo = c.Label, c.CanReply, c.ReplyTo
	}
	for _, m := range it.Mutes {
		w.Mutes = append(w.Mutes, assistantwire.WorkbenchMute{Tag: m.Tag, Value: m.Value, Name: m.Name})
	}
	return w
}
