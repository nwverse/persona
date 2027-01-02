package assistant

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	inboxsource "github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The inbox items of connectors (GitHub…): their things become items with one generic block the apps draw without
// knowing the source (docs/plans/plan-connectors.md "1 · 5. Inbox"). Feishu and mail keep their own blocks.

// InboxConnector is the wire shape kept in assistantwire.
type InboxConnector = assistantwire.InboxConnector

// replyConnectorItem sends the user's reply to a connector's item, to its thread through the connector (the hub's);
// the same text on an item already replied to went out already.
func (s *Service) replyConnectorItem(ctx context.Context, r inboxReplyReq) (already bool, err error) {
	c := r.Item()
	if s.inbox.replyFlow.Repeated(ctx, r, r.Text()) {
		return true, nil
	}
	if !c.Connector.CanReply {
		return false, record.ErrCannotReply
	}
	if kind := strings.TrimSpace(c.Kind); kind != "" {
		inThread := strings.Contains(c.Connector.Thread, ":thread:") || strings.Contains(c.Connector.Thread, ":handoff:")
		ctx = approvaldurable.WithInboxReplyScope(ctx, 0, kind, c.Last, inThread)
	}
	// A transport duplicate may be this manager's first delivered receipt.
	// Only the local repeat above can skip sent/waiting bookkeeping.
	if err = s.deliverInboxReply(ctx, r, func(ctx context.Context) error {
		_, err := s.ConnectorReply(ctx, c.Source, connector.InboxReply{Thread: c.Connector.Thread, ItemID: c.ID, Last: c.Last, Text: r.Text(), Mentions: r.Mentions()}, r.SendID())
		return err
	}); err != nil {
		return false, err
	}
	r.Once().SetClientID(r.Text())
	return false, nil
}

// The blocks of inbox items a connector moving out of the hub hands over in its things' extra (connector.MigratableConnectors,
// docs/protocol/connector-protocol.md "Connectors migrated out of hub"): the apps draw a document item's rows and a feed post's notices from
// them, and a document item's status changes go back to the connector (inbox.reply's changes, through the hub).

type InboxDoc = assistantwire.InboxDoc

type DocRow = assistantwire.DocRow

type DocField = assistantwire.DocField

type DocStatus = assistantwire.DocStatus

type DocOption = assistantwire.DocOption

type DocReply = assistantwire.DocReply

type DocChange = assistantwire.DocChange

// KindMoment is the kind of a company-feed item (someone commented on, replied to or @ed the user there).
const KindMoment = "moment"

type InboxMoment = assistantwire.InboxMoment

// KindDoc is the kind of a document item (someone @ed or commented on the user in a document).
const KindDoc = "doc"

// docOffers: the change moves a row the item lists to one of its status column's values.
func docOffers(d InboxDoc, ch DocChange) bool {
	for _, r := range d.Rows {
		for _, st := range r.Status {
			if r.Ref == ch.Ref && st.Field == ch.Field {
				for _, o := range st.Options {
					if o.Name == ch.Value {
						return true
					}
				}
			}
		}
	}
	return false
}

var errNoDocRow = i18n.ErrEnglish("inbox-errors.no_doc_row")

// setDocStatus moves one row's status of a document item (the user's tap): the item's connector does it
// (inbox.reply's changes, through the hub) and reads the document again.
func (s *Service) setDocStatus(ctx context.Context, id string, ch DocChange) (record.InboxItem, error) {
	it, ok := s.inbox.ItemCopy(id)
	if !ok || it.Doc == nil || it.Doc.NoticeID == "" {
		return record.InboxItem{}, ledger.ErrNoItem
	}
	if it.Connector != nil || record.MigratedThread(&it) == "" {
		return record.InboxItem{}, record.ErrCannotReply
	}
	if !docOffers(*it.Doc, ch) {
		return record.InboxItem{}, errNoDocRow
	}
	return s.migratedDocStatus(ctx, &it, ch)
}

func (s *Service) inboxSourceRoutes() {
	s.handle("GET /api/v1/inbox/sources", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		options, err := s.inboxSourceOptions(r.Context(), s.requestLang(r))
		if err != nil {
			s.logf("inbox: source options: %v", err)
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
			return
		}
		apierr.WriteJSON(w, assistantwire.InboxSourceOptions{SourceOptions: options})
	})
}

func (s *Service) inboxSourceOptions(ctx context.Context, lang i18n.Lang) ([]assistantwire.InboxSourceChoice, error) {
	seen := make(map[db.InboxSourceLabel]assistantwire.InboxSourceChoice)
	add := func(source, label string) {
		if source == "" {
			return
		}
		key := db.InboxSourceLabel{Source: source, Label: label}
		if _, ok := seen[key]; ok {
			return
		}
		option := assistantwire.InboxSourceChoice{Source: source, SourceLabel: label}
		switch {
		case label != "":
			option.Name = i18n.InboxSourceLabelName(lang, label)
		case source == inboxsource.PostSource:
			option.Name = i18n.T(lang, "assistant-inbox_post.label")
		}
		seen[key] = option
	}
	cfg := s.inboxConfig(ctx)
	for _, option := range cfg.SourceOptions {
		seen[db.InboxSourceLabel{Source: option.Source}] = option
	}
	for _, source := range []string{inboxsource.PostSource, "lark", "mail"} {
		add(source, "")
	}
	for _, source := range cfg.Extensions {
		add(source, "")
	}
	add(inboxsource.PostSource, i18n.InboxScheduledSourceLabel)
	for _, pair := range s.inbox.SourceLabels() {
		add(pair[0], "")
		add(pair[0], pair[1])
	}
	if st := s.inboxDB(); st != nil {
		sources, err := st.StoredInboxSources(ctx)
		if err != nil {
			return nil, err
		}
		for _, source := range sources {
			add(source, "")
		}
		labels, err := st.StoredInboxSourceLabels(ctx)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			add(label.Source, label.Label)
		}
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return nil, err
	}
	for _, task := range sc.Tasks {
		add(inboxsource.PostSource, task.InboxSource)
	}
	sc.Mu.Unlock()
	return slices.SortedFunc(maps.Values(seen), assistantwire.CompareInboxSourceOptions), nil
}
