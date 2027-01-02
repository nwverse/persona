package approval

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n Gate) HasGateUsageWrapper(launchCwd string, g proto.CommandGate) bool {
	script := Script(n.dir, n.home, launchCwd, &g)
	if launchCwd == "" || !larkgate.SafeCommandName(g.Command) || script == "" {
		return false
	}
	body, err := larkgate.ReadSafeRegularBodyFile(filepath.Join(tools.AssistantBin(n.dir, n.home, launchCwd), g.Command))
	return err == nil && string(body) == larkgate.GateCommandWrapper(g, script)
}
