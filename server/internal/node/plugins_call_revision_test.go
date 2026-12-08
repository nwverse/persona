package node

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPluginCallRevisionFenceRejectsAStaleOnePasswordProgram(t *testing.T) {
	ph := &pluginHost{running: map[string]*pluginRun{
		"onepassword": {spec: proto.PluginNodeStart{ID: "onepassword", Version: "0.4.10", Revision: 41}},
	}}
	for _, call := range []proto.PluginNodeCall{
		{ID: "onepassword", Method: "op.authorize", Version: "0.4.11", Revision: 42},
		{ID: "onepassword", Method: "op.authorize", Version: "0.4.11"},
		{ID: "onepassword", Method: "op.authorize", Revision: 42},
	} {
		_, err := ph.call(context.Background(), call)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeExtensionUpdateRequired {
			t.Fatalf("call %+v: err = %v, want %s", call, err, proto.CodeExtensionUpdateRequired)
		}
	}
}

func TestPluginCallRevisionFenceLeavesOrdinaryCallsAndCurrentRevisionsAlone(t *testing.T) {
	r := &pluginRun{spec: proto.PluginNodeStart{Version: "0.4.11", Revision: 42}}
	if err := pluginCallRevisionCurrent(r, proto.PluginNodeCall{Method: "op.vaults"}); err != nil {
		t.Fatalf("ordinary call gained a revision requirement: %v", err)
	}
	if err := pluginCallRevisionCurrent(r, proto.PluginNodeCall{Method: "op.authorize", Version: "0.4.11", Revision: 42}); err != nil {
		t.Fatalf("current release refused: %v", err)
	}
}
