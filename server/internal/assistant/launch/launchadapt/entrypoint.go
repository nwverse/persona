package launchadapt

import "github.com/nwverse/persona/server/internal/assistant/launch"

type entryPointVisitor struct{ entry launch.EntryPoint }

func (v *entryPointVisitor) VisitEntryPoint(e launch.EntryPoint) { v.entry = e }

// EntryPointOf returns the optional entry point recorded on a draft. The zero value means the draft recorded none.
func EntryPointOf(d launch.LaunchDraft) launch.EntryPoint {
	var v entryPointVisitor
	d.Accept(&v)
	return v.entry
}
