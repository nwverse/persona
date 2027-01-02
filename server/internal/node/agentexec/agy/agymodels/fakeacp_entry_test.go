package agymodels

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
)

// TestAgyWarmFakeACPHelper is re-executed by the warm-pool tests as the fake agy process.
func TestAgyWarmFakeACPHelper(t *testing.T) {
	if os.Getenv("PERSONA_FAKE_ACP_HELPER") != "1" {
		return
	}
	os.Exit(agyfakeacp.Run(os.Args[1:]))
}
