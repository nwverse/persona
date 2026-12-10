package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/db"
)

// feedOpenStore reads what a bounded feed read keeps from before its window (db.FeedOpen).
type feedOpenStore interface {
	FeedOpen(context.Context, string, time.Time, time.Time, int) ([]db.FeedRow, error)
}

func inFeedWindow(it FeedItem, c feedwindow.Cursor, planAt *time.Time) bool {
	within := func(at *time.Time) bool { return at != nil && at.After(c.Since()) && !at.After(c.Until()) }
	return !it.At.After(c.Until()) && (it.At.After(c.Since()) ||
		it.Kind == feedPlan && within(planAt) || it.Kind == feedMessage &&
		(within(cardSentAt(it)) || within(cardChangedAt(it))))
}

// feedWindowPage is a page of the conversation's feed in the window now and the clear floor (clearAt, beforeClear)
// leave. It preserves since and until across every page. The cursor advances by (at,id), never by since: old updates
// may fill an entire first page.
func (s *Service) feedWindowPage(ctx context.Context, conversation string, since time.Time, cursor string, now time.Time, clearAt *time.Time, beforeClear bool) ([]FeedItem, string, error) {
	c, ok := feedwindow.Start(conversation, since, now, clearAt, beforeClear)
	if cursor != "" {
		var err error
		if c, err = feedwindow.Resume(cursor, conversation, clearAt, beforeClear); err != nil {
			return nil, "", err
		}
	} else if !ok {
		return []FeedItem{}, "", nil
	}
	var items []FeedItem
	if st := s.store(); st != nil {
		ps, ok := st.(feedwindow.PageStore)
		if !ok {
			return nil, "", errors.New("feed pagination requires a compatible store")
		}
		afterAt, afterID := c.After()
		rows, err := ps.FeedPage(ctx, conversation, c.Since(), c.Until(), afterAt, afterID, feedPage+1)
		if err != nil {
			return nil, "", err
		}
		for _, row := range rows {
			items = append(items, FeedItem(row))
		}
	} else {
		items = s.feedKept(conversation, func(it FeedItem, planAt *time.Time, _ bool) bool {
			return c.Follows(it.At, it.ID) && inFeedWindow(it, c, planAt)
		})
		feedwindow.SortItems(items)
	}
	items, next := c.Page(items, feedPage)
	return s.shownFeed(ctx, conversation, items), next, nil
}

// openFeed is page with what a bounded feed read adds from before its window: the cards in (floor, before] that
// still ask something of the owner (feedwindow.Open), at most the newest feedPage, as the apps read them, all in
// (at, id) order. A card page already has (an older one changed in the window) is not repeated.
func (s *Service) openFeed(ctx context.Context, conversation string, before time.Time, floor *time.Time, page []FeedItem) ([]FeedItem, error) {
	var after time.Time
	if floor != nil {
		after = *floor
	}
	var items []FeedItem
	if st := s.store(); st != nil {
		fo, ok := st.(feedOpenStore)
		if !ok {
			return page, nil
		}
		rows, err := fo.FeedOpen(ctx, conversation, after, before, feedPage)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			items = append(items, FeedItem(row))
		}
	} else {
		openPlans := map[string]bool{}
		items = s.feedKept(conversation, func(it FeedItem, _ *time.Time, open bool) bool {
			if it.At.After(after) && !it.At.After(before) {
				openPlans[it.Ref] = open
				return true
			}
			return false
		})
		items = slices.DeleteFunc(items, func(it FeedItem) bool {
			return !feedwindow.Open(it.Kind, openPlans[it.Ref], s.feedTodoOpen(it.Ref), it.Body)
		})
		feedwindow.SortItems(items)
		items = items[max(0, len(items)-feedPage):]
	}
	return feedwindow.MergeOpen(s.shownFeed(ctx, conversation, items), page), nil
}
