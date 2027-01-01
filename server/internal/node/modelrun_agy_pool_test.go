// Universal re-exec child entry for -test.run=^TestAgyWarmFakeACPHelper$; keep this file out of node_shard tags (Refs #33387).
package node

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
)

// TestAgyWarmFakeACPHelper is re-executed as a subprocess by the warm-pool tests to emulate both
// `agy acp` (JSON-RPC 2.0 over stdio) and cold `agy --input-format stream-json --output-format stream-json`
// deterministically, cross-platform, and with zero network calls. The implementation lives with the other
// Antigravity model-run tests in agentexec/agy/agymodels; this entry keeps the root test binary re-executable.
func TestAgyWarmFakeACPHelper(t *testing.T) {
	if os.Getenv("PERSONA_FAKE_ACP_HELPER") != "1" {
		return
	}
	exitNodeTest(agyfakeacp.Run(os.Args[1:]))
}
