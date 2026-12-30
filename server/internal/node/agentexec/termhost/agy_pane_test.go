package termhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRunsAgyPane(t *testing.T) {
	for _, tc := range []struct {
		kind string
		goos string
		want bool
	}{
		{proto.EngineHerdr, "linux", true},
		{proto.EngineHerdr, "darwin", true},
		{proto.EngineHerdr, "windows", true},
		{proto.EngineHerdrCore, "linux", true},
		{proto.EngineHerdrCore, "darwin", true},
		{proto.EngineHerdrCore, "windows", true},
		{proto.EngineOrca, "linux", true},
		{proto.EngineOrca, "darwin", true},
		{proto.EngineOrca, "windows", false},
		{proto.HostAgy, "linux", false},
		{proto.EnginePaseo, "linux", false},
		{"", "linux", false},
	} {
		if got := runsAgyPane(tc.kind, tc.goos); got != tc.want {
			t.Errorf("runsAgyPane(%q, %q) = %v, want %v", tc.kind, tc.goos, got, tc.want)
		}
	}
}
