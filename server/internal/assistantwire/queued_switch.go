package assistantwire

// A person's queued switch of one conversation is cancelled, or put away once it failed, by its operation
// (docs/protocol/protocol.md "Queuing a switch behind the current work").
func init() {
	Routes = append(Routes, "DELETE /api/v1/assistant/conversations/{id}/switch/{operation}")
}
