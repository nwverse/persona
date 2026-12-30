package memoryhost

import (
	"fmt"
	"testing"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
)

func TestOriginalRosterLookup(t *testing.T) {
	for _, n := range []int{6, 500} {
		r := rawRoster{refs: map[string]func() bool{}, until: time.Now().Add(time.Minute), purges: memorypurge.Revision()}
		for i := range n {
			r.refs[fmt.Sprintf("conversation:%064d", i)] = func() bool { return true }
		}
		key := fmt.Sprintf("conversation:%064d", n-1)
		start := time.Now()
		for range 10000 {
			if !r.allows(key) || r.allows("conversation:unknown") {
				t.Fatal("wrong read grant")
			}
		}
		t.Logf("%d sources, mean two candidate checks %s", n, time.Since(start)/10000)
		r.until = start
		if r.allows(key) || (*rawRoster)(nil).allows(key) {
			t.Fatal("stale grant")
		}
	}
}
