package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageDoesNotHideProxyWrite(t *testing.T) {
	gates := []proto.CommandGate{proxiedGate("https://api.example.test")}
	for _, tc := range []struct {
		command       string
		usage, refuse bool
	}{
		{"ex --help", true, false},
		{"timeout 20 ex --help 2>&1 | head -5", true, false},
		{"ex --help POST /tasks", false, true},
		{"ex --help && ex POST /tasks '{}'", false, true},
		{"ex POST /tasks '{}'", false, false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if got := GateUsagePipeline(tc.command, gates, "ex"); got != tc.usage {
				t.Fatalf("usage = %v, want %v", got, tc.usage)
			}
			verdict := ClassifyLark(tc.command, gates, "", nil)
			if why := MixedProxyRefusal(gates, verdict); (why != "") != tc.refuse {
				t.Fatalf("refusal = %q, want refused %v", why, tc.refuse)
			}
		})
	}
}
