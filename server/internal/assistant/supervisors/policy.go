package supervisors

import (
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"strings"
)

// Space names a jurisdiction. Its zero value is the main space.
type Space struct{ space string }

func ParseSpace(raw string) (out outcome.Of[Space, Fail]) {
	if raw != strings.TrimSpace(raw) {
		return out.Err(invalidParts(wrong(nil, false, "supervisors.space.invalid", "space")))
	}
	return out.Ok(Space{space: raw})
}

// RoleOf keeps the four existing roles. Reserved conversations cannot be promoted.
func RoleOf(self, main, background ConversationID, active opt.Option[Seat]) supervisionrole.Role {
	if self != (ConversationID{}) {
		if self == main {
			return supervisionrole.RoleMain()
		}
		if self == background {
			return supervisionrole.RoleBackground()
		}
		if opt.Fold(active, func(s Seat) bool { return s.ID() == self }, func() bool { return false }) {
			return supervisionrole.RoleLeader()
		}
	}
	return supervisionrole.RoleSide()
}

// ValidateAssign requires a free, eligible conversation in the requested jurisdiction.
// Callers pass only conflicts, excluding an idempotent renewal of this seat.
func ValidateAssign(candidate Seat, role supervisionrole.Role, home, requested Space) (out outcome.Of[Seat, Fail]) {
	candidate.known("supervisors.ValidateAssign")
	valid := role == supervisionrole.RoleSide() && home == requested && (candidate.scope == ScopeSpace()) == (requested != Space{})
	if !valid {
		return out.Err(invalidParts(wrong(nil, false, "supervisors.assignment.conflict", "candidate")))
	}
	return out.Ok(candidate)
}

// Target's zero value is unclaimed work in the main space.
type Target struct {
	space              Space
	origin, supervisor ConversationID
}

func NewTarget(space Space, origin, supervisor ConversationID) Target {
	return Target{space: space, origin: origin, supervisor: supervisor}
}

// CanGovern assumes the caller has applied any explicit space privacy restriction.
func CanGovern(role supervisionrole.Role, self ConversationID, jurisdiction Space, t Target) bool {
	if self == (ConversationID{}) {
		return false
	}
	owned := self == t.origin || self == t.supervisor
	switch role {
	case supervisionrole.RoleMain():
		return true
	case supervisionrole.RoleLeader():
		if jurisdiction != (Space{}) {
			return jurisdiction == t.space
		}
		return owned || (t.space == Space{} && t.supervisor == ConversationID{})
	case supervisionrole.RoleSide():
		return owned
	}
	return false
}

// Chain is visited nearest first. A missing hop is skipped.
type Chain struct{ self, lead, main ConversationID }
type ChainVisitor interface{ VisitConversationID(id ConversationID) }

func EscalationChain(role supervisionrole.Role, self, lead, main ConversationID) Chain {
	if role != supervisionrole.RoleSide() || lead == self || lead == main {
		lead = ConversationID{}
	}
	if self == main {
		self = ConversationID{}
	}
	return Chain{self: self, lead: lead, main: main}
}
func (c Chain) Accept(v ChainVisitor) {
	for _, id := range []ConversationID{c.self, c.lead, c.main} {
		if id != (ConversationID{}) {
			v.VisitConversationID(id)
		}
	}
}
