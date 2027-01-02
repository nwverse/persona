package models

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func launchersOnly(launchers []proto.Launcher) func(context.Context, string, string, any) (any, error) {
	return func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	}
}

type unreadSetting struct {
	platform.Store
	key string
}

func (s unreadSetting) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == s.key {
		return false, errors.New("the setting cannot be read")
	}
	return s.Store.Setting(ctx, key, out)
}
