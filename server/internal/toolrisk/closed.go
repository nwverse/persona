package toolrisk

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Class is how much one tool call can do to the owner, from least to most: read only (changes nothing), local write
// (changes something of the owner's inside Persona or on their own devices), unknown (nothing says what it does),
// outward (acts as the owner outside Persona: sends, replies, comments or posts in their name), money (spends it),
// irreversible (deletes or destroys what cannot be brought back) and identity only (only the owner in person may do
// it: a secret, a form, Persona's own settings and permissions, a standing authorization). Unknown ranks above the
// two classes that need no owner decision and below every class that names one, so nothing unknown ever counts as
// safe and a class that says what the owner decides is never lowered to it. The zero Class is no class; only its
// constructors make one, and every method raises a defect on it.
type Class struct{ class uint8 } // its number is its rank: a higher one is riskier (Riskier)

// ClassReadOnly is a call that only reads.
func ClassReadOnly() Class { return Class{class: 1} }

// ClassLocalWrite is a call that changes something of the owner's inside Persona or on their own devices.
func ClassLocalWrite() Class { return Class{class: 2} }

// ClassUnknown is a call nothing says the risk of: never taken as a safer class.
func ClassUnknown() Class { return Class{class: 3} }

// ClassOutward is a call that acts as the owner outside Persona: sends, replies, comments or posts in their name.
func ClassOutward() Class { return Class{class: 4} }

// ClassMoney is a call that spends the owner's money.
func ClassMoney() Class { return Class{class: 5} }

// ClassIrreversible is a call that deletes or destroys what cannot be brought back.
func ClassIrreversible() Class { return Class{class: 6} }

// ClassIdentityOnly is a call only the owner in person may make: a secret, a form, a change to Persona's own settings
// or permissions, a standing authorization.
func ClassIdentityOnly() Class { return Class{class: 7} }

// ClassVisitor is told which class it is.
type ClassVisitor interface {
	VisitReadOnly()
	VisitLocalWrite()
	VisitOutward()
	VisitMoney()
	VisitIrreversible()
	VisitIdentityOnly()
	VisitUnknown()
}

// Accept tells v which class it is; the zero Class is a defect.
func (c Class) Accept(v ClassVisitor) {
	c.known("toolrisk.Class.Accept")
	switch c.class {
	case 1:
		v.VisitReadOnly()
	case 2:
		v.VisitLocalWrite()
	case 3:
		v.VisitUnknown()
	case 4:
		v.VisitOutward()
	case 5:
		v.VisitMoney()
	case 6:
		v.VisitIrreversible()
	case 7:
		v.VisitIdentityOnly()
	default:
		defect.Raise("toolrisk.Class.Accept", "a Class no constructor makes")
	}
}

// Riskier is the riskier of c and other (c when they are the same): what a call is when two facts each give it a
// class, and why a class a tool declares for itself can raise the one Persona derives but never lower it. The zero
// Class is a defect.
func (c Class) Riskier(other Class) Class {
	c.known("toolrisk.Class.Riskier")
	other.known("toolrisk.Class.Riskier")
	if other.class > c.class {
		return other
	}
	return c
}

// known raises a defect when c is the zero Class, which no method takes; op names the method it was handed to.
func (c Class) known(op string) {
	if c == (Class{}) {
		defect.Raise(op, "the zero Class")
	}
}
