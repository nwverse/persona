package node

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	previewlocal "github.com/nwverse/persona/server/internal/node/preview/local"
)

type previewTerminalHost struct{ n *Node }

var _ previewlocal.TerminalHost = previewTerminalHost{n: nil}

func (h previewTerminalHost) IsRuntimeWorkspace(workspace string) bool {
	return h.n.isRuntimeWorkspace(workspace)
}

func (h previewTerminalHost) LaunchSpaceHolding(ctx context.Context, cwd string) (string, string) {
	return h.n.browser().LaunchSpaceHolding(ctx, cwd)
}

func (h previewTerminalHost) LaunchSpace(ctx context.Context, kind, cwd, name string) (host.Launcher, *host.Created, error) {
	launch, created, err := h.n.browser().LaunchSpace(ctx, kind, cwd, name, h.n.tabLabels)
	if errors.Is(err, scan.ErrNoLauncher) {
		return nil, nil, previewlocal.ErrNoTerminal
	}
	return launch, created, err
}

func (h previewTerminalHost) Hosts() []host.Host { return h.n.hosts.All() }

func (h previewTerminalHost) SpaceOf(kind, workspace string) (host.Space, bool) {
	return h.n.browser().SpaceOf(kind, workspace)
}

func (h previewTerminalHost) TabLabel(ctx context.Context, name string, launcher host.Launcher, workspace string) string {
	return scan.TabLabel(name, h.n.tabLabels(ctx, launcher, workspace))
}

func (h previewTerminalHost) RefreshHost(ctx context.Context, hst host.Host) {
	_ = h.n.refreshHosts(ctx, hst)
}
