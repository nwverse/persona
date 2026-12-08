package prompts

// SnapshotRole is the concise description of an enabled collaboration role in an assistant snapshot.
type SnapshotRole struct {
	Handle, Name, Description      string
	Launcher, Model, Effort, Speed string
}
