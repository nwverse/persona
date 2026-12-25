package node

import (
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

type runtimeCacheExecutionKey struct{}

func (n *Node) agyCacheWarmResources(h *runtimeConn, launcher string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	return nodeassistant.AgyCacheWarmResources(
		w122Deps{n: n, exec: e}, w122WarmRuntime{h: h}, launcher, w122CompactionView(c), e.Execution, excluded)
}

// A lease starts before the runtime assigns its id and is bound only after a successful start.
func (n *Node) agyCacheWarmEnvironment(h *runtimeConn, id, launcher string, ch *agyChannelSpec, env map[string]string, excluded bool, e modelExecution) (map[string]string, func(), func(string), bool) {
	deps := w122Deps{n: n, exec: e}
	var channel nodeassistant.AgyChannel
	if ch != nil {
		channel = w122AgyChannel{ch: ch}
	}
	return nodeassistant.AgyCacheWarmEnvironment(deps, w122WarmRuntime{h: h}, id, launcher, channel, env, e.Execution, excluded)
}
