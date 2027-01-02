package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An empty segment is a prepared local conversation that still waits for its first message. A Claude one has no
// transcript, and is in no list once its process ends, but it is not gone: the first message opens its reserved ID
// again with --session-id. Calling it missing undid the switch and gave that message to the engine switched from.

// EmptySegment is what the record of a conversation says of whether it is an empty segment. The zero one is not.
type EmptySegment struct {
	launcher         string
	waiting, retired bool
}

// NewEmptySegment reads v; local says its id is one this computer gives.
func NewEmptySegment(v record.View, local bool) EmptySegment {
	return EmptySegment{launcher: v.Launcher(), retired: v.SegmentRetired(),
		waiting: v.SegmentOperation() != "" && v.AwaitingFirstMessage() && local && !v.RuntimeAssistant()}
}

// EmptySegmentDeps resolves the engine an empty segment would run.
type EmptySegmentDeps interface {
	// SegmentRuntime reports whether a connected runtime, not this computer, runs launcher's conversations.
	SegmentRuntime(launcher string) bool
	// SegmentAgent is the engine launcher runs. With an error that can't be told now, whatever name comes with it.
	SegmentAgent(ctx context.Context, launcher string) (string, error)
}

// CodeSegmentLauncherUnidentified answers for an empty segment whose engine can't be told now: not that it exists, nor
// that it is gone. No other failure has this code.
const CodeSegmentLauncherUnidentified = "segment_launcher_unidentified"

func segmentLauncherUnidentified(ctx context.Context) *rpc.Error {
	return &rpc.Error{Code: CodeSegmentLauncherUnidentified, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments.unknown_engine")}
}

// resumeRefusal is what a refused send may say of err, why an empty segment's engine can't be told. An external
// adapter's refusal stays as it is. Of any other only whether nothing was delivered and it may go again is kept: its
// words quote the launcher and the shell, and its time limit is the probe's own, which must not read as the caller's.
func resumeRefusal(ctx context.Context, err error) error {
	out := segmentLauncherUnidentified(ctx)
	var re *rpc.Error
	if !errors.As(err, &re) {
		return out
	}
	if strings.HasPrefix(re.Code, "adapter_") {
		return re
	}
	var said struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal(re.Data, &said) == nil && said.Delivered == "none" {
		out.Data, _ = json.Marshal(said)
	}
	return out
}

// emptySegmentAgent is the agent of an empty segment, "" for any other conversation. A caller that has ended gets no
// name: a launcher known without a probe is named without a look at ctx.
func emptySegmentAgent(ctx context.Context, d EmptySegmentDeps, s EmptySegment) (string, error) {
	if !s.waiting || d.SegmentRuntime(s.launcher) {
		return "", nil
	}
	agent, err := d.SegmentAgent(ctx, s.launcher)
	if ended := ctx.Err(); ended != nil {
		return "", ended
	}
	return agent, err
}

// EmptySegmentResumable says whether an empty segment decides if its conversation can continue (known), and how: a
// Claude one can; a Codex one lost the thread that only its process had; none can for a caller that has ended. Not known
// with an error: its engine can't be told now, which is the answer unless something else knows the conversation.
func EmptySegmentResumable(ctx context.Context, d EmptySegmentDeps, s EmptySegment) (known bool, err error) {
	began := time.Now()
	agent, err := emptySegmentAgent(ctx, d, s)
	switch {
	case err != nil && ctx.Err() != nil:
		return true, nodekit.PreStartContextError(ctx, began)
	case err != nil:
		return false, resumeRefusal(ctx, err)
	case agent == "claude":
		return true, nil
	case agent == "codex":
		return true, W122SegmentMissingGeneration(ctx)
	}
	return false, nil
}

// EmptySegmentReopens reports whether an empty segment exists although no process, list or transcript has it. An error
// is no answer: the caller's own end, else CodeSegmentLauncherUnidentified.
func EmptySegmentReopens(ctx context.Context, d EmptySegmentDeps, s EmptySegment) (bool, error) {
	if s.retired {
		return false, nil
	}
	agent, err := emptySegmentAgent(ctx, d, s)
	switch {
	case err != nil && ctx.Err() != nil:
		return false, ctx.Err()
	case err != nil:
		return false, segmentLauncherUnidentified(ctx)
	}
	return agent == "claude", nil
}
