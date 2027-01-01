package codexdaemon

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestCodexRecordedEffortPrecedesModelDefault(t *testing.T) {
	n := remoteTestNode(t)
	c := &Remote{models: map[string]agentexec.CodexModelEfforts{"gpt-test": {Def: "low"}}}
	thread := Thread{model: "gpt-test"}
	if got := n.EffortNow("session", c, thread, "max"); got != "max" {
		t.Fatalf("recorded session effort replaced by model default: %q", got)
	}
	if got := n.EffortNow("session", c, thread, ""); got != "low" {
		t.Fatalf("a thread without recorded effort lost its known model default: %q", got)
	}
	thread.effort = "high"
	if got := n.EffortNow("session", c, thread, "max"); got != "high" {
		t.Fatalf("explicit live thread settings must still win: %q", got)
	}
}
