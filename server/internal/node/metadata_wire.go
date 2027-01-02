package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// toolLoopOfIn is called only for running sessions. Reads are incremental and
// bounded; a gap too large to reconstruct safely starts a fresh tail scan.
func (n *Node) toolLoopOfIn(id string, pass *listRound) *proto.ToolLoop {
	path := n.transcriptPathIn(id, pass)
	if path == "" {
		return nil
	}
	st, err := pass.files().Stat(path)
	if err != nil {
		return nil
	}
	return n.metadata().ToolLoop(path, st)
}

// codexStaleWorking: how long herdr may say a Codex agent works while its rollout says the turn is over. Codex writes
// task_started the moment a turn begins; herdr reads "working" off the screen and can be a moment ahead of it.
const codexStaleWorking = 30 * time.Second

func (n *Node) codexTurnOverIn(id string, now time.Time, pass *listRound) bool {
	// Paginated history can contain only older completed turns while a continuation runs. The live owner's
	// cached observation wins even when this node joined after turn/started and has not observed a turn ID.
	if _, thread, err := n.codexPool.Owner(id); err == nil &&
		(thread.Status() == proto.StatusWorking || thread.Status() == proto.StatusBlocked) {
		return false
	}
	p := n.transcriptPathIn(id, pass)
	if p == "" {
		return false
	}
	st, err := pass.files().Stat(p)
	if err != nil {
		return false
	}
	return n.metadata().Read(p, st).Tail().TurnClosed && now.Sub(st.ModTime()) > codexStaleWorking
}

func (n *Node) metadata() metadata.Reader {
	return metadata.New(&n.mu, &n.transcriptMetaCache, n.home, n.persistedRewindLines)
}

// forgetMeta invalidates the cached read after a terminal settings change.
func (n *Node) forgetMeta(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.metadata().ExpireLocked(path)
}
