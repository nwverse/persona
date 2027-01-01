package codexterminal

// Codex* methods adapt the command owner to the secgate readonly-report Programs port.
// The secgate package defines that interface; matching the method set structurally keeps
// the execution domain free of node/secgate imports.
func (c Commands) CodexCanonicalBin() string { return c.CanonicalBin() }
func (c Commands) CodexScriptRemote(launcher string, argv []string) bool {
	return c.ScriptRemote(launcher, argv)
}
func (c Commands) CodexScriptProgram(path string) (string, string, bool) {
	return c.ScriptProgram(path)
}
func (c Commands) CodexWrapperDoubt(launcher string, argv []string, readOnly bool) (string, string) {
	return c.WrapperDoubt(launcher, argv, readOnly)
}
