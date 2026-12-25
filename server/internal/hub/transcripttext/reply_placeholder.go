package transcripttext

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ReplyPlaceholderState remembers the latest unresolved placeholder per assistant session.
type ReplyPlaceholderState struct {
	mu    sync.Mutex
	byKey map[[2]string]replyPlaceholder
}

type replyPlaceholder struct {
	item  proto.Item
	owner proto.Item
}

func NewReplyPlaceholderState() *ReplyPlaceholderState {
	return &ReplyPlaceholderState{byKey: map[[2]string]replyPlaceholder{}}
}

func (s *ReplyPlaceholderState) Record(machineID, sessionID string, items []proto.Item) {
	if s == nil || machineID == "" || sessionID == "" || len(items) == 0 {
		return
	}
	key := [2]string{machineID, sessionID}
	from := 0
	found := false
	for i := range items {
		it := items[i]
		if it.Role == "user" && it.ToolUseID == "" && !it.Withdrawn &&
			(it.Kind == proto.KindText || it.Kind == proto.KindImage) && !it.Wake && !it.Queued {
			from = i
		}
	}
	for i := from; i < len(items); i++ {
		it := items[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || !it.RuntimePlaceholder || !transcript.ReplyPlaceholder(it.Text) {
			continue
		}
		owner, ok := PlaceholderOwner(items, i)
		if !ok {
			continue
		}
		s.mu.Lock()
		s.byKey[key] = replyPlaceholder{item: it, owner: owner}
		s.mu.Unlock()
		found = true
	}
	if found {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.byKey[key]; ok {
		for _, it := range items {
			if it.Seq > old.item.Seq {
				delete(s.byKey, key)
				break
			}
		}
	}
}

func (s *ReplyPlaceholderState) Latest(machineID, sessionID string) (replyPlaceholder, bool) {
	if s == nil {
		return replyPlaceholder{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byKey[[2]string{machineID, sessionID}]
	return p, ok
}

func (s *ReplyPlaceholderState) LatestID(machineID, sessionID string) string {
	p, ok := s.Latest(machineID, sessionID)
	if !ok {
		return ""
	}
	return p.item.ID
}

func (s *ReplyPlaceholderState) Remove(machineID, sessionID, itemID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{machineID, sessionID}
	if p, ok := s.byKey[key]; ok && p.item.ID == itemID {
		delete(s.byKey, key)
	}
}

// ReadLatest records pending replies from one authoritative latest-turn page.
type ReadLatest func(ctx context.Context, sessionID string)

// MarkIncremental settles placeholders in an incremental batch and can answer an empty cached reopen from the
// remembered candidate or a client declaration.
func MarkIncremental(
	ctx context.Context,
	state *ReplyPlaceholderState,
	machineID, sessionID string,
	rows []proto.Item,
	pendingID string,
	call ManagerCall,
	readLatest ReadLatest,
) []proto.Item {
	if state == nil || call == nil {
		return rows
	}
	// Resolve the item and its owner together, even after the hub loses its index.
	read := false
	resolve := func(id string) (replyPlaceholder, bool) {
		p, ok := state.Latest(machineID, sessionID)
		if id == "" {
			return p, ok
		}
		if (!ok || p.item.ID != id) && !read && readLatest != nil {
			read = true
			readLatest(ctx, sessionID)
			p, ok = state.Latest(machineID, sessionID)
		}
		return p, ok && p.item.ID == id
	}

	sawPlaceholder := false
	out := append([]proto.Item(nil), rows...)
	for i := range out {
		it := out[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || !it.RuntimePlaceholder || !transcript.ReplyPlaceholder(it.Text) {
			continue
		}
		sawPlaceholder = true
		pending, ok := resolve(it.ID)
		if !ok {
			continue
		}
		marked, settled := MarkItemWithOwner(ctx, machineID, sessionID, it, pending.owner, call)
		if !settled {
			continue
		}
		out[i] = marked
		state.Remove(machineID, sessionID, it.ID)
	}
	if sawPlaceholder {
		// A row already present in this batch is updated in place. An unresolved or unknown owner must not be
		// appended as a second item with the same ID.
		return out
	}

	candidate, ok := resolve(pendingID)
	if !ok || candidate.item.ID == "" {
		return rows
	}
	for _, it := range rows {
		if it.ID == candidate.item.ID || it.Seq > candidate.item.Seq {
			return rows
		}
	}
	marked, settled := MarkItemWithOwner(ctx, machineID, sessionID, candidate.item, candidate.owner, call)
	if !settled {
		return rows
	}
	state.Remove(machineID, sessionID, candidate.item.ID)
	return append(out, marked)
}
