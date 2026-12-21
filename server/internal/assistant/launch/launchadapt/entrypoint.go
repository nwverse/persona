package launchadapt

import "github.com/nwverse/persona/server/internal/assistant/launch"

type entryPointVisitor struct{ name string }

func (v *entryPointVisitor) VisitEntryPoint(e launch.EntryPoint) { v.name = e.Wire() }

// EntryPointName reads the optional entry point recorded on a draft. It is empty when the draft recorded none.
func EntryPointName(d launch.LaunchDraft) string {
	var v entryPointVisitor
	d.Accept(&v)
	return v.name
}
