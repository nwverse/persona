package codexdesktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexDesktopTurnFromRolloutTail(t *testing.T) {

	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	write := func(lines ...string) {
		f, _ := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		for _, l := range lines {
			f.WriteString(l + "\n")
		}
		f.Close()
	}
	write(`{"type":"session_meta","payload":{}}`, `{"type":"event_msg","payload":{"type":"task_started"}}`)
	if got, intr, _ := TurnInfo(p); got != proto.StatusWorking || intr {
		t.Fatalf("running turn = (%s, %v)", got, intr)
	}
	write(`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`)
	if got, intr, _ := TurnInfo(p); got != proto.StatusDone || !intr {
		t.Fatalf("interrupted turn = (%s, %v)", got, intr)
	}
	write(`{"type":"event_msg","payload":{"type":"task_started"}}`, `{"type":"event_msg","payload":{"type":"task_complete"}}`)
	if got, intr, _ := TurnInfo(p); got != proto.StatusDone || intr {
		t.Fatalf("finished turn = (%s, %v)", got, intr)
	}
}
