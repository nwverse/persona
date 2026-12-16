package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNotLoggedInWithoutSignedOutStillBlocks(t *testing.T) {
	for _, rec := range []LauncherHealth{
		{Machine: "alpha", State: HealthNotLoggedIn, Channel: proto.NativeChannel("agy"), Source: HealthSourceCheck},
		{Machine: "alpha", State: HealthNotLoggedIn, Channel: proto.NativeChannel("agy"), Source: HealthSourceStart, CheckedAt: time.Now().Add(-HealthSignedOutTrust)},
		{Machine: "alpha", State: HealthNotLoggedIn, Agent: "agy", Launcher: "agy", SignedOutAt: time.Now()},
	} {
		var d ExecDecl
		d.foldNotLoggedIn(rec)
		if !d.channelNotLoggedIn["alpha"]["native:agy"] || len(d.unhealthyPairs) != 0 {
			t.Fatalf("lost sign-in failure %+v", rec)
		}
	}
}
