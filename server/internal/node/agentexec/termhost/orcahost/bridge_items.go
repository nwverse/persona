package orcahost

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A chat's content when it is not a Claude transcript on this machine (a Codex chat, another provider's, a Claude chat
// before its transcript exists): Orca's own journal (agentSession.history), as session.items pages
// (docs/integrations/runtimes.md "Content"). What the rows become is journal_items.go's; here is which rows a page has.
//
// Two numbers count in one sequence. A row's place (an item's seq) is the event that first wrote it, and stays: a page
// back from a place, or a stretch between two, goes by it. The journal's end (to_seq) is its last event, and a row is
// written again by later ones: a call when it ends, a reply while it grows. So a catch-up (after_seq) holds every row an
// event touched since, each once and as it is now, rows from before that place among them; the apps put an item in the
// place of the one with its id. history is the journal's epoch, which a rewind changes.

const (
	journalRows = 200   // the most rows Orca gives in one read (its subagents' come on top)
	journalNear = 100   // rows read beside a page's own: a change may lie outside the page its call is on, or the call
	journalEdge = 64    // the same around a stretch, in sequence numbers
	backRows    = 2_000 // how far a page of whole exchanges goes back at most, in rows
	backItems   = 2_000 // and in items
	afterItems  = 500   // the most new items of one catch-up
	rangeItems  = 1_000 // the most items of one stretch

	// What every app showing a chat has of it at the least: the exchanges its newest page began with, and of a chat it
	// keeps in the background the newest items.
	appTurns = 2
	appItems = 500
)

// orcaItemsParams are the session.items and session.item params the bridge reads.
type orcaItemsParams struct {
	Limit      int    `json:"limit"`
	Turns      int    `json:"turns"`
	BeforeSeq  *int   `json:"before_seq"`
	AfterSeq   *int   `json:"after_seq"`
	FromSeq    int    `json:"from_seq"`
	ThroughSeq int    `json:"through_seq"`
	ItemID     string `json:"item_id"`
}

// itemsPage is the session.items answer: the items, the journal's epoch and its last event the page knows of. The
// pointers are there only on the pages they are about, false and zero included: has_more on one that goes back,
// from_seq (the place it goes on from) and more_after on a catch-up, from_seq and more on a stretch. committed_to_seq
// says no more than to_seq does, and is what makes the hub ask for a catch-up here instead of answering from its copy
// of the chat's end by the items' places, where a row written again would be missing.
type itemsPage struct {
	Items          []proto.Item `json:"items"`
	History        string       `json:"history"`
	ToSeq          int          `json:"to_seq"`
	FromSeq        *int         `json:"from_seq,omitempty"`
	CommittedToSeq *int         `json:"committed_to_seq,omitempty"`
	HasMore        *bool        `json:"has_more,omitempty"`
	NextBeforeSeq  int          `json:"next_before_seq,omitempty"`
	MoreAfter      bool         `json:"more_after,omitempty"`
	More           *bool        `json:"more,omitempty"`
}

// items answers session.items from the chat's journal: its newest exchanges, older ones, what happened since a page, or
// a stretch of it (a fold opened).
func (b *Bridge) items(ctx context.Context, orca string, p orcaItemsParams) (any, error) {
	page, err := (&chatJournal{c: b.c, orca: orca}).page(ctx, p)
	if errors.Is(err, journalwire.ResetEpochChanged) { // the chat was rewound between two reads of it
		page, err = (&chatJournal{c: b.c, orca: orca}).page(ctx, p)
	}
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	return page, nil
}

// chatJournal reads one chat's journal for one page.
type chatJournal struct {
	c     *orcart.Client
	orca  string
	epoch string
	live  int64 // the last event read about
}

// read is one read of the journal: "tail" (at is not used), or "before" or "after" a place of it.
func (j *chatJournal) read(ctx context.Context, direction string, at int64, limit int) (*orcart.HistoryPage, error) {
	if direction != "tail" && j.epoch == "" { // a place only counts in its epoch
		if _, err := j.read(ctx, "tail", 0, 1); err != nil {
			return nil, err
		}
	}
	ask := direction
	if direction == "before" && at > j.live {
		ask = "tail" // Orca takes no place past the journal's end
	}
	var cursor *orcart.HistoryCursor
	if ask != "tail" {
		cursor = &orcart.HistoryCursor{Epoch: j.epoch, Sequence: at}
	}
	page, err := j.c.Journal(ctx, j.orca, ask, cursor, limit)
	if err != nil {
		return nil, err
	}
	j.epoch, j.live = page.Epoch, max(j.live, page.Live)
	if ask != direction { // what came since is not before it
		page.Items = slices.DeleteFunc(page.Items, func(row orcart.JournalItem) bool { return row.Sequence >= at })
	}
	return page, nil
}

func (j *chatJournal) page(ctx context.Context, p orcaItemsParams) (*itemsPage, error) {
	switch {
	case p.ThroughSeq > 0:
		return j.stretch(ctx, int64(max(p.FromSeq, 1)), int64(p.ThroughSeq))
	case p.AfterSeq != nil:
		return j.since(ctx, int64(max(*p.AfterSeq, 0)))
	case p.BeforeSeq != nil && *p.BeforeSeq > 0:
		return j.back(ctx, int64(*p.BeforeSeq), p.Turns, p.Limit)
	}
	page, err := j.back(ctx, 0, p.Turns, p.Limit)
	if err == nil {
		page.CommittedToSeq = &page.ToSeq
	}
	return page, err
}

func (j *chatJournal) answer(items []proto.Item, to int64) *itemsPage {
	return &itemsPage{Items: items, History: "orca:" + j.epoch, ToSeq: int(to)}
}

// ---- back from a place ----

// back is a page that ends before a place (0: at the journal's end): the last turns exchanges, else the last limit items.
func (j *chatJournal) back(ctx context.Context, before int64, turns, limit int) (*itemsPage, error) {
	size := journalRows
	if turns <= 0 {
		if limit <= 0 {
			limit = 80
		}
		limit = min(limit, 500)
		size = min(max(limit, 20), journalRows)
	}
	past, err := j.before(ctx, before, size, func(p *past) bool {
		return (turns > 0 && p.prompts >= turns || turns <= 0 && p.items >= limit) && !lacksCall(p.rows)
	})
	if err != nil {
		return nil, err
	}
	items := chatItems(past.rows, itemOptions{})
	start := pageStart(past.rows, items, turns, limit)
	hasMore := past.older || start > 0
	out := j.answer(items[start:], j.live)
	out.HasMore = &hasMore
	if len(out.Items) == 0 && past.older {
		out.NextBeforeSeq = int(past.first)
	}
	return out, nil
}

// past is what a read back from a place has so far: the rows, how many items and questions they hold, the place they
// begin at, and whether the chat goes on before it.
type past struct {
	rows           []orcart.JournalItem
	items, prompts int
	first          int64
	older          bool
}

// before reads back from a place (0: the journal's end), size rows at a time, until that is enough or 2,000 rows.
func (j *chatJournal) before(ctx context.Context, place int64, size int, enough func(*past) bool) (*past, error) {
	p, direction := &past{}, "tail"
	if place > 0 {
		direction = "before"
	}
	for {
		page, err := j.read(ctx, direction, place, size)
		if err != nil {
			return nil, err
		}
		more := ownRows(page.Items)
		p.rows, p.first, p.older = append(more, p.rows...), firstPlace(page), page.HasOlder
		for _, it := range chatItems(more, itemOptions{}) {
			if p.items++; transcript.IsPagePrompt(it) {
				p.prompts++
			}
		}
		if !p.older || p.first == 0 || place > 0 && p.first >= place || enough(p) || len(p.rows) >= backRows && !lacksCall(p.rows) {
			return p, nil
		}
		direction, place = "before", p.first
	}
}

// firstPlace is where a page back begins and the one before it ends; 0 for an empty journal.
func firstPlace(page *orcart.HistoryPage) int64 {
	if page.Next == 0 && len(page.Items) > 0 {
		return slices.MinFunc(page.Items, func(a, b orcart.JournalItem) int { return cmp.Compare(a.Sequence, b.Sequence) }).Sequence
	}
	return page.Next
}

// pageStart is the first of items a page of the last turns exchanges, or else of the last limit items, has. A page does
// not start inside a row, nor between a change and the call that made it.
func pageStart(rows []orcart.JournalItem, items []proto.Item, turns, limit int) int {
	i := len(items)
	if turns > 0 {
		for n := 0; i > 0 && n < turns && len(items)-i < backItems; {
			if i--; transcript.IsPagePrompt(items[i]) {
				n++
			}
		}
	} else {
		i = max(i-limit, 0)
	}
	if i == 0 || i == len(items) {
		return i
	}
	from, of := int64(items[i].Seq), callsWithChanges(rows)
	for moved := true; moved; {
		moved = false
		for call, last := range of {
			if call < from && last >= from {
				from, moved = call, true
			}
		}
	}
	return slices.IndexFunc(items, func(it proto.Item) bool { return int64(it.Seq) >= from })
}

// callsWithChanges is, by the place of each call that made changes, the place of the last of them.
func callsWithChanges(rows []orcart.JournalItem) map[int64]int64 {
	of, _ := callChanges(rows)
	last := make(map[int64]int64, len(of))
	for call, changes := range of {
		last[rows[call].Sequence] = rows[changes[len(changes)-1]].Sequence
	}
	return last
}

// lacksCall: one of the first of rows is a change whose call is not among them, and so on the page before.
func lacksCall(rows []orcart.JournalItem) bool {
	return slices.ContainsFunc(rows[:min(len(rows), 20)], func(row orcart.JournalItem) bool { return changeWithoutCall(rows, row) })
}

func changeWithoutCall(rows []orcart.JournalItem, row orcart.JournalItem) bool {
	call := changeCall(row)
	return call != "" && !slices.ContainsFunc(rows, func(r orcart.JournalItem) bool {
		return r.Body.Kind == journalwire.KindToolCall && r.Body.CallID == call
	})
}

// ---- on from a place ----

// since is what happened after an event: the rows written after it, and those from before it that were written again.
func (j *chatJournal) since(ctx context.Context, after int64) (*itemsPage, error) {
	if _, err := j.read(ctx, "tail", 0, 1); err != nil {
		return nil, err
	}
	items, to := []proto.Item{}, j.live
	if after < j.live {
		rows, through, err := j.touched(ctx, after)
		shown := func(orcart.JournalItem) bool { return true }
		switch {
		case lostPlace(err):
			rows, through, err = j.writtenSince(ctx, after)
		case err == nil:
			rows, shown, err = j.inWhatAppsHave(ctx, after, rows)
		}
		if err != nil {
			return nil, err
		}
		var end int64
		if items, end = firstNew(chatItems(rows, itemOptions{shown: shown}), after, afterItems); end > 0 {
			through = end
		}
		to = through
	}
	from := int(after)
	out := j.answer(items, to)
	out.FromSeq, out.CommittedToSeq, out.MoreAfter = &from, &out.ToSeq, to < j.live
	return out, nil
}

// touched are the rows written or written again after an event, and the last event they are complete to.
func (j *chatJournal) touched(ctx context.Context, after int64) (rows []orcart.JournalItem, to int64, err error) {
	at := map[string]int{}
	for to = after; ; {
		page, err := j.read(ctx, "after", to, journalRows)
		if err != nil {
			return nil, 0, err
		}
		for _, row := range page.Items {
			if i, ok := at[row.ItemID]; ok {
				rows[i] = row
				continue
			}
			at[row.ItemID] = len(rows)
			rows = append(rows, row)
		}
		if !page.HasNewer {
			return rows, j.live, nil
		}
		if page.Next <= to {
			return nil, 0, errors.New("orca history: a page after a cursor made no progress")
		}
		to = page.Next
	}
}

// lostPlace: Orca no longer knows what happened since an event; the rows it still has.
func lostPlace(err error) bool {
	var reset orcart.JournalReset
	return errors.As(err, &reset) && reset != journalwire.ResetEpochChanged
}

// writtenSince is touched for an event Orca has forgotten: the rows first written after it, and all of the exchange it
// is in. One of those may have been written again since, and which one nothing tells; all of them, as a fold an app shows
// of that exchange gives way to its steps.
func (j *chatJournal) writtenSince(ctx context.Context, after int64) ([]orcart.JournalItem, int64, error) {
	var rows []orcart.JournalItem
	if after > 0 {
		near, err := j.before(ctx, after+1, journalNear, func(p *past) bool { return p.prompts > 0 })
		if err != nil {
			return nil, 0, err
		}
		if items := chatItems(near.rows, itemOptions{}); len(items) > 0 {
			start := int64(items[pageStart(near.rows, items, 1, 0)].Seq)
			rows = slices.DeleteFunc(near.rows, func(row orcart.JournalItem) bool { return row.Sequence < start })
		}
	}
	more, to, err := j.forward(ctx, after, j.live, afterItems)
	return append(rows, more...), to, err
}

// inWhatAppsHave says which of the rows touched since an event a catch-up shows, and adds the ones they are paired with.
// A row from before the event is shown where every app has the chat already. An app told of one before that would take
// it for the start of what it has and ask for older pages from there, and never get what lies between; it gets that row
// with the older page.
func (j *chatJournal) inWhatAppsHave(ctx context.Context, after int64, touched []orcart.JournalItem) (rows []orcart.JournalItem, shown func(orcart.JournalItem) bool, err error) {
	oldest, again := after, false
	ids := make(map[string]bool, len(touched))
	for _, row := range touched {
		ids[row.ItemID] = true
		if row.Sequence <= after && len(chatItems([]orcart.JournalItem{row}, itemOptions{})) > 0 {
			oldest, again = min(oldest, row.Sequence), true
		}
	}
	if after == 0 || !again && !halfPaired(touched) {
		return touched, func(orcart.JournalItem) bool { return true }, nil
	}
	near, err := j.before(ctx, after+1, journalNear, func(p *past) bool {
		return p.first <= oldest || p.prompts >= appTurns || p.items >= appItems
	})
	if err != nil {
		return nil, nil, err
	}
	from := int64(0)
	if near.older {
		from = near.first
	}
	items := chatItems(near.rows, itemOptions{})
	if start := max(pageStart(near.rows, items, appTurns, 0), len(items)-appItems); start > 0 && start < len(items) {
		from = int64(items[start].Seq)
	}
	rows = touched
	for _, row := range near.rows {
		if !ids[row.ItemID] {
			rows = append(rows, row)
		}
	}
	return rows, func(row orcart.JournalItem) bool { return ids[row.ItemID] && row.Sequence >= from }, nil
}

// halfPaired: rows may have a change without its call, or an edit without its change, the other half being older and
// not written again.
func halfPaired(rows []orcart.JournalItem) bool {
	of, _ := callChanges(rows)
	for i, row := range rows {
		if row.Body.Kind == journalwire.KindToolCall && len(of[i]) == 0 {
			if tool, _ := chatCall(row.Body.Name, row.Body.Input, row.Body.MCP); mayChangeFiles(tool) {
				return true
			}
		}
		if changeWithoutCall(rows, row) {
			return true
		}
	}
	return false
}

// firstNew is items up to the most new ones (placed after after) a page has, whole rows; end is the place of the last
// one when some were left out, else 0.
func firstNew(items []proto.Item, after int64, most int) (_ []proto.Item, end int64) {
	fresh := 0
	for i, it := range items {
		if int64(it.Seq) <= after {
			continue
		}
		if fresh++; fresh > most && it.Seq != items[i-1].Seq {
			return items[:i], int64(items[i-1].Seq)
		}
	}
	return items, 0
}

// forward are the rows placed after from, up to through or to where there are most of them; to is the place they are
// complete to. Orca reads a journal only backwards, so each read ends a step ahead: there cannot be more rows in a step
// of so many sequence numbers than one read gives. The first step tries the whole way, which mostly fits.
func (j *chatJournal) forward(ctx context.Context, from, through int64, most int) (rows []orcart.JournalItem, to int64, err error) {
	to = from
	for step := through - from; to < through && len(rows) < most; {
		end := min(to+step, through)
		page, err := j.read(ctx, "before", end+1, journalRows)
		if err != nil {
			return nil, 0, err
		}
		if page.HasOlder && step > 1 && firstPlace(page) > to+1 {
			step = min(step/2, journalRows)
			continue
		}
		found := len(rows)
		for _, row := range ownRows(page.Items) {
			if row.Sequence > to {
				rows = append(rows, row)
			}
		}
		if to = end; len(rows)-found < journalRows/2 {
			step *= 2 // few rows here: most events wrote some row again
		}
	}
	return rows, to, nil
}

// stretch is the rows from one place through another: a fold a reader opened, or the rows around a place in the chat.
func (j *chatJournal) stretch(ctx context.Context, from, through int64) (*itemsPage, error) {
	if _, err := j.read(ctx, "tail", 0, 1); err != nil {
		return nil, err
	}
	through = min(through, j.live)
	rows, to, err := j.forward(ctx, max(from-1-journalEdge, 0), min(through+journalEdge, j.live), rangeItems)
	if err != nil {
		return nil, err
	}
	items := chatItems(rows, itemOptions{shown: func(row orcart.JournalItem) bool {
		return row.Sequence >= from && row.Sequence <= through
	}})
	// A change just past the stretch is on its call here; the call of one just before it is the stretch before's.
	items = slices.DeleteFunc(items, func(it proto.Item) bool { return int64(it.Seq) < from })
	items, end := firstNew(items, from-1, rangeItems)
	if to = min(to, through); end > 0 {
		to = end
	}
	before, more := int(from-1), to < through
	out := j.answer(items, to)
	out.FromSeq, out.More = &before, &more
	return out, nil
}

// ---- one item ----

// item answers session.item: one item whole, whose text a page cut.
func (b *Bridge) item(ctx context.Context, orca, id string) (any, error) {
	gone := &rpc.Error{Code: "not_found", Message: "no item " + id}
	place, _, _ := strings.Cut(id, "#")
	seq, err := strconv.ParseInt(place, 10, 64)
	if err != nil || seq <= 0 {
		return nil, gone
	}
	j := &chatJournal{c: b.c, orca: orca}
	var rows []orcart.JournalItem
	at := -1
	for _, edge := range []int64{journalEdge, 0} { // with the change an edit made after it, or alone when long rows follow
		page, err := j.read(ctx, "before", seq+1+edge, journalNear)
		if err != nil {
			return nil, orcaWriteErr(err)
		}
		rows = ownRows(page.Items)
		if at = slices.IndexFunc(rows, func(row orcart.JournalItem) bool { return row.Sequence == seq }); at >= 0 {
			break
		}
	}
	if at < 0 {
		return nil, gone
	}
	call := rows[at].Body.CallID
	for i, row := range rows {
		if !row.Shortened || row.Sequence != seq && (call == "" || changeCall(row) != call) {
			continue
		}
		// An Orca without agentSession.item has no more of the row than the page.
		if whole, err := b.c.JournalRow(ctx, orca, row.ItemID); err == nil && whole != nil {
			rows[i] = *whole
		}
	}
	items := chatItems(rows, itemOptions{whole: true, shown: func(row orcart.JournalItem) bool { return row.Sequence == seq }})
	for _, it := range items {
		if it.ID == id {
			return it, nil
		}
	}
	return nil, gone
}
