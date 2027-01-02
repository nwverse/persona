package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) files() stream.Files[*stream.Watch[watchCLI]] {
	return stream.NewFiles(&n.mu, &n.localTranscripts, &n.watchBook, n.runtimes, &n.panes, &n.processes, n, n)
}
func (n *Node) output() stream.Output[*stream.Watch[watchCLI]] {
	return n.files().Output(n.peer, n.execution(), n.logical, n.botmux(), n.messages(), n, n.logger)
}
func (n *Node) InspectItems(id string, items []proto.Item, f *transcript.File) {
	n.toolViews.attach(id, items, true, f)
	n.ttft.annotate(id, items, true)
}
func (n *Node) SentItems(w *stream.Watch[watchCLI], id string) {
	n.RefreshWatchedBotmux(w)
	n.LiveRecheck(id)
}
