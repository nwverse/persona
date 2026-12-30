package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
)

// DuplicateIndex says which rows of one list another row supersedes, and which row stands for them. The matching is
// source-specific and stays out of the ledger, which only asks.
type DuplicateIndex struct{ found inboxview.LarkDuplicates }

// Hidden reports whether id is superseded by another row in this projection.
func (d DuplicateIndex) Hidden(id string) bool { return d.found.Hidden(id) }

// Linked reports whether id stands for a superseded row.
func (d DuplicateIndex) Linked(id string) bool {
	_, ok := d.found.Related(id)
	return ok
}

// BuildDuplicateIndex projects the items of one list window into the deduplication index. The show predicate is the
// same done-window test the list uses, so a row outside the window never dedupes a visible one.
func BuildDuplicateIndex(items map[string]*InboxItem, all bool, cutoff time.Time, cut inboxview.DoneCut) DuplicateIndex {
	return duplicateIndex(items, all, cutoff, cut, nil)
}

func duplicateIndex(items map[string]*InboxItem, all bool, cutoff time.Time, cut inboxview.DoneCut, attempted func(*InboxItem) bool) DuplicateIndex {
	found := inboxview.FindLarkDuplicates(items, all, func(it *InboxItem) (inboxview.LarkDuplicateCandidate, bool) {
		// FindLarkDuplicates applies the source-family filter itself; here only the kind, the window and connector shape gate.
		if it.Kind != KindMention || it.Connector == nil ||
			!cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.Connector != nil, cutoff, all) {
			return inboxview.LarkDuplicateCandidate{}, false
		}
		keepOwn := it.Follow != nil ||
			it.Handling != nil || it.Agent != nil && (attempted == nil || !attempted(it)) || it.Suggestion != nil || it.Parent != nil ||
			len(it.Handoffs) != 0 || len(it.MergedFrom) != 0 || it.FolderBy == PathByUser || it.TitleBy == TitleByUser
		return inboxview.NewLarkDuplicateCandidate(
			it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Last, it.Preview, it.Context,
			it.UpdatedAt, it.Connector.Tags, it.Connector.CanReply,
			it.Section() == TierAction, it.DoneAt == nil, keepOwn,
		), true
	})
	return DuplicateIndex{found: found}
}

// ApplyDuplicateLink appends the surviving-row reference to the item when it is not already related.
func ApplyDuplicateLink(it *InboxItem, idx DuplicateIndex) {
	ref, ok := idx.found.Related(it.ID)
	if !ok {
		return
	}
	for _, r := range it.Related {
		if r.ID == ref.ID() {
			return
		}
	}
	it.Related = append(it.Related, InboxRelated{ID: ref.ID(), Title: ref.Title(), Source: ref.Source()})
}

// ForwardAttempted ties a receipt or retry to this exact version of the row.
func (it *InboxItem) ForwardAttempted(attempts map[[2]string]bool) bool {
	return attempts[[2]string{it.ID, it.Last}] || it.TodoForward != nil && it.TodoForward.Last == it.Last
}

// DuplicateForwards maps a redundant row to the candidate that would replace
// it. An empty replacement means the peer already owns this delivery, even
// if that peer is no longer eligible. A retry must use its original ID.
func DuplicateForwards(mentions map[string]*InboxItem, attempts map[[2]string]bool) map[string]string {
	// Forwarded creates an Agent link. Ignore that presentation-only reason
	// to keep both rows visible when checking an already attempted mention.
	attempted := func(it *InboxItem) bool { return it.ForwardAttempted(attempts) }
	idx := duplicateIndex(mentions, true, time.Time{}, inboxview.DoneCut{}, attempted)
	duplicates := map[string]string{}
	for id, it := range mentions {
		if peer, ok := idx.found.Related(id); ok {
			switch {
			case attempted(mentions[peer.ID()]):
				duplicates[id] = ""
			case attempted(it):
				duplicates[peer.ID()] = ""
			default:
				duplicates[peer.ID()] = id
			}
		}
	}
	return duplicates
}
