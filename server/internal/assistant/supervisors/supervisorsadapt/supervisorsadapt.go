package supervisorsadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/supervisors"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Record is the stored seat: plain and tagged, owned by this adapter.
type Record struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
}

// Restore is the stored seat r holds: a part that does not parse fails with supervisors's failure, and a stored word
// this adapter does not know goes in as the zero value, which supervisors refuses.
func Restore(r Record) (out outcome.Of[supervisors.Seat, fail.Fail]) {
	id, f := outcome.Unpack(supervisors.ParseConversationID(r.ID))
	if f != nil {
		return out.Err(f)
	}
	return outcome.Widen(supervisors.RestoreSeat(id, storedScope(r.Scope)))
}

// Store is x as stored.
func Store(x supervisors.Seat) Record {
	var r recorder
	x.Accept(&r)
	return r.record
}

// recorder fills a Record from a seat. The visitors it reads closed sets with are fields, so the nested Accept calls do
// not allocate.
type recorder struct {
	record Record
	scope  scopeWord
}

func (r *recorder) VisitConversationID(id supervisors.ConversationID) { r.record.ID = id.Wire() }

func (r *recorder) VisitScope(x supervisors.Scope) {
	x.Accept(&r.scope)
	r.record.Scope = r.scope.word
}

// Log is x for a log line, and only for one: its identity.
func Log(x supervisors.Seat) string { return x.ID().Wire() }

// storedScope is a stored scope as supervisors knows it; a word this adapter does not know is the zero Scope, which
// supervisors refuses.
func storedScope(word string) supervisors.Scope {
	switch word {
	case "direction":
		return supervisors.ScopeDirection()
	case "space":
		return supervisors.ScopeSpace()
	}
	var unknown supervisors.Scope
	return unknown
}

// scopeWord is a scope as the store spells it.
type scopeWord struct{ word string }

func (x *scopeWord) VisitDirection() { x.word = "direction" }
func (x *scopeWord) VisitSpace()     { x.word = "space" }
