package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Several queued system messages of one kind go into the conversation as one turn (#20894). Only two kinds join:
// extension events (extension_event.go) and the results of approvals (approval_journal.go). Everything else, the
// owner's own answers and a detached approval's one-time continuation included, goes one per turn.
//
// How it works. The messages are joined when they are queued, not when they are delivered. A message that arrives
// while an earlier one of its kind still waits, untouched, in the same conversation's queue is folded into that one:
// the queued message then stands for several (relayMsg.Parts keeps them, one entry each), its text is rendered again
// from all of them, and it is an ordinary relay message from then on. Delivery does not know the difference: it sends
// the text under the id relayMsgID makes from that text, so a turn with another set of members has another id and the
// node's once_id log cannot swallow it, and a failure, a doubt, a restart and a refusal go through the paths a single
// message goes through.
//
// What may be joined. Only a message with no send behind it: no TriedAt, no doubt, no look, and not Attempted, the mark
// tryQueuedRelayText sets before every queued send and a direct send that failed leaves on the message it queues (a
// send that failed outright still may have gone in, and the node knows that text under that id). Not the message that
// is going in now (the head of a queue being drained), and not once its turn is full: relayBatchMost members or
// relayBatchRunes characters. Nothing already queued is joined by this, only the one that arrives: a queue that holds
// separate messages from before keeps them separate.
const (
	// relayBatchMost is the most messages one turn carries. Eight is the bound of extEventQueueMost (10) rounded down
	// to what one prompt can weigh: a burst of events from one source (a monitor that fires many keys) is one turn or
	// two, and a model still reads every frame (a larger batch makes the later frames easier to skim past).
	relayBatchMost = 8
	// relayBatchRunes is the most characters the members' texts add up to. A message that would take the turn past it
	// is queued as its own. An extension event is up to ~5,000 characters.
	relayBatchRunes = 16000
	// Event writers trim their keys, so they cannot replace a batch under this key. Older managers keep Key when
	// saving the queue, so the member JSON there survives even when they drop Parts.
	relayBatchKeyPrefix = "\nrelay-batch:"
)

// relayPart is one member of a joined message.
type relayPart struct {
	ID        string    `json:"id"` // what relayMsgID said of it alone: the journal knows an approval result by it
	From      string    `json:"from"`
	FromTitle string    `json:"from_title,omitempty"`
	Key       string    `json:"key,omitempty"`
	Title     string    `json:"title,omitempty"`
	State     string    `json:"state,omitempty"`
	At        time.Time `json:"at,omitzero"`
	Text      string    `json:"text"`
	Marker    string    `json:"marker,omitempty"` // an approval result's marker
}

// relayBatchKind is the kind of message that can be joined, "" for the ones that never are.
func (m relayMsg) relayBatchKind() string {
	switch {
	case m.Owner, m.Withdrawn, m.Interject, m.Internal, m.Quote != nil, m.Chat != nil, m.Handover != "", m.Answers != "",
		m.TodoDeliveryID != "", m.Card != "", !m.Due.IsZero(), m.Continuation:
		return ""
	case m.Tool == extensionEventTool:
		return extensionEventTool
	case m.Tool == askAnswerTool && strings.HasPrefix(m.From, approvalResultFrom) && m.ApprovalResultMarker != "":
		return askAnswerTool
	}
	return ""
}

// untried: no send of it may have gone in, and none was tried, so no id of it is known to the node.
func (m relayMsg) untried() bool {
	return !m.Attempted && m.TriedAt.IsZero() && m.DoubtedAt.IsZero() && m.Looks == 0 && m.LookAfter.IsZero() && !m.DeliveryQueued && m.ConfirmFails == 0
}

// partOf is message m as the one member it is.
func partOf(to string, m relayMsg) relayPart {
	return relayPart{ID: relayMsgID(to, m), From: m.From, FromTitle: m.FromTitle, Key: m.Key, Title: m.Title, State: m.State, At: m.At,
		Text: m.Text, Marker: m.ApprovalResultMarker}
}

// parts are the members m stands for, in order: m itself when it is one message.
func (m relayMsg) parts(to string) []relayPart {
	if m.Parts != "" {
		var out []relayPart
		if json.Unmarshal([]byte(m.Parts), &out) == nil && len(out) > 0 {
			return out
		}
	}
	return []relayPart{partOf(to, m)}
}

// holdsID: m is the message with delivery id id, or stands for it.
func (m relayMsg) holdsID(to, id string) bool {
	if m.Parts == "" {
		return false
	}
	for _, p := range m.parts(to) {
		if p.ID == id {
			return true
		}
	}
	return false
}

var severityRank = map[string]int{"info": 0, "warning": 1, "critical": 2}

// composed is base made to stand for parts: the identity it has in the queue (its place, its clock, its queue wait)
// stays, its words are those of the members, in order. One member left is the plain message it was.
func (base relayMsg) composed(parts []relayPart) relayMsg {
	m := base
	m.OnceID = "" // its id is the one relayMsgID makes from its text: another set of members is another id
	first := parts[0]
	m.From, m.Key, m.At, m.State = first.From, first.Key, first.At, first.State
	if len(parts) == 1 {
		m.Parts, m.FromTitle, m.Title, m.Text, m.ApprovalResultMarker = "", first.FromTitle, first.Title, first.Text, first.Marker
		return m
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		panic(err) // only strings and a time
	}
	m.Parts = string(raw)
	m.Key = relayBatchKeyPrefix + m.Parts
	var names, titles []string
	for _, p := range parts {
		if p.FromTitle != "" && !slices.Contains(names, p.FromTitle) {
			names = append(names, p.FromTitle)
		}
		if p.Title != "" {
			titles = append(titles, p.Title)
		}
		if severityRank[p.State] > severityRank[m.State] {
			m.State = p.State
		}
	}
	m.FromTitle = cutRunes(strings.Join(names, ", "), extEventNameMost)
	m.Title = cutRunes(strings.Join(titles, " / "), 200)
	if base.Tool == extensionEventTool {
		texts := make([]string, len(parts))
		for i, p := range parts {
			texts[i] = p.Text
		}
		m.Text = prompts.RenderExtensionEventBatch(texts)
		return m
	}
	// Approval results keep the marker of each, one after the other, with no source and no wrapper: the turn reads as
	// the sum of the results (relayDeliveryText puts the first marker before it), as it would one by one.
	m.ApprovalResultMarker = first.Marker
	text := first.Text
	for _, p := range parts[1:] {
		text += "\n\n" + p.Marker + "\n" + p.Text
	}
	m.Text = text
	return m
}

func partsRunes(parts []relayPart) int {
	n := 0
	for _, p := range parts {
		n += utf8.RuneCountInString(p.Text) + utf8.RuneCountInString(p.Marker)
	}
	return n
}

// coalesceLocked folds msg, which is about to be queued for conversation to, into the first queued message it may join
// (see the top of this file) and says which one, with that message as it was so a failed save can put it back. b.mu is
// held. false: msg is queued as a message of its own.
func (b *relayBook) coalesceLocked(to string, msg relayMsg) (target int, before relayMsg, ok bool) {
	kind := msg.relayBatchKind()
	if kind == "" || msg.Parts != "" || !msg.untried() {
		return 0, relayMsg{}, false
	}
	q := b.st.Queue[to]
	for i, m := range q {
		if m.relayBatchKind() != kind || m.Private != msg.Private || !m.untried() || i == 0 && b.draining[to] {
			continue
		}
		parts := m.parts(to)
		if len(parts) >= relayBatchMost {
			continue
		}
		parts = append(parts, partOf(to, msg))
		if partsRunes(parts) > relayBatchRunes {
			continue
		}
		q[i] = m.composed(parts)
		return i, m, true
	}
	return 0, relayMsg{}, false
}

// replacePart finds a waiting member with the same extension and key that is no newer than msg. A direct send can
// take long enough for a newer event to queue. The member is removed if msg needs to wait separately to preserve
// its original send state or keep the batch within its budget.
func (m relayMsg) replacePart(to string, msg relayMsg) (next relayMsg, found, joined bool) {
	parts := m.parts(to)
	if len(parts) < 2 {
		return m, false, false
	}
	k := slices.IndexFunc(parts, func(p relayPart) bool {
		return p.From == msg.From && p.Key == msg.Key && !p.At.After(msg.At)
	})
	if k < 0 {
		return m, false, false
	}
	if msg.untried() {
		parts[k] = partOf(to, msg)
		if partsRunes(parts) <= relayBatchRunes {
			return m.composed(parts), true, true
		}
	}
	return m.composed(slices.Delete(parts, k, k+1)), true, false
}
