package node

import (
	"os"
	"strings"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// recordAssistantExitError retains a redacted turn error when an assistant subprocess dies unexpectedly mid-turn
// before finishing its result, so the chat shows why the turn stopped instead of collapsing to "No response returned".
func (n *Node) recordAssistantExitError(id string, p *nodeassistant.Process, waitErr error) {
	if n == nil || p == nil || id == "" {
		return
	}
	text, kind := p.ExitReason(waitErr, launchers.RedactCheck)
	n.rememberAssistantExitError(id, text, kind, p, true)
}

// A retiring process keeps its result locally. An unexpected exit also updates the session list.
func (n *Node) rememberAssistantExitError(id, text, kind string, source *nodeassistant.Process, publish bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	var rev int64
	var lastText string
	if path := n.TranscriptPath(id); path != "" {
		if st, err := os.Stat(path); err == nil {
			m := n.metadata().Read(path, st)
			rev, lastText = st.Size(), metadata.Snippet(nodeassistant.AnswerText(m.Tail().Answer, m.Tail().LastText))
		}
	}

	e := nodeassistant.NewExitError(text, kind, rev, lastText)
	if !n.processes.RememberExitError(id, source, e) {
		return
	}
	if publish && n.peer != nil && !n.botmuxPending() && n.publisher().Ready() {
		n.sent.SendExit(n.peer, func() []proto.Session {
			probe, at := n.inventory.Probe()
			if at.IsZero() || !n.processes.ExitErrorCurrent(id, e.Text()) {
				return nil
			}
			return probe
		}, id, e.Text(), kind)
	}
}
