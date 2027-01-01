//go:build !linux && !darwin && !windows

package codexhandoff

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

func (Driver) Stop(context.Context, Writer) error {
	return codexdaemon.TakeoverRefusal("unavailable")
}

func (Driver) PrepareQuit(context.Context, Writer) (func() error, error) {
	return nil, codexdaemon.TakeoverRefusal("unavailable")
}

type platformChecks interface{}
