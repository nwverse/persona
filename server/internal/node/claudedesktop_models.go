package node

import (
	"context"
	"io"
	"net/http"
	"os/exec"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/claudemodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) claudeDesktopLauncherModels(ctx context.Context, refresh bool) (proto.LauncherModels, error) {
	cfg, fp, hasProfile := desktop.ActiveAppConfig(desktop.DefaultDirs(n.home))
	key := n.home + "\x00" + claudeDesktopLauncher + "\x00" + fp
	return launchers.ReadModels(key, refresh, nil, func() (proto.LauncherModels, error) {
		res := proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{}}
		switch {
		case hasProfile:
			res.Models = desktop.NewDesktopModelsFlow(n.home, launchers.ModelsTimeout, desktopExecPort{}, desktopModelsHost{n: n}).ProfileModels(ctx, cfg)
		default:
			if models, err := n.listDesktopCLIModels(ctx); err == nil {
				res.Models = models
			}
		}
		return res, nil
	})
}

func (n *Node) listDesktopCLIModels(ctx context.Context) ([]proto.AgentModel, error) {
	return desktop.NewDesktopModelsFlow(n.home, launchers.ModelsTimeout, desktopExecPort{}, desktopModelsHost{n: n}).ListCLIModels(ctx)
}

// --- DesktopModelsHost adapter ---------------------------------------------

type desktopModelsHost struct {
	n *Node
}

func (d desktopModelsHost) Logf(format string, args ...any) { d.n.logf(format, args...) }

func (d desktopModelsHost) GatewayClient(env map[string]string) *http.Client {
	return launchers.GatewayClient(env)
}

func (d desktopModelsHost) SeedEnv(env []string) []string { return desktopSeedEnv(env) }

func (d desktopModelsHost) PrepareChild(cmd *exec.Cmd) { prepareDesktopChild(cmd) }

func (d desktopModelsHost) KillGroup(cmd *exec.Cmd) { killGroupOnCancel(cmd) }

func (d desktopModelsHost) ModelList(stdin io.Writer, stdout io.Reader) ([]proto.AgentModel, error) {
	return claudemodels.List(stdin, stdout)
}
