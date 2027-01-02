package node

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/transcript"
)

// visualizationHTML reads one visualization item's HTML/SVG fragment: an Orca chat's page through Orca, by its bare name,
// any other after strict session-scoped containment, symlink, extension, and size checks in secgate.
func (n *Node) visualizationHTML(ctx context.Context, sessionID, itemID string) (string, error) {
	f, err := n.files().Open(sessionID)
	if err != nil {
		return "", n.readErr(sessionID, err)
	}
	n.output().Refresh(sessionID, f)
	it, err := f.Full(itemID)
	if err != nil {
		return "", fmt.Errorf("session %s: %w", sessionID, err)
	}
	if it.Visualization == nil {
		return "", fmt.Errorf("no visualization %s in session %s", itemID, sessionID)
	}
	src, _ := n.codexPool.Source(sessionID)
	if page, ok := transcript.OrcaVisualFile(it.Visualization.Path); ok {
		parent, _, _ := strings.Cut(sessionID, stream.SubagentSep)
		return orcahost.ReadVisual(ctx, orcaClient(), orca.ChatOf(n.runtimeHost.OrcaChatSessions(), orcaBookPath(), parent, src.Thread()), page, filelocal.PreviewSessionImage)
	}
	if !f.Meta().Codex {
		return secgate.ReadClaude(f.Where(), sessionID, it.Visualization.Path)
	}
	home, ownerID := n.codexHome(), cmp.Or(src.Thread(), sessionID)
	if n.sessionScope == nil {
		home = cmp.Or(src.Home(), n.identityReader().LegacyHome())
	}
	return secgate.ReadCodex(home, ownerID, codexhistory.MainThread(home, ownerID), it.Visualization.Path, validID)
}
