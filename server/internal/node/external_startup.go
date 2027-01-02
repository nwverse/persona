package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
)

func finishExternalStartup(ctx context.Context) error {
	if s := startflow.ExternalStartupOf(ctx); s != nil {
		if err := s.Detach(); err != nil {
			return externalAdapterError(ctx, err)
		}
	}
	return nil
}
