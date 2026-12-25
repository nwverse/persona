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
	itemID string
	seq    int
	owner  proto.Item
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
		s.byKey[key] = replyPlaceholder{itemID: it.ID, seq: it.Seq, owner: owner}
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
			if it.Seq > old.seq {
				delete(s.byKey, key)
				break
			}
		}
	}
}

func (s *ReplyPlaceholderState) Owner(machineID, sessionID, itemID string) (proto.Item, bool) {
	if s == nil || itemID == "" {
		return proto.Item{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byKey[[2]string{machineID, sessionID}]
	if !ok || p.itemID != itemID {
		return proto.Item{}, false
	}
	return p.owner, true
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
	return p.itemID
}

func (s *ReplyPlaceholderState) Remove(machineID, sessionID, itemID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{machineID, sessionID}
	if p, ok := s.byKey[key]; ok && p.itemID == itemID {
		delete(s.byKey, key)
	}
}

// LatestPageOwner resolves a declared placeholder owner from one authoritative latest-turn page.
type LatestPageOwner func(ctx context.Context, sessionID, itemID string) (proto.Item, bool)

// MarkIncremental settles placeholders in an incremental batch and can answer an empty cached reopen from the
// remembered candidate or a client declaration.
func MarkIncremental(
	ctx context.Context,
	state *ReplyPlaceholderState,
	machineID, sessionID string,
	rows []proto.Item,
	pendingID string,
	call ManagerCall,
	readLatest LatestPageOwner,
) []proto.Item {
	if state == nil || call == nil {
		return rows
	}
	declaredOwner := proto.Item{}
	declaredOK := false
	declaredTried := false
	if pendingID != "" {
		declaredOwner, declaredOK = state.Owner(machineID, sessionID, pendingID)
		if !declaredOK && readLatest != nil {
			declaredTried = true
			declaredOwner, declaredOK = readLatest(ctx, sessionID, pendingID)
		}
	}

	changed := false
	sawPlaceholder := false
	ownerResolved := false
	out := append([]proto.Item(nil), rows...)
	for i := range out {
		it := out[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || !it.RuntimePlaceholder || !transcript.ReplyPlaceholder(it.Text) {
			continue
		}
		sawPlaceholder = true
		owner, ok := state.Owner(machineID, sessionID, it.ID)
		if !ok && !ownerResolved && readLatest != nil {
			ownerResolved = true
			if resolved, found := readLatest(ctx, sessionID, it.ID); found {
				owner, ok = resolved, true
			}
		}
		if !ok {
			continue
		}
		marked, settled := MarkItemWithOwner(ctx, machineID, sessionID, it, owner, call)
		if !settled {
			continue
		}
		out[i] = marked
		changed = true
		state.Remove(machineID, sessionID, it.ID)
	}
	if changed || sawPlaceholder {
		// A row already present in this batch is updated in place. An unresolved or unknown owner must not be
		// appended as a second item with the same ID.
		return out
	}

	candidateID := pendingID
	var owner proto.Item
	ok := false
	if candidateID != "" {
		if candidateID == pendingID && declaredOK {
			owner, ok = declaredOwner, true
		} else {
			owner, ok = state.Owner(machineID, sessionID, candidateID)
			if !ok && readLatest != nil && !(candidateID == pendingID && declaredTried) {
				owner, ok = readLatest(ctx, sessionID, candidateID)
			}
		}
	} else {
		var candidate replyPlaceholder
		candidate, ok = state.Latest(machineID, sessionID)
		if ok {
			owner = candidate.owner
			candidateID = candidate.itemID
		}
	}
	if !ok || candidateSuperseded(state, machineID, sessionID, candidateID, rows) {
		return rows
	}
	marked, settled := MarkItemWithOwner(ctx, machineID, sessionID, placeholderItem(candidateID), owner, call)
	if !settled {
		return rows
	}
	state.Remove(machineID, sessionID, candidateID)
	return append(out, marked)
}

func candidateSuperseded(state *ReplyPlaceholderState, machineID, sessionID, itemID string, rows []proto.Item) bool {
	if state == nil || itemID == "" || len(rows) == 0 {
		return false
	}
	candidate, ok := state.Latest(machineID, sessionID)
	if !ok || candidate.itemID != itemID {
		return false
	}
	for _, it := range rows {
		if it.Seq > candidate.seq && it.ID != itemID {
			return true
		}
	}
	return false
}

func placeholderItem(id string) proto.Item {
	return proto.Item{
		ID: id, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true,
	}
}
