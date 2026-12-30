package panebind

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTookFirstMessage(t *testing.T) {
	for _, tc := range []struct {
		agent    string
		hostKind string
		status   string
		want     bool
	}{
		{agentName, host.Orca, proto.StatusDone, false},
		{agentName, host.Herdr, proto.StatusDone, true},
		{"cursor", host.Orca, proto.StatusDone, true},
		{agentName, host.Orca, proto.StatusWorking, true},
		{agentName, host.Herdr, proto.StatusWorking, true},
		{"cursor", host.Orca, proto.StatusWorking, true},
		{agentName, host.Orca, proto.StatusBlocked, true},
		{agentName, host.Herdr, proto.StatusBlocked, true},
		{"cursor", host.Orca, proto.StatusBlocked, true},
		{agentName, host.Orca, proto.StatusIdle, false},
		{agentName, host.Herdr, proto.StatusIdle, false},
		{"cursor", host.Orca, proto.StatusIdle, false},
		{agentName, host.Orca, proto.StatusUnknown, false},
		{agentName, host.Herdr, proto.StatusUnknown, false},
		{"cursor", host.Orca, proto.StatusUnknown, false},
		{agentName, host.Orca, "", false},
		{agentName, host.Herdr, "", false},
		{"cursor", host.Orca, "", false},
	} {
		if got := TookFirstMessage(tc.agent, tc.hostKind, tc.status); got != tc.want {
			t.Errorf("TookFirstMessage(%q, %q, %q) = %v, want %v", tc.agent, tc.hostKind, tc.status, got, tc.want)
		}
	}
}
