package hooks

// InboxMemoryWriteRefusal tells an Inbox AI twin to record durable conclusions in the knowledge base instead of
// shared auto-memory, without blocking on an approval card (#21454).
const InboxMemoryWriteRefusal = "Inbox conversations do not write to shared auto-memory; record conclusions in the knowledge base with kb_update instead."

// MemoryPaths checks both the stated path and its resolved filesystem target.
type MemoryPaths interface {
	SharedMemoryPath(rawPath, baseCwd string, sessionCwds ...string) bool
}

// InboxMemoryWrite handles a tool invocation and the explicit file grants of a
// runtime through the same path authority. An empty path grants nothing.
func InboxMemoryWrite(paths MemoryPaths, file, baseCwd, sessionCwd string) bool {
	return file != "" && paths.SharedMemoryPath(file, baseCwd, sessionCwd)
}

func InboxMemoryGrant(policy MemoryPaths, paths []string, grantRoot, cwd, sessionCwd string) bool {
	for _, p := range paths {
		if policy.SharedMemoryPath(p, cwd, sessionCwd) {
			return true
		}
	}
	return InboxMemoryWrite(policy, grantRoot, cwd, sessionCwd)
}
