package launchadapt

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/launch"
)

type entryPointVisitor struct{ entry launch.EntryPoint }

func (v *entryPointVisitor) VisitEntryPoint(e launch.EntryPoint) { v.entry = e }

func entryPointName(d launch.LaunchDraft) string {
	var v entryPointVisitor
	d.Accept(&v)
	return v.entry.Wire()
}

// IsBackgroundEntry reports whether the draft was created by a routine background entry point.
func IsBackgroundEntry(d launch.LaunchDraft) bool {
	return slices.Contains([]string{"auto_review", "launcher_repair"}, entryPointName(d))
}

// IsSubagentEntry reports whether the draft was created by a subagent dispatch entry point.
func IsSubagentEntry(d launch.LaunchDraft) bool {
	return slices.Contains([]string{
		"task_plan", "agent_start", "task_spawn", "dispatch_start", "a2a_send", "backend_workspace",
		"session_review", "todo_handoff", "task_successor", "timeout_continue",
	}, entryPointName(d))
}
