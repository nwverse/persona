package node

import (
	"context"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Minimal compatibility aliases and runtime seam kept for out-of-slice root files that still reference
// these names (e.g. cursor_probe_wire.go, assistant_codex_memory.go, runtime_*_test.go,
// larkgate_card_context_test.go). All in-slice production and test callers invoke internal/node/larkgate directly.

type larkCall = larkgate.LarkCall
type larkVerdict = larkgate.LarkVerdict
type larkCardContext = larkgate.LarkCardContext
type larkRisk = larkgate.LarkRisk
type larkDownloadOpts = larkgate.LarkDownloadOpts

const larkCardContextAgent = larkgate.LarkCardContextAgent
const larkCLIMissing = larkgate.LarkCLIMissing
const larkProfileEnvName = larkgate.LarkProfileEnvName

var timeoutArg = larkgate.TimeoutArg
var larkCardContextTimeout = larkgate.LarkCardContextTimeout

// The CLI card-context reader stays a package variable so existing runtime tests can substitute a fake.
var larkContextFromCLI = func(ctx context.Context, n *Node, cfg proto.AssistantLark, c larkCall) larkCardContext {
	return larkgate.LarkContextFromCLI(ctx, n, cfg, c)
}

func safeRedirect(r string) bool { return larkgate.SafeRedirect(r) }

func init() {
	// The engine resolves the optional lark gate through the node's live module set.
	larkgate.SetModuleSet(nodeModules)
}
