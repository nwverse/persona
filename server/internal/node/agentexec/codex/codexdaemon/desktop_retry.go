package codexdaemon

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/proto"
)

// A thread whose creation reached the desktop may have no rollout yet (for example, naming failed).
// Keep its first-message retry on the owning App even before the normal catalog can recognize it.
func (n *Registry) SendCreatedApp(ctx context.Context, id, text string, images []proto.Image, steer bool) (bool, error) {
	if n == nil || n.state == nil {
		return false, nil
	}
	if err := n.state.Loaded(ctx); err != nil {
		return true, err
	}
	state, known := n.state.Get(id)
	if !known || state.Launcher() != codexdesktop.Launcher {
		return false, nil
	}
	if n.root != "" || n.Blocked(id) {
		return true, codexdesktop.Refusal("codex_read_only", "The desktop session is outside this node's scope or has an identity conflict.")
	}
	refs, err := assistantskills.References(text)
	if err != nil {
		return true, codexdesktop.Refusal("skill_unavailable", err.Error())
	}
	if len(refs) > 0 {
		return true, codexdesktop.Refusal("skill_unavailable", assistantskills.ErrReference.Error())
	}
	src, known := n.Source(id)
	if !known {
		return true, codexdesktop.Refusal("codex_read_only", "The desktop session's source is not available yet. Reopen it in Codex before sending.")
	}
	if err := n.app.FinishSetup(ctx, id, src.Desktop(), n.state); err != nil {
		return true, err
	}
	if steer {
		_, blocked := n.inputs.Restrictions(ctx, id)
		steer = !blocked
	}
	return true, n.app.Send(ctx, src.Desktop(), text, images, steer, n.media)
}
