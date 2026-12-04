package toolriskadapt

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolrisk"
)

// FromWire is the class a wire name names (read_only, local_write, outward, money, irreversible, identity_only or
// unknown). Any other text, the empty one and another case included, is unknown: never a safer class.
func FromWire(raw string) toolrisk.Class {
	switch raw {
	case "read_only":
		return toolrisk.ClassReadOnly()
	case "local_write":
		return toolrisk.ClassLocalWrite()
	case "outward":
		return toolrisk.ClassOutward()
	case "money":
		return toolrisk.ClassMoney()
	case "irreversible":
		return toolrisk.ClassIrreversible()
	case "identity_only":
		return toolrisk.ClassIdentityOnly()
	default:
		return toolrisk.ClassUnknown()
	}
}

// Log is c's wire name for a log line, and only for one. The zero Class is a defect.
func Log(c toolrisk.Class) string {
	var w classWire
	c.Accept(&w)
	return w.name
}

// DecisionClass is the owner decision class a call of class c asks for: none ("") for read_only and local_write, the
// matching class for outward, money, irreversible and identity_only (in_person). Unknown is "" too, because nothing
// says which decision it is: a policy that uses the class treats unknown as needing a card, never as safe. The zero
// Class is a defect.
func DecisionClass(c toolrisk.Class) proto.DecisionClass {
	var w classWire
	c.Accept(&w)
	return w.decision
}

// Declared is derived, or the class a tool declares for itself (its wire name) when that is riskier: a declaration can
// raise what Persona derives, never lower it. An empty declaration is none; any other name Persona does not know is
// unknown, so it raises read_only and local_write and leaves every riskier class as it is. The zero Class is a
// defect.
func Declared(derived toolrisk.Class, declared string) toolrisk.Class {
	if declared == "" {
		return derived.Riskier(derived) // no declaration; Riskier still raises the zero Class
	}
	return derived.Riskier(FromWire(declared))
}

// ConnectorTool is the class of a connector's tool, derived from what its connector declares: write says it is one of
// the connector's Actions (connectorwire.Actions, behind the hub's write gate) rather than its ReadTools, verb is the
// write verb its name carries (connector.WriteVerb, "" for none), and sendsAsUser says the connector's program sends in
// the owner's name on its own (extension.ConnectorItem.SendsAsUser). A write is outward unless its verb says it spends
// money or cannot be undone (proto.ConnectorVerbDecisionClass), as the write gate's card classes it
// (extmgr.connectorApprovalDecisionClass). A read is read_only unless its verb names a decision, or names a change at
// all (unknown: ReadTools only read, so the name and the declaration disagree). A connector that sends as the owner
// makes every tool of its at least outward.
func ConnectorTool(write bool, verb string, sendsAsUser bool) toolrisk.Class {
	c := toolrisk.ClassReadOnly()
	if write {
		c = toolrisk.ClassOutward()
	} else if verb != "" {
		c = toolrisk.ClassUnknown()
	}
	c = c.Riskier(verbClass(verb))
	if sendsAsUser {
		c = c.Riskier(toolrisk.ClassOutward())
	}
	return c
}

// ExtensionTool is the class of a tool Persona knows nothing of but its name: an extension's MCP server's tool
// (extension.MCPServerItem, whose allow and deny lists say what runs without asking, not what a tool does). verb is the
// write verb its name carries (connector.WriteVerb, "" for none). It is unknown unless the verb says it acts outward,
// spends money or cannot be undone. A phone tool is classed by PhoneTool alone.
func ExtensionTool(verb string) toolrisk.Class {
	return toolrisk.ClassUnknown().Riskier(verbClass(verb))
}

// verbClass is the class a write verb names (proto.ConnectorVerbDecisionClass), read_only (which raises nothing) for
// one that names no decision.
func verbClass(verb string) toolrisk.Class {
	switch proto.ConnectorVerbDecisionClass(verb) {
	case proto.DecisionOutward:
		return toolrisk.ClassOutward()
	case proto.DecisionMoney:
		return toolrisk.ClassMoney()
	case proto.DecisionIrreversible:
		return toolrisk.ClassIrreversible()
	default:
		return toolrisk.ClassReadOnly()
	}
}

// classWire reads a Class as the wire spells it and as the owner's decision classes name it.
type classWire struct {
	name     string
	decision proto.DecisionClass
}

func (w *classWire) VisitReadOnly()   { w.name = "read_only" }
func (w *classWire) VisitLocalWrite() { w.name = "local_write" }
func (w *classWire) VisitUnknown()    { w.name = "unknown" }
func (w *classWire) VisitOutward() {
	w.name, w.decision = "outward", proto.DecisionOutward
}
func (w *classWire) VisitMoney() {
	w.name, w.decision = "money", proto.DecisionMoney
}
func (w *classWire) VisitIrreversible() {
	w.name, w.decision = "irreversible", proto.DecisionIrreversible
}
func (w *classWire) VisitIdentityOnly() {
	w.name, w.decision = "identity_only", proto.DecisionInPerson
}
