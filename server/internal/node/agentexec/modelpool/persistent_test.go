package modelpool

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type strictValidation struct{ fakeValidation }

func (*strictValidation) ValidModes(mode, effort string) error {
	return ValidateModesForAgent("claude", mode, effort)
}

func TestPersistentEffortStartAndResume(t *testing.T) {
	for _, kind := range []string{"codex", "claude", "traex", "cursor", "agy"} {
		t.Run(kind, func(t *testing.T) {
			want := kind == "codex"
			f := &strictValidation{fakeValidation{assistantAgent: kind, agentType: kind, stateLauncher: kind, procFound: true, procAlive: true, procAgent: kind}}
			const e = "persistent"
			if got := proto.ValidModelRunEffort(kind, e); got != want {
				t.Errorf("model.run valid=%v", got)
			}
			if err := ValidateModesForAgent(kind, "", e); (err == nil) != want {
				t.Errorf("start error=%v", err)
			}
			if err := ValidateAssistantModes(t.Context(), kind, "", e, f); (err == nil) != want {
				t.Errorf("assistant start error=%v", err)
			}
			if err := ValidateAssistantSessionModes(t.Context(), "session", "", e, f); (err == nil) != want {
				t.Errorf("live error=%v", err)
			}
			f.procAlive = false
			if err := ValidateAssistantSessionModes(t.Context(), "session", "", e, f); (err == nil) != want {
				t.Errorf("resume error=%v", err)
			}
		})
	}
}
