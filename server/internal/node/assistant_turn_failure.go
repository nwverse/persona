package node

import (
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/proto"
)

// recordAssistantExitError retains a redacted turn error when an assistant subprocess dies unexpectedly mid-turn
// before finishing its result, so the chat shows why the turn stopped instead of collapsing to "No response returned".
func (n *Node) recordAssistantExitError(id string, p *nodeassistant.Process, waitErr error) {
	if n == nil || p == nil || id == "" {
		return
	}
	p.WaitStderr(200 * time.Millisecond)
	last := p.LastState()

	var text, kind string
	switch {
	case !last.Busy && last.TurnErr.Text != "" && p.CacheWarmTripped():
		// The result may have no corresponding transcript entry after the wedged proxy's CLI is recycled.
		text, kind = last.TurnErr.Text, string(last.TurnErr.Kind)
	case !last.Busy || last.TurnErr.Text != "" || last.Unread == nil && (p.Stopped() || last.StopReason != "" || last.Interrupted):
		return
	default:
		text, kind = nodeassistant.ExitFailure(last.Unread, last.Stderr, waitErr, launchers.RedactCheck)
	}
	n.rememberAssistantExitError(id, text, kind, nil)
}

// retiring is the still-registered process whose result is being preserved before it stops.
func (n *Node) rememberAssistantExitError(id, text, kind string, retiring *nodeassistant.Process) {
	if strings.TrimSpace(text) == "" {
		return
	}
	var rev int64
	var lastText string
	if path := n.TranscriptPath(id); path != "" {
		if st, err := os.Stat(path); err == nil {
			m := n.meta(path, st)
			rev, lastText = st.Size(), snippet(nodeassistant.AnswerText(m.answer, m.lastText))
		}
	}

	e := nodeassistant.NewExitError(text, kind, rev, lastText)
	n.mu.Lock()
	remembered := n.processes.RememberExitError(id, retiring, e)
	n.mu.Unlock()
	if !remembered {
		return
	}
	if retiring == nil && n.peer != nil && !n.botmuxPending() && n.canPublishSessionList() {
		n.sent.SendExit(n.peer, func() []proto.Session {
			probe, at := n.inventory.Probe()
			n.mu.Lock()
			current := n.processes.ExitErrorCurrent(id, e.Text())
			n.mu.Unlock()
			if at.IsZero() || !current {
				return nil
			}
			return probe
		}, id, e.Text(), kind)
	}
}

// The scheduler owns a strict task result after the node's bounded recovery. A generic Continue would run
// without the task's execution constraints. Keep the original failure text for the schedule and the user.
func classifyTaskTurnFailure(s *proto.Session) {
	if s.Status != proto.StatusIdle && s.Status != proto.StatusDone && s.Status != proto.StatusOffline {
		return
	}
	text := s.TurnError
	if text == "" && assistantwire.CutOff(s.LastText) {
		text = s.LastText
	}
	if text != "" && (s.TurnErrorKind == proto.TurnErrorTransient || s.TurnErrorKind == "" && modelretry.Temporary(text)) {
		s.TurnError, s.TurnErrorKind = text, proto.TurnErrorUser
	}
}
