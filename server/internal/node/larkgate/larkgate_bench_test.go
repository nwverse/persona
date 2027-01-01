package larkgate

import (
	"testing"

	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkGateWrite(b *testing.B) {
	second := exampleGate("https://api.example.com")
	second.Command, second.Script = "ex2", "example2/scripts/ex2.sh"
	gates := []proto.CommandGate{exampleGate(""), second}
	cmd := `for i in 1 2; do ex GET /messages/$i; done`
	b.ReportAllocs()
	for b.Loop() {
		for _, g := range gates {
			GateWrite([]proto.CommandGate{g}, cmd)
		}
		GateWrite(gates, cmd)
	}
}

// benchGates is two gates: the example one and a second with only a command name.
func benchGates() []proto.CommandGate {
	second := exampleGate("https://api.example.com")
	second.Command, second.Script = "ex2", "example2/scripts/ex2.sh"
	return []proto.CommandGate{exampleGate(""), second}
}

// The command an assistant's Bash call usually is: leading assignments, a timeout, a gated call with a variable.
const benchLarkCmd = `A=1 B=2 timeout 20 ex GET /conversations/$A/messages`

func BenchmarkClassifyLark(b *testing.B) {
	for _, bc := range []struct {
		name  string
		gates []proto.CommandGate
	}{{"NoGates", nil}, {"TwoGates", benchGates()}} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ClassifyLark(benchLarkCmd, bc.gates, "", nil)
				execassistant.ReadsOnlyMemory("timeout 5 cat MEMORY.md", "/tmp", "/tmp", TimeoutArg.MatchString, SafeRedirect)
			}
		})
	}
}
