package assistant

import "context"

// An empty segment is a prepared local conversation that still waits for its first message. A Claude one has no
// transcript, and is in no list once its process ends, but it is not gone: the first message opens its reserved ID
// again with --session-id. Calling it missing undid the switch and gave that message to the engine switched from.

// EmptySegmentDeps resolves the engine an empty segment would run.
type EmptySegmentDeps interface {
	W122SegmentRefusalDeps
	// SegmentRuntime reports whether a connected runtime, not this computer, runs launcher's conversations.
	SegmentRuntime(launcher string) bool
	SegmentAgent(ctx context.Context, launcher string) string
}

// WithEmpty is s with whether it is a local segment without a first message, and the launcher it was prepared for.
func (s W122SegmentState) WithEmpty(empty bool, launcher string) W122SegmentState {
	s.empty, s.launcher = empty, launcher
	return s
}

// emptySegmentAgent is the agent of an empty segment, "" for any other conversation.
func emptySegmentAgent(ctx context.Context, d EmptySegmentDeps, s W122SegmentState) string {
	if !s.empty || d.SegmentRuntime(s.launcher) {
		return ""
	}
	return d.SegmentAgent(ctx, s.launcher)
}

// EmptySegmentResumable says whether an empty segment decides if its conversation can continue (known), and how: a
// Claude one can; a Codex one lost the thread that only its process had.
func EmptySegmentResumable(ctx context.Context, d EmptySegmentDeps, s W122SegmentState) (known bool, err error) {
	switch emptySegmentAgent(ctx, d, s) {
	case "claude":
		return true, nil
	case "codex":
		return true, W122SegmentMissingGeneration(d, ctx)
	}
	return false, nil
}

// EmptySegmentReopens reports whether an empty segment exists although no process, list or transcript has it.
func EmptySegmentReopens(ctx context.Context, d EmptySegmentDeps, s W122SegmentState) bool {
	return !s.retired && emptySegmentAgent(ctx, d, s) == "claude"
}
