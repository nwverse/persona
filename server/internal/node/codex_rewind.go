package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/transcript"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/proto"
)

// Native revert changes the durable paginated history and starts another rollout segment. Use that history for
// both validation and rendering, including the retained prefix and an empty conversation after the first turn.
func (n *Node) canRewindCodex(id string) bool {
	if _, _, ok := n.codexPool.EffortThread(id); !ok || n.CodexAppHistoryDir() == "" {
		return false
	}
	src, ok := n.codexPool.Source(id)
	if !ok {
		return false
	}
	_, ok = codexPaginatedThreadOf(src)
	return ok
}

func nativeCodexPaneCapabilities() *proto.SessionCapabilities {
	return &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true, Terminal: true}
}

func (n *Node) codexRewindRow(id string, s *proto.Session) {
	if s.Capabilities == nil {
		// Native panes previously allowed these operations through the clients' legacy capability fallback.
		s.Capabilities = nativeCodexPaneCapabilities()
	}
	can := !s.IsSubagent && n.canRewindCodex(id)
	s.Capabilities.Rewind = proto.CanModes(can)
	s.Capabilities.RewindCode = proto.CanModes(false)
	s.Capabilities.EditInPlace = can
}

func (n *Node) rewindCodex(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	if o.Restore != RestoreConversation || !n.canRewindCodex(id) {
		return nil, rewindError(rewindUnsupported, "This Codex session needs a shared app-server and persistent paginated history to rewind.")
	}
	ctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	prompt, err := n.codexPool.Rewind(ctx, id, codexdaemon.NewRewindRequest(o.Prompt, o.TargetItemID, o.ExpectedHistory, o.Occurrence, o.PromptsAfter), n)
	if err != nil {
		return nil, err
	}
	return map[string]any{"prompt": prompt, "restore": "conversation", "code_restored": false, "input_cleared": true}, nil
}
func (n *Node) Materialize(id string) (*transcript.File, error) {
	if err := n.RefreshCodexAppHistory(id); err != nil {
		return nil, err
	}
	return n.files().Open(id)
}
