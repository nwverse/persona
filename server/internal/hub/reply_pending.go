package hub

import (
	"sync"

	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// replyPlaceholderState remembers the unresolved synthetic placeholder in a recent assistant page. Assistant sessions
// are not stored in sessioncache; this bounded index lets an incremental read recover the owner without another full
// turn read and lets a recovery event republish one item.
type replyPlaceholderState struct {
	mu    sync.Mutex
	byKey map[[2]string]replyPlaceholder
}

type replyPlaceholder struct {
	itemID string
	seq    int
	owner  proto.Item
}

func newReplyPlaceholderState() *replyPlaceholderState {
	return &replyPlaceholderState{byKey: map[[2]string]replyPlaceholder{}}
}

func (s *replyPlaceholderState) recordLatestTurn(machineID, sessionID string, items []proto.Item) {
	if s == nil || machineID == "" || sessionID == "" || len(items) == 0 {
		return
	}
	key := [2]string{machineID, sessionID}
	lastUser := -1
	for i := range items {
		it := items[i]
		if it.Role == "user" && it.ToolUseID == "" && !it.Withdrawn &&
			(it.Kind == proto.KindText || it.Kind == proto.KindImage) && !it.Wake && !it.Queued {
			lastUser = i
		}
	}
	if lastUser < 0 {
		lastUser = 0
	}
	for i := lastUser; i < len(items); i++ {
		it := items[i]
		if it.Role != "assistant" || !it.RuntimePlaceholder || !transcript.ReplyPlaceholder(it.Text) {
			continue
		}
		owner, ok := transcripttext.PlaceholderOwner(items, i)
		if !ok {
			continue
		}
		s.mu.Lock()
		s.byKey[key] = replyPlaceholder{itemID: it.ID, seq: it.Seq, owner: owner}
		s.mu.Unlock()
	}
}

func (h *Hub) recordReplyPlaceholders(m *Machine, sid string, items []proto.Item) {
	if h == nil || m == nil || m.replyPending == nil {
		return
	}
	row, listed := m.session(sid)
	if !listed || !m.isAssistant(row) {
		return
	}
	m.replyPending.recordLatestTurn(m.cfg.ID, sid, items)
}

func (s *replyPlaceholderState) owner(machineID, sessionID, itemID string) (proto.Item, bool) {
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

func (s *replyPlaceholderState) latestPlaceholderID(machineID, sessionID string) string {
	p, ok := s.latest(machineID, sessionID)
	if !ok {
		return ""
	}
	return p.itemID
}

func (s *replyPlaceholderState) latest(machineID, sessionID string) (replyPlaceholder, bool) {
	if s == nil {
		return replyPlaceholder{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byKey[[2]string{machineID, sessionID}]
	return p, ok
}

func (s *replyPlaceholderState) remove(machineID, sessionID, itemID string) {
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
