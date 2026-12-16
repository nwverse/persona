package turnresume

// HookDeps is the node surface the PreToolUse fence reads.
type HookDeps interface {
	ToolDisabled(id string) bool
}

// PreToolDeny reports the deny reason for a tool call made by a fenced
// continuation process. The continuation mounts no tools; this hook is the
// second fence if profile settings re-enable one.
func PreToolDeny(d HookDeps, id string) (reason string, deny bool) {
	if d.ToolDisabled(id) {
		return "This automatic continuation may only produce its final answer; tool execution is disabled.", true
	}
	return "", false
}
