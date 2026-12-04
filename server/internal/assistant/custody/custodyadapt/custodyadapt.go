package custodyadapt

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Record is one conversation's place in a space, as the manager reads it from its settings and conversation
// registry: Lead is set for the space's supervising conversation.
type Record struct {
	Conversation string
	Space        string
	Lead         bool
}

// Resolve is the chain the agent session childMachine/childSession climbs: rows are custody records (stored ones
// first, then those read from older sources, so the stored record wins), rooms the spaces of the conversations they
// name, and main the main conversation. A row or room that does not parse is left out; an agent no row names fails
// with custody's missing failure, so a caller can fall back to main.
func Resolve(main, childMachine, childSession string, rows []db.CustodyRow, rooms []Record) outcome.Of[custody.Chain, fail.Fail] {
	return outcome.Then(custody.ParseConversationID(main), func(top custody.ConversationID) outcome.Of[custody.Chain, fail.Fail] {
		return outcome.Then(agentref.ParseRef(childMachine, childSession), func(child agentref.Ref) outcome.Of[custody.Chain, custody.Fail] {
			return custody.Resolve(custody.NewLedger(top, links(rows), places(rooms)), child)
		})
	})
}

// links are the rows that parse, in order.
func links(rows []db.CustodyRow) []custody.Link {
	out := make([]custody.Link, 0, len(rows))
	for i := range rows {
		if l, f := outcome.Unpack(Link(rows[i])); f == nil {
			out = append(out, l)
		}
	}
	return out
}

// places are the rooms that parse, in order.
func places(rooms []Record) []custody.Room {
	out := make([]custody.Room, 0, len(rooms))
	for _, r := range rooms {
		c, cf := outcome.Unpack(custody.ParseConversationID(r.Conversation))
		s, sf := outcome.Unpack(custody.ParseSpaceID(r.Space))
		if cf != nil || sf != nil {
			continue
		}
		seat := custody.SeatMember()
		if r.Lead {
			seat = custody.SeatLead()
		}
		out = append(out, custody.NewRoom(c, s, seat))
	}
	return out
}

// Link is the custody link a stored row holds; a row without its agent or parent, or with a parent kind this version
// does not know, fails.
func Link(r db.CustodyRow) outcome.Of[custody.Link, fail.Fail] {
	return outcome.Then(agentref.ParseRef(r.ChildMachine, r.ChildSession), func(child agentref.Ref) outcome.Of[custody.Link, fail.Fail] {
		return outcome.Then(Party(r.ParentKind, r.ParentMachine, r.ParentSession), func(parent custody.Party) outcome.Of[custody.Link, custody.Fail] {
			return custody.NewLink(child, parent)
		})
	})
}

// Party is a conversation (kind conversation, named by its session alone) or an agent session (kind agent) as a
// custody party. Any other kind is read as an agent only when it names a machine, so an unknown kind from a newer
// manager never makes a conversation answer for an agent it did not start.
func Party(kind, machine, session string) outcome.Of[custody.Party, fail.Fail] {
	if kind == db.CustodyParentConversation {
		return outcome.Widen(outcome.Map(custody.ParseConversationID(session), custody.PartyConversation))
	}
	return outcome.Widen(outcome.Map(agentref.ParseRef(machine, session), custody.PartyAgent))
}

// Levels is c as rows, from the level nearest the agent to main.
func Levels(c custody.Chain) []db.CustodyLevel {
	var w levelRows
	c.Accept(&w)
	return w.rows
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

// levelRows writes each level it is told as a row.
type levelRows struct{ rows []db.CustodyLevel }

func (w *levelRows) VisitAgent(a agentref.Ref) {
	var r refParts
	a.Accept(&r)
	w.rows = append(w.rows, db.CustodyLevel{Kind: "agent", Machine: r.machine, Session: r.session})
}

func (w *levelRows) VisitSession(c custody.ConversationID) {
	w.rows = append(w.rows, db.CustodyLevel{Kind: "session", Session: c.Wire()})
}

func (w *levelRows) VisitLead(c custody.ConversationID) {
	w.rows = append(w.rows, db.CustodyLevel{Kind: "lead", Session: c.Wire()})
}

func (w *levelRows) VisitMain(c custody.ConversationID) {
	w.rows = append(w.rows, db.CustodyLevel{Kind: "main", Session: c.Wire()})
}

// refParts reads a Ref's machine and session.
type refParts struct{ machine, session string }

func (r *refParts) VisitRef(m agentref.MachineID, s agentref.SessionID) {
	r.machine, r.session = m.Wire(), s.Wire()
}
