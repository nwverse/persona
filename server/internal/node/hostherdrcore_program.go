package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
)

func cleanupHerdrCoreStart(ctx context.Context) {
	herdr.CleanupCoreStart(ctx)
}

func herdrCoreProgramIn(ctx context.Context) *herdr.CoreProgram {
	return herdr.CoreProgramFromContext(ctx)
}
