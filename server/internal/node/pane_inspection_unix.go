//go:build linux || darwin

package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/tmux"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
)

func (p takeoverScreens) Host(kind string) host.Host {
	n := p.n
	if n != nil && n.hosts != nil {
		if h := n.hosts.Get(kind); h != nil {
			return h
		}
	}
	switch kind {
	case host.Tmux:
		return termhost.NewTmuxHost(tmux.Client{})
	case host.Herdr:
		return newHerdrHost(herdr.New(), nil)
	case host.HerdrCore:
		return newHerdrCoreHost(herdrcore.New())
	case host.Tern:
		return engineDrivers.host(kind, nil)
	}
	return nil
}

func (p takeoverScreens) TmuxInspector(h host.Host, ref host.PaneRef) codextakeover.TmuxInspector {
	var inspect codextakeover.TmuxInspector
	if th, ok := h.(*termhost.TmuxHost); ok {
		sock, id := termhost.SplitTmuxPane(ref.ID)
		inspect = func(ctx context.Context) (codextakeover.TmuxPaneInfo, error) {
			info, err := th.ClientFor(sock).PaneInfo(ctx, id)
			if err != nil {
				return codextakeover.TmuxPaneInfo{}, err
			}
			return codextakeover.NewTmuxPaneInfo(info.PID, info.TTY, info.Dead, info.InMode), nil
		}
	}

	return inspect
}
