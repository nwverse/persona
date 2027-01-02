package node

import (
	"time"
)

// transcriptOverdue says session id is a live Claude that has worked for noTranscriptGrace with no transcript the node
// can find. Called where its transcript was not found, it goes by its host's status: with no transcript there is no
// more to tell it by (liveStatusIn would look for the file again, and read the terminal).
func (n *Node) transcriptOverdue(id string) bool {
	a, live := n.panes.View().AgentOK(id)
	if !live {
		return false
	}
	now := time.Now()
	return n.listPolicy.ObserveTranscript(id, n.cli(a.Agent).owesTranscript(a.AgentStatus), now)
}
