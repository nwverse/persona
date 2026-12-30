package termhost

import (
	"runtime"

	"github.com/nwverse/persona/server/internal/proto"
)

// RunsAgyPane reports whether an Antigravity CLI start can open a pane in terminal host kind on this computer.
func RunsAgyPane(kind string) bool { return runsAgyPane(kind, runtime.GOOS) }

// runsAgyPane leaves out Orca on Windows: its process scan there does not recognize agy, so the start would time out.
func runsAgyPane(kind, goos string) bool {
	switch kind {
	case proto.EngineHerdr, proto.EngineHerdrCore:
		return true
	case proto.EngineOrca:
		return goos != "windows"
	}
	return false
}
