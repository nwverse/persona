package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Kept messages are watched (#22428; the follow-up stalls audit, section 6). conversation_send keeps a message for its
// receiver without waking it (wake: false, or a wake the per-sender cap deferred, relay_later.go and
// conversation_fanout.go), and it goes in with the next message that receiver gets for anything else. A receiver
// nothing else wakes never reads it, so a kept message is part of custody, not a side buffer:
//
//   - Each one carries a look-by time (relayLookBy after it was kept). Still unread then, the conversation that answers
//     for its receiver (the lead of the receiver's space, or main; custody.ResolveConversation) is told once, in one
//     notice per sweep for all that came due (a Notice: it informs, and the receiver itself is not woken). A receiver
//     nobody answers for above it (main itself) has its sender told instead.
//   - A deferred wake the relay refuses for good (a hop cap, a round trip cut) is told to its sender, who was promised
//     the wake; the message stays kept and its look-by still applies.
//   - A kept message that leaves unread, because it expired (relayLaterKeep) or too many waited (relayLaterMax), is told
//     to its sender instead of dropped silently.
//
// The notes for senders are saved with the relay state (relayState.KeptNotes) in the same write that marks or drops
// the message, and told by the next sweep (superviseLoop), so a restart in between loses none. Each note is told once.

const (
	// relayKeptTool marks a notice about kept messages (relayMsg.Tool); relayMsg.From is then the receiver of the
	// first message it names. It is Persona's own notice: refused in turn, it leaves.
	relayKeptTool = "relay_kept"
	// relayLookBy is how long after it was kept a message is to have been read.
	relayLookBy = 24 * time.Hour
	// relayKeptNotesMax bounds the notes waiting for a sweep; past it the oldest go.
	relayKeptNotesMax = 200
	// keptExcerpt is how much of a kept message a notice quotes.
	keptExcerpt = 120
)

// Why a kept message is told (prompts.RelayKeptItem.Why).
const (
	keptUnread      = "unread"
	keptWakeRefused = "wake_refused"
	keptExpired     = "expired"
	keptOverflow    = "overflow"
)

// relayKeptNote is one kept message someone is to be told about: why, its receiver (To), its sender, when it was sent,
// its look-by time, the relay's reason for a refused wake, and how its words began.
type relayKeptNote struct {
	Why       string    `json:"why"`
	To        string    `json:"to"`
	From      string    `json:"from"`
	FromTitle string    `json:"from_title,omitempty"`
	At        time.Time `json:"at"`
	LookBy    time.Time `json:"look_by,omitzero"`
	Reason    string    `json:"reason,omitempty"`
	Excerpt   string    `json:"excerpt,omitempty"`
}

// keptSend: m is a message conversation_send kept for another conversation, the kind a look-by and these notes watch.
func (m relayMsg) keptSend() bool {
	return m.Tool == "conversation_send" && m.From != ""
}

// sameKept says whether a and b are the same kept message, whatever its look-by notice did meanwhile: a carry
// reservation copied before the sweep marked it still settles it.
func sameKept(a, b relayMsg) bool {
	a.LookByTold = b.LookByTold
	return a == b
}

func keptNoteOf(why, to string, m relayMsg) relayKeptNote {
	return relayKeptNote{Why: why, To: to, From: m.From, FromTitle: m.FromTitle, At: m.At, LookBy: m.LookBy,
		Excerpt: clip(oneLine(m.Text), keptExcerpt)}
}

// noteKeptLocked saves for the next sweep that m, kept for to, is to be told (why); b.mu is held and the caller saves.
func (s *Service) noteKeptLocked(why, to string, m relayMsg, reason string) {
	if !m.keptSend() || m.From == to {
		return
	}
	n := keptNoteOf(why, to, m)
	n.Reason = clip(oneLine(reason), keptExcerpt)
	b := &s.relays
	b.st.KeptNotes = append(b.st.KeptNotes, n)
	if over := len(b.st.KeptNotes) - relayKeptNotesMax; over > 0 {
		b.st.KeptNotes = slices.Clone(b.st.KeptNotes[over:])
	}
	if why == keptExpired || why == keptOverflow {
		s.handoffDropped(to, handoffKept, m.At)
	}
}

// sweepKeptRelays tells what came due about kept messages (superviseLoop): every kept message still unread past its
// look-by time, once, to the conversation that answers for its receiver, and the saved notes to their senders.
func (s *Service) sweepKeptRelays(ctx context.Context, now time.Time) {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return
	}
	s.pruneRelayLaterLocked(now)
	notes := b.st.KeptNotes
	var due []relayKeptNote
	for to, q := range b.st.Later {
		for i := range q {
			m := &q[i]
			if !m.keptSend() || m.LookBy.IsZero() || m.LookByTold || now.Before(m.LookBy) {
				continue
			}
			m.LookByTold = true
			due = append(due, keptNoteOf(keptUnread, to, *m))
		}
	}
	if len(notes) == 0 && len(due) == 0 {
		b.mu.Unlock()
		return
	}
	b.st.KeptNotes = nil
	if err := s.saveRelayLocked(); err != nil {
		b.loaded = false // reloaded before the next sweep, which tells them then
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	tell := map[string][]relayKeptNote{}
	var order []string
	add := func(to string, n relayKeptNote) {
		if to == "" || to == n.To {
			return
		}
		if _, ok := tell[to]; !ok {
			order = append(order, to)
		}
		tell[to] = append(tell[to], n)
	}
	for _, n := range notes {
		add(n.From, n)
	}
	for _, n := range due {
		holder := s.keptCustodian(ctx, n.To)
		if holder == "" || holder == n.To {
			holder = n.From // nobody answers for the receiver above it: its sender looks again
		}
		add(holder, n)
		s.workEvent("", n.To, "kept_unread", map[string]any{"look_by": n.LookBy.UTC().Format(time.RFC3339)})
	}
	for _, to := range order {
		s.tellKept(ctx, to, tell[to], now)
	}
}

// keptCustodian is the conversation that answers for conversation to: the first level above it on its custody chain
// (the lead of its space, or main); "" when to is main or no main is set.
func (s *Service) keptCustodian(ctx context.Context, to string) string {
	main := s.settings(ctx).Main
	if main == "" || to == main {
		return ""
	}
	var facts custodyadapt.Facts
	s.custodyPlaces(ctx, map[string]bool{to: true}, &facts)
	chain, f := kitoutcome.Unpack(facts.ResolveConversation(main, to))
	if f != nil {
		return main
	}
	for _, r := range custodyadapt.Levels(chain) {
		if r.Session != "" && r.Session != to {
			return r.Session
		}
	}
	return main
}

// tellKept gives conversation to one notice about notes, in the owner's language and local time.
func (s *Service) tellKept(ctx context.Context, to string, notes []relayKeptNote, now time.Time) {
	loc := s.location(ctx)
	main := s.settings(ctx).Main
	machine := s.directionMachine(ctx, s.settings(ctx), to)
	items := make([]prompts.RelayKeptItem, 0, len(notes))
	for _, n := range notes {
		title := short(n.To)
		if c, ok := s.session(ctx, s.directionMachine(ctx, s.settings(ctx), n.To), n.To); ok {
			title = conversationName(c, main)
		}
		item := prompts.RelayKeptItem{Why: n.Why, To: n.To, ToTitle: title, FromTitle: n.FromTitle,
			At: n.At.In(loc).Format("01-02 15:04"), Reason: n.Reason, Excerpt: n.Excerpt}
		if !n.LookBy.IsZero() {
			item.LookBy = n.LookBy.In(loc).Format("01-02 15:04")
		}
		items = append(items, item)
	}
	text := prompts.RenderRelayKept(prompts.RelayKept{Language: answerLanguage(s.hello(ctx).Locale), Items: items})
	s.relayOrQueueOn(ctx, machine, to, relayMsg{From: notes[0].To, FromTitle: "Persona", Tool: relayKeptTool, Text: text,
		At: now.UTC()})
}
