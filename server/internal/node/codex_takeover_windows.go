//go:build windows

package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
)

func (*Node) stopCodexWriter(context.Context, codexWriter) error {
	return codexdaemon.TakeoverRefusal("unavailable")
}

func (*Node) prepareCodexWriterQuit(context.Context, codexWriter) (func() error, error) {
	return nil, codexdaemon.TakeoverRefusal("unavailable")
}

// codexWriterLockHeldOS is the node shim over the leaf's non-destructive
// LockFileEx probe. It never creates, writes, or deletes the lock file.
func codexWriterLockHeldOS(src codexdaemon.Source) bool {
	return codextakeover.WriterLockHeld(src.Home(), src.Thread())
}
