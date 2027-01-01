package organize

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The done items' history (GET /api/v1/inbox/done, #2200): the list shows the newest ledger.ListDone of the items done
// within ledger.KeepDone (inbox_list_done.go) and the manager holds them for ledger.ForgetAfter, but the database keeps them for ledger.KeepHistory; this pages them, newest done first. A
// manager without a database pages the done items it holds. The pages are one manager's: the hub stamps the items
// with it but does not merge managers (each one's cursor is its own), the apps ask each manager and merge.
//
// An item of the history memory no longer holds still opens (GET /api/v1/inbox/{id} reads its row, StoredItem)
// and can be brought back (a reopen loads its row first, Restore); filing it again finds no item, as before.

const (
	inboxHistoryLimit = 50  // items in a page when the request names no limit
	inboxHistoryMax   = 200 // the most a page holds
)

var (
	errInboxHistoryLimit  = i18n.ErrEnglish("inbox-errors.history_limit", i18n.Args{"max": inboxHistoryMax})
	errInboxHistoryCursor = i18n.ErrEnglish("inbox-errors.history_cursor")
	errInboxHistoryZone   = i18n.ErrEnglish("inbox-errors.history_zone")
)

// historyCursorKey is where the next page starts: the last item's done_at (RFC 3339) and id.
type historyCursorKey struct {
	Before   string `json:"before"`
	BeforeID string `json:"before_id"`
}

// historyPage is GET /api/v1/inbox/done's answer: next only when the page is full (the one after may still be
// empty). Truncated is true only when an extension scan hit the page scan cap before exhausting history.
type historyPage struct {
	Items     []record.InboxItem `json:"items"`
	Next      *historyCursorKey  `json:"next,omitempty"`
	Truncated bool               `json:"truncated,omitempty"`
}

func (s *Organizer) RegisterHistory(handle func(string, http.HandlerFunc)) {
	// ?before=<done_at>&before_id=<id> (a page's next; none: from the newest), ?limit= (1 to inboxHistoryMax), and
	// ?sources=all for the connectors' items, as GET /api/v1/inbox.
	handle("GET /api/v1/inbox/done", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxDone(s.gate, w, r, historyQuery, s.history,
			func(w http.ResponseWriter, r *http.Request, p historyPage) bool {
				return s.projectItems(w, r, p.Items)
			},
			func(err error) { s.host.Logf("inbox: history: %v", err) })
	})
	// ?tz=<IANA zone> (required) and ?sources=all, as above: how many items each calendar day of the history has
	// there, so the apps' Done shows every day's count and jumps to one with ?before= (#2967).
	handle("GET /api/v1/inbox/done/days", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxDoneDays(s.gate, w, r, s.inboxDoneDays,
			func(tz string, days []db.InboxDay, truncated bool) any {
				return inboxDoneDays{TZ: tz, Days: days, Truncated: truncated}
			},
			func(err error) { s.host.Logf("inbox: history days: %v", err) }, errInboxHistoryZone)
	})
}

// inboxDoneDays is GET /api/v1/inbox/done/days' answer: the zone it counted in and the days, newest first.
type inboxDoneDays struct {
	TZ        string        `json:"tz"`
	Days      []db.InboxDay `json:"days"`
	Truncated bool          `json:"truncated,omitempty"`
}

func makeInboxDay(day string, count int) db.InboxDay { return db.InboxDay{Day: day, Count: count} }

// inboxDoneDays counts the done items per calendar day in loc (named tz): the database's, or the ones memory holds
// when there is none, as the history's pages are.
func (s *Organizer) inboxDoneDays(
	ctx context.Context, tz string, loc *time.Location, connectors, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) ([]db.InboxDay, bool, error) {
	if st := s.rows(); st != nil {
		return inboxcontext.LoadDoneDays(extVis, loc,
			func() ([]db.InboxDay, error) { return st.DoneInboxDays(ctx, tz, connectors) },
			doneBatchLoader(s, ctx, st, db.InboxDoneQuery{Connectors: connectors}, true, visCfg, allowed),
			func(it *record.InboxItem) *time.Time { return it.DoneAt }, makeInboxDay)
	}
	b := s.book
	return b.DoneDays(loc, connectors, extVis, visCfg, allowed), false, nil
}

// historyQuery reads a history request's page.
func historyQuery(v url.Values) (db.InboxDoneQuery, error) {
	filter, err := sourceFilter(v)
	q := db.InboxDoneQuery{
		Limit:             inboxHistoryLimit,
		Connectors:        v.Get("sources") == "all" || filter != (db.InboxSourceFilter{}),
		InboxSourceFilter: filter,
	}
	if err != nil {
		return q, err
	}
	q.Limit, q.Before, q.BeforeID, err = inboxcontext.ParseDoneQuery(
		v, inboxHistoryLimit, inboxHistoryMax, errInboxHistoryLimit, errInboxHistoryCursor,
	)
	return q, err
}

func doneBatchLoader(
	s *Organizer, ctx context.Context, st ledger.Rows, base db.InboxDoneQuery, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) func(time.Time, string, int) ([]record.InboxItem, time.Time, string, int, error) {
	return func(before time.Time, beforeID string, fetchLimit int) ([]record.InboxItem, time.Time, string, int, error) {
		q := base
		q.Before, q.BeforeID, q.Limit = before, beforeID, fetchLimit
		rows, err := st.DoneInboxItems(ctx, q)
		if err != nil {
			return nil, time.Time{}, "", 0, err
		}
		b := s.book
		kept, lastAt, lastID := inboxcontext.DecodeDoneBatch(rows,
			func(r db.InboxRow) ([]byte, string, *time.Time) { return r.Data, r.ID, r.DoneAt },
			func(raw []byte) (record.InboxItem, bool) {
				var it record.InboxItem
				if json.Unmarshal(raw, &it) != nil || it.ID == "" {
					return record.InboxItem{}, false
				}
				return b.StoredListedIfVisible(&it, extVis, visCfg, allowed)
			})
		return kept, lastAt, lastID, len(rows), nil
	}
}

// inboxHistory is one page of the done items: the database's, or the ones memory holds when there is none.
func (s *Organizer) history(
	ctx context.Context, q db.InboxDoneQuery, extVis bool,
	visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool,
) (historyPage, error) {
	st := s.rows()
	items, next, truncated, err := inboxcontext.BuildDonePage(
		st != nil, q.Limit, q.Before, q.BeforeID, extVis,
		func() []record.InboxItem {
			return s.book.DoneItems(q, extVis, visCfg, allowed)
		},
		doneBatchLoader(s, ctx, st, q, extVis, visCfg, allowed),
		func(it *record.InboxItem) (time.Time, string) {
			if it.DoneAt == nil {
				return time.Time{}, it.ID
			}
			return *it.DoneAt, it.ID
		},
		historyCursor,
	)
	return historyPage{Items: items, Next: next, Truncated: truncated}, err
}

func historyCursor(at time.Time, id string) *historyCursorKey {
	return &historyCursorKey{Before: at.UTC().Format(time.RFC3339Nano), BeforeID: id}
}

func sourceFilter(q url.Values) (db.InboxSourceFilter, error) {
	filter := db.InboxSourceFilter{Source: strings.TrimSpace(q.Get("source")), SourceLabel: strings.TrimSpace(q.Get("source_label"))}
	return filter, assistantwire.CheckInboxSourceLabel(filter.SourceLabel)
}
