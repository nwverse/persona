package larkgate

import (
	"context"
	"os/exec"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProveReadonlyCLI checks an invocation without a session lease. An unverified
// or changed configuration can never supply an executable for the shim.
func (n Link) ProveReadonlyCLI(ctx context.Context, in nodeproto.CLIInvocation, cli CLILookup) nodeproto.CLIApproval {
	snap := n.Snapshot(ctx)
	cfg, gen, valid := snap.Config(), snap.Generation(), snap.Verified()
	if !valid || cfg.CLI == nil || LarkGateRules() == nil || ctx.Err() != nil {
		return nodeproto.CLIApproval{Reason: "node-larkgate.readonly_unavailable"}
	}
	bin := cli.BinIn(ctx, cfg.CLI)
	if _, err := exec.LookPath(bin); !filepath.IsAbs(bin) || err != nil {
		return nodeproto.CLIApproval{Reason: "node-larkgate.readonly_unavailable"}
	}
	if reason := ProveLarkCLIReadOnlyArgs(cfg, in.Args, cli.RiskIn(ctx, cfg, true), false, true); reason != "" {
		return nodeproto.CLIApproval{Reason: reason}
	}
	reply := n.ReadonlyCLIReply(ctx, cfg, gen, bin)
	if !reply.Allow {
		return nodeproto.CLIApproval{Reason: "node-larkgate.readonly_unavailable"}
	}
	return reply
}

// ReadonlyCLIReply rechecks the generation because resolution and risk probes can outlive a policy refresh.
func (n Link) ReadonlyCLIReply(ctx context.Context, cfg proto.AssistantLark, gen uint64, bin string) nodeproto.CLIApproval {
	n.ObserveTransport()
	snap := n.Policy().Snapshot()
	if !snap.Verified() || snap.Generation() != gen ||
		LarkGateRules() == nil || ctx.Err() != nil {
		return nodeproto.CLIApproval{}
	}
	return nodeproto.CLIApproval{Allow: true, Bin: bin, Prefix: LarkCLIProfile(cfg.CLI)}
}
