package assistant

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// RuntimeResume is a conversation to go on with that no connected runtime takes, as the node has it: its record, whether
// its id is shaped like a runtime's, and the launcher it is known by beside the one it is asked for with.
type RuntimeResume struct {
	st              record.View
	recorded        bool
	ofRuntime       bool
	launcher, asked string
}

func NewRuntimeResume(st record.View, recorded, ofRuntime bool, launcher, asked string) RuntimeResume {
	return RuntimeResume{st: st, recorded: recorded, ofRuntime: ofRuntime, launcher: launcher, asked: asked}
}

// Awaits names the runtime the conversation waits for, away false when there is none to wait for: it is gone. managed
// says of its launcher, askedManaged of the one asked with, that a runtime of the node's offers it. starting is a runtime
// that has still to connect or to list its conversations, pending whether there is one.
func (r RuntimeResume) Awaits(managed, askedManaged bool, starting string, pending bool) (runtime string, away bool) {
	switch {
	case r.recorded && (r.ofRuntime || r.st.EngineRuntime() != "" || r.st.RemoteAgent() || managed):
		return cmp.Or(r.launcher, r.st.EngineRuntime()), true
	case askedManaged:
		return r.asked, true
	case r.ofRuntime && pending:
		return cmp.Or(r.launcher, starting), true
	}
	return "", false
}

// EmptySegment: st is a split workspace's conversation that nothing was said in yet, in no runtime's hands.
func EmptySegment(st record.View) bool {
	return st.SegmentOperation() != "" && st.AwaitingFirstMessage() && !st.RuntimeAssistant()
}

// ResumeEmptySegment settles whether agent may open an empty segment another time. settled is false for an agent that
// has no rule of its own: the segment is a conversation like any other.
func ResumeEmptySegment(ctx context.Context, agent string) (settled bool, err error) {
	switch agent {
	case "claude": // An empty start has no transcript. Its reserved ID can be opened with --session-id again.
		return true, nil
	case "codex":
		return true, SegmentMissingGeneration(ctx)
	}
	return false, nil
}
