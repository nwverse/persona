package terminal

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// A message typed into a Cursor or agy pane through herdr (workAgentCalls session.send) takes a moment to show as a
// turn: herdr reads the screen and still calls the agent idle right after. An agent_interrupt in that moment found
// the agent "not working", pressed nothing and queued its instruction behind the whole turn (#11437). So for
// WorkSentGrace after a send the pane's row reads as working unless herdr already says working or blocked.

// WorkSentGrace is how long a sent message keeps an idle-looking Cursor or agy row working.
const WorkSentGrace = 8 * time.Second

// Sent is when a message last went into each work agent's pane.
type Sent struct {
	mu sync.Mutex
	at map[string]time.Time // pane -> time of the last message typed into it
}

func (w *Sent) Mark(pane string, t time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.at == nil {
		w.at = map[string]time.Time{}
	}
	w.at[pane] = t
}

// recent: a message went into pane less than WorkSentGrace before now. Older marks are dropped.
func (w *Sent) Recent(pane string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.at[pane]
	if !ok {
		return false
	}
	if now.Sub(t) >= WorkSentGrace {
		delete(w.at, pane)
		return false
	}
	return true
}

// workAgentStatus is a Cursor or agy row's status: herdr's, or working while a message just typed into its pane has
// not shown as a turn yet.
func (w *Sent) Status(a host.Agent, now time.Time) string {
	switch a.AgentStatus {
	case proto.StatusIdle, proto.StatusDone, proto.StatusUnknown, "":
		if w.Recent(a.PaneID, now) {
			return proto.StatusWorking
		}
	}
	return a.AgentStatus
}
