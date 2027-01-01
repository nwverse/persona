//go:build !linux && !darwin

package node

import (
	"github.com/nwverse/persona/server/internal/host"
)

func (p takeoverScreens) Host(kind string) host.Host { return nil }
