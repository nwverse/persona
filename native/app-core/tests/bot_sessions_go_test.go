// Compiled with go test -overlay in the fleetstate test package. Decode the same
// node rows as the fixture reader and return the real encoded hub rows to Web.
package fleetstate_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeBotSessions(t *testing.T) {
	dir := os.Getenv("PERSONA_BOT_TEST_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []struct {
		Row    proto.Session `json:"row"`
		SeenAt string        `json:"seen_at"`
	}
	if err := json.Unmarshal(data, &inputs); err != nil {
		t.Fatal(err)
	}
	rows := make([]proto.Session, len(inputs))
	for i := range inputs {
		s := &inputs[i].Row
		s.SeenAt = time.Time{}
		if stamp := inputs[i].SeenAt; stamp != "" {
			s.SeenAt, err = time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatal(err)
			}
		}
		s.State = fleetstate.AgentState(*s, s.SeenAt)
		s.UnseenResult = fleetstate.PendingUnseenResult(s, false, false)
		fleetstate.DecorateAwaits(s, fleetstate.AskTextFunc(func(_, text string) string {
			if s.IsBot() {
				t.Fatalf("row %d extracted a bot question", i)
			}
			return closeout.AskOf(text)
		}))
		rows[i] = *s
	}
	data, err = json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rows.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
