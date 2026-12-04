package custodyadapt

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// The kinds a Record names: a parent is a conversation or an agent; a level of a chain is an agent, the session that
// dispatched it, the lead of that session's space, or main.
const (
	kindConversation = "conversation"
	kindAgent        = "agent"
	kindSession      = "session"
	kindLead         = "lead"
	kindMain         = "main"
)

// Record is one party as plain data: Kind "conversation" (Session is the conversation id, Machine empty) or "agent"
// (an agent session on Machine) for a parent, and "agent", "session", "lead" or "main" for a level of a chain.
type Record struct {
	Kind    string
	Machine string
	Session string
}

// Custody is one stored custody fact: the agent session ChildMachine/ChildSession and the party that started it.
type Custody struct {
	ChildMachine string
	ChildSession string
	Parent       Record
}

// Place is one conversation's place in a space, as the manager reads it from its settings and conversation
// registry: Lead is set for the space's supervising conversation.
type Place struct {
	Conversation string
	Space        string
	Lead         bool
}

// Resolve is the chain the agent session childMachine/childSession climbs: facts are custody facts (stored ones first,
// then those read from older sources, so the stored fact wins), places the spaces of the conversations they name, and
// main the main conversation. A fact or place that does not parse is left out; an agent no fact names fails with
// custody's missing failure, so a caller can fall back to main.
func Resolve(main, childMachine, childSession string, facts []Custody, places []Place) outcome.Of[custody.Chain, fail.Fail] {
	return outcome.Then(custody.ParseConversationID(main), func(top custody.ConversationID) outcome.Of[custody.Chain, fail.Fail] {
		return outcome.Then(agentref.ParseRef(childMachine, childSession), func(child agentref.Ref) outcome.Of[custody.Chain, custody.Fail] {
			return custody.Resolve(custody.NewLedger(top, links(facts), rooms(places)), child)
		})
	})
}

// links are the facts that parse, in order.
func links(facts []Custody) []custody.Link {
	out := make([]custody.Link, 0, len(facts))
	for i := range facts {
		if l, f := outcome.Unpack(Link(facts[i])); f == nil {
			out = append(out, l)
		}
	}
	return out
}

// rooms are the places that parse, in order.
func rooms(places []Place) []custody.Room {
	out := make([]custody.Room, 0, len(places))
	for _, p := range places {
		c, cf := outcome.Unpack(custody.ParseConversationID(p.Conversation))
		s, sf := outcome.Unpack(custody.ParseSpaceID(p.Space))
		if cf != nil || sf != nil {
			continue
		}
		seat := custody.SeatMember()
		if p.Lead {
			seat = custody.SeatLead()
		}
		out = append(out, custody.NewRoom(c, s, seat))
	}
	return out
}

// Link is the custody link a fact holds; a fact without its agent or parent, or with a parent kind this version does
// not know, fails.
func Link(c Custody) outcome.Of[custody.Link, fail.Fail] {
	return outcome.Then(agentref.ParseRef(c.ChildMachine, c.ChildSession), func(child agentref.Ref) outcome.Of[custody.Link, fail.Fail] {
		return outcome.Then(Party(c.Parent), func(parent custody.Party) outcome.Of[custody.Link, custody.Fail] {
			return custody.NewLink(child, parent)
		})
	})
}

// Party is a conversation (kind conversation, named by its session alone) or an agent session (kind agent) as a
// custody party. Any other kind is read as an agent only when it names a machine, so an unknown kind from a newer
// manager never makes a conversation answer for an agent it did not start.
func Party(r Record) outcome.Of[custody.Party, fail.Fail] {
	if r.Kind == kindConversation {
		return outcome.Widen(outcome.Map(custody.ParseConversationID(r.Session), custody.PartyConversation))
	}
	return outcome.Widen(outcome.Map(agentref.ParseRef(r.Machine, r.Session), custody.PartyAgent))
}

// Levels is c as records, from the level nearest the agent to main.
func Levels(c custody.Chain) []Record {
	var w levelRecords
	c.Accept(&w)
	return w.records
}

// Log is c for a log line, and only for one.
func Log(c custody.Chain) string {
	out := ""
	for _, l := range Levels(c) {
		if out != "" {
			out += " > "
		}
		out += l.Kind + ":"
		if l.Machine != "" {
			out += l.Machine + "/"
		}
		out += l.Session
	}
	return out
}

// levelRecords writes each level it is told as a record.
type levelRecords struct{ records []Record }

func (w *levelRecords) VisitAgent(a agentref.Ref) {
	var r refParts
	a.Accept(&r)
	w.records = append(w.records, Record{Kind: kindAgent, Machine: r.machine, Session: r.session})
}

func (w *levelRecords) VisitSession(c custody.ConversationID) {
	w.records = append(w.records, Record{Kind: kindSession, Session: c.Wire()})
}

func (w *levelRecords) VisitLead(c custody.ConversationID) {
	w.records = append(w.records, Record{Kind: kindLead, Session: c.Wire()})
}

func (w *levelRecords) VisitMain(c custody.ConversationID) {
	w.records = append(w.records, Record{Kind: kindMain, Session: c.Wire()})
}

// refParts reads a Ref's machine and session.
type refParts struct{ machine, session string }

func (r *refParts) VisitRef(m agentref.MachineID, s agentref.SessionID) {
	r.machine, r.session = m.Wire(), s.Wire()
}
