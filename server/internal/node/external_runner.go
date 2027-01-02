package node

import (
	"context"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/hosted"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// runnerRuntimeOf is the runtime adapter for a runner-hosted conversation's runtime (Runner.Runtime,
// sessionhost.Hosted.Runtime): the registered ones, and every external:<adapter id>. nil for a runtime that is not
// handed over.
func runnerRuntimeOf(runtime string) runnerRuntime {
	if rt := runnerRuntimes[runtime]; rt != nil {
		return rt
	}
	if startflow.IsExternal(runtime) {
		return externalRunner{}
	}
	return nil
}

// externalRunner hands an external adapter conversation over: as a Claude conversation (claudeRunner), its record
// wrapped in the adapter's protocol version, target and revision.
type externalRunner struct{}

func (externalRunner) handOff(dataDir string, p *nodeassistant.Process, cursor uint64) ([]byte, error) {

	return startflow.HandOffExternal(dataDir, p, cursor, claudeRunner{}.handOff)
}
func (externalRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *hosted.Stream) (*nodeassistant.Process, error) {

	return startflow.RestoreExternal[nodeassistant.RunnerRecord](entry, func(inner sessionhost.Hosted) (*nodeassistant.Process, error) {
		return claudeRunner{}.restore(ctx, n, inner, s)
	})
}
