package approval

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// ReadonlyClassifier loads one policy snapshot per command and checks its
// generation again for each invocation, including managed usage queries.
func (n Gate) ReadonlyClassifier(ctx context.Context, sid string, fallbackCwd func() string) readonlycmd.ExternalClassifier {
	load := sync.OnceValues(func() (proto.AssistantLark, execpolicy.Snapshot) {
		snap := n.link.Snapshot(ctx)
		return snap.Config(), snap
	})
	return func(cmd string, args []string, cwd string) (bool, bool) {
		cfg, snap := load()
		valid := snap.Verified() && snap.Generation() == n.link.Policy().Snapshot().Generation()
		literal := func(int) bool { return true }
		if i := larkgate.GateOf(cfg.Gates, cmd); i >= 0 {
			if larkgate.GateUsageRequested(args) {
				_, launch := n.sessions.AssistantOriginCwd(sid)
				return true, secgate.GateUsageAllowed(valid, larkgateport.LocalQuery(cfg.Gates[i].Command, args, nil, literal), launch, fallbackCwd, func(dir string) bool { return n.HasGateUsageWrapper(dir, cfg.Gates[i]) })
			}
			return true, valid && larkgate.ProveGateReadOnlyArgs(cfg, i, args, cwd, literal)
		}
		if cmd == "lark-cli" {
			return true, valid && larkgate.ProveLarkCLIReadOnlyArgs(cfg, args, n.cli.RiskIn(ctx, cfg, true), n.link.RemoteSession(sid), false) == ""
		}
		if !valid {
			return false, false
		}
		return secgate.MatchDispatchReadonlyPolicy(cfg.Policy, cmd, args, launchers.LocalProgram)
	}
}
