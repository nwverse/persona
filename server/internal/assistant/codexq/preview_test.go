package codexq

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeCannotClaimInternalApproval(t *testing.T) {
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "sample_rebuild", InternalReversible: true}
	if StripCardFields(ix).InternalReversible {
		t.Fatal("untrusted caller marked an internal approval")
	}
}
