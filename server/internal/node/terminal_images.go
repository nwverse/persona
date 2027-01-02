package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) RefreshPaneAfterExit(pane string, herdrOnly bool) {
	ended, changed := scan.New(n.hosts, &n.panes).Evict(pane, herdrOnly, readonlyreport.NewPaneGrants(&n.reportGrants))
	if !changed {
		return
	}
	n.waitDriver().Ended(ended)
	n.events.PanesChanged(&n.panes)
	n.notifySessionsSoon()
	if n.events != nil {
		n.events.Poke(false)
	}
}

// promptClaude is the Claude-only entry for queue re-entry and delivery retries.
// Ordinary sends normalize before starting their transcript watch; this also keeps
// those later host and paste deliveries in the same model-input mode.
func (n *Node) promptClaude(ctx context.Context, pane, text string) error {
	return n.terminalInput().Prompt(ctx, pane, claude.EscapeMessageText(text))
}

func (n *Node) SaveImages(images []proto.Image) ([]string, error) {
	return workspace.SaveMessageImages(n.dir, time.Now(), newUUID, images)
}

// attachOriginalImageNotes and keepImagePaths delegate to workspace.OriginalImageValidator;
// no space after ":" so older Claude Code never splits pasted lines into duplicate attachments (#4361).
const imagePathLine = "path:"

func (n *Node) originalImages() workspace.OriginalImageValidator {
	return workspace.NewOriginalImageValidator(n.dir, n.home, n.resolvePath, n.pathGuard().RealPath)
}

func (n *Node) attachOriginalImageNotes(text string, images []proto.Image) string {
	return n.originalImages().AttachOriginalImageNotes(text, images)
}

func (n *Node) ensureOriginalImageNotes(text string, persist bool, images []proto.Image) (string, []proto.Image) {
	return n.originalImages().AttachEnsuredOriginalImageNotes(text, persist, time.Now(), newUUID, images)
}

func (n *Node) attachSavedOriginalImageNotes(text string, savedPaths []string, images []proto.Image, allowFallback bool) string {
	return n.originalImages().AttachSavedOriginalImageNotes(text, savedPaths, images, allowFallback)
}

func (n *Node) AttachSavedImages(text string, paths []string, images []proto.Image) string {
	return n.originalImages().AttachSavedImages(text, paths, images)
}

func keepImagePaths(text string) string { return workspace.KeepImagePaths(text, imagePathLine) }
