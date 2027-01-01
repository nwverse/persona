package sharedelegation

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// FirstReplySendID is the ledger key for the first owner input a conversation start vouches for (#7891).
const FirstReplySendID = assistantwire.FirstReplyAnswerAgainID

type humanSend struct {
	words      string
	at         time.Time
	line       string
	void       bool
	replyAsked bool
	replyOnly  bool
}

func (sent humanSend) matches(text string, picture bool, line string) bool {
	return line != "" && !sent.void && time.Since(sent.at) <= HumanSendsKeep &&
		(sent.line == "" || sent.line == line) &&
		(picture || strings.Contains(HumanWords(WithoutContext(text), 1<<20), sent.words))
}

// HumanSends tracks hub-vouched human sends per conversation so turn-provenance checks can distinguish owner-initiated
// app inputs from model/relay/extension messages. The zero value is ready to use.
type HumanSends struct {
	mu sync.Mutex
	m  map[string]map[string]humanSend
}

// Reset clears every recorded human send (used by tests to simulate restart or unvouched transcripts).
func (h *HumanSends) Reset() {
	h.mu.Lock()
	h.m = nil
	h.mu.Unlock()
}

// Note records a hub-vouched owner send for session under id.
func (h *HumanSends) Note(session, id, text string) { h.record(session, id, text, false) }

// NoteForReply records a hub-vouched send that only vouches for missing-reply detection and first-turn checks.
func (h *HumanSends) NoteForReply(session, id, text string) { h.record(session, id, text, true) }

// MarkReplyOnly downgrades (session, id) so it can no longer vouch for owner-initiated actions.
func (h *HumanSends) MarkReplyOnly(session, id string) {
	if session == "" || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.m[session]
	sent, ok := ids[id]
	if !ok || sent.void {
		return
	}
	sent.replyOnly = true
	ids[id] = sent
}

func (h *HumanSends) record(session, id, text string, replyOnly bool) {
	if session == "" || id == "" {
		return
	}
	words := HumanWords(WithoutContext(text), HumanWordsMost)
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.sessionLocked(session)
	if sent, ok := ids[id]; ok { // the same id again: the same message (the node sends it once), else nothing
		if sent.words != words {
			sent.void = true
		}
		sent.replyOnly = sent.replyOnly || replyOnly
		ids[id] = sent
		return
	}
	makeHumanRoomLocked(ids, true)
	ids[id] = humanSend{words: words, at: time.Now(), replyOnly: replyOnly}
}

// VoidSend marks (session, id) void so it cannot match any subsequent turn check.
func (h *HumanSends) VoidSend(session, id string) {
	if session == "" || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.m[session]) == 0 {
		return
	}
	ids := h.sessionLocked(session)
	sent, ok := ids[id]
	if !ok {
		if len(ids) == 0 || !makeHumanRoomLocked(ids, false) {
			return
		}
		sent.at = time.Now()
	}
	sent.void = true
	ids[id] = sent
}

// sessionLocked returns session's sends after pruning stale entries. h.mu held.
func (h *HumanSends) sessionLocked(session string) map[string]humanSend {
	now := time.Now()
	if h.m == nil {
		h.m = map[string]map[string]humanSend{}
	}
	ids := h.m[session]
	if ids == nil {
		for k, other := range h.m {
			fresh := false
			for _, sent := range other {
				if now.Sub(sent.at) <= HumanSendsKeep {
					fresh = true
					break
				}
			}
			if !fresh {
				delete(h.m, k)
			}
		}
		ids = map[string]humanSend{}
		h.m[session] = ids
	}
	for k, sent := range ids {
		if now.Sub(sent.at) > HumanSendsKeep {
			delete(ids, k)
		}
	}
	return ids
}

// makeHumanRoomLocked makes room for one more entry in ids (capped at HumanSendsMost): oldest void first, then oldest
// vouched when vouched is true. h.mu held.
func makeHumanRoomLocked(ids map[string]humanSend, vouched bool) bool {
	if len(ids) < HumanSendsMost {
		return true
	}
	oldest, oldestAt := "", time.Time{}
	for _, voidOnly := range []bool{true, false} {
		if !voidOnly && !vouched {
			break
		}
		for k, sent := range ids {
			if voidOnly && !sent.void {
				continue
			}
			if oldest == "" || sent.at.Before(oldestAt) {
				oldest, oldestAt = k, sent.at
			}
		}
		if oldest != "" {
			delete(ids, oldest)
			return true
		}
	}
	return false
}

// Has reports whether id is a hub-vouched send into session whose words and transcript line match.
func (h *HumanSends) Has(session, id, text string, picture bool, line string) bool {
	if session == "" || id == "" || id == FirstReplySendID {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sent, ok := h.m[session][id]
	if !ok || sent.replyOnly || !sent.matches(text, picture, line) {
		return false
	}
	if sent.line == "" {
		sent.line = line
		h.m[session][id] = sent
	}
	return true
}

// HasFirst verifies the very first human message of a brand-new user-opened conversation (recorded under
// FirstReplySendID because the first transcript line has no client_msg_id; #5200).
func (h *HumanSends) HasFirst(session, text, line string) bool {
	if session == "" || line == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := h.m[session]
	if len(ids) != 1 {
		return false
	}
	sent, ok := ids[FirstReplySendID]
	if !ok || sent.words == "" || !sent.matches(text, false, line) {
		return false
	}
	if sent.line == "" {
		sent.line = line
		ids[FirstReplySendID] = sent
	}
	return true
}

// ClaimReply checks the owner input and records the reply-check attempt atomically.
func (h *HumanSends) ClaimReply(session string, owner proto.Item) bool {
	id := owner.ClientMsgID
	if id == FirstReplySendID {
		return false
	}
	if id == "" {
		id = FirstReplySendID
	}
	line := HandoffLine(owner.ID)
	h.mu.Lock()
	defer h.mu.Unlock()
	sent, ok := h.m[session][id]
	if !ok || sent.replyAsked || !sent.matches(owner.Text, false, line) {
		return false
	}
	sent.line, sent.replyAsked = line, true
	h.m[session][id] = sent
	return true
}
