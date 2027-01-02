package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A restart receipt is for the process that ran as it was written, whose start it keeps in microseconds. It marks that one
// alone, again after a lost write, and leaves any other record as it is.
func TestRestartReceiptAgainstCurrentRecord(t *testing.T) {
	started := time.Now().Add(-time.Minute).Truncate(time.Microsecond).Add(789)
	previous, at := int64(5), time.Now().UnixNano()
	for _, tc := range []struct {
		name     string
		started  time.Time
		cause    proto.StopCause
		revision int64
		applies  bool
	}{
		{"the same process, read back in microseconds", started.Truncate(time.Microsecond), proto.StopUnknown, previous, true},
		{"stopped by the user", started, proto.StopUser, previous, false},
		{"quit by the user", started, proto.StopExit, previous, false},
		{"new input", started, proto.StopUnknown, previous + 1, false},
		{"another process", started.Add(time.Microsecond), proto.StopUnknown, previous, false},
		{"marked already", started, proto.StopRestart, at, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, s := t.TempDir(), recordtest.New(nil)
			if err := QueueRestart(dir, "session", started, previous, at); err != nil {
				t.Fatal(err)
			}
			for range 2 { // the second time the first write was lost
				recordtest.Set(s, "session", recordtest.Row{Launcher: "codex", StartedAt: tc.started, StopCause: tc.cause, StopCauseAt: tc.revision})
				ReplayRestarts(dir, s.ReplayRestart, t.Errorf)
				st, _ := recordtest.Get(s, "session")
				if marked := st.StopCause == proto.StopRestart && st.StopCauseAt == at; tc.applies && !marked ||
					!tc.applies && (st.StopCause != tc.cause || st.StopCauseAt != tc.revision) {
					t.Fatalf("stopped by %q at %d", st.StopCause, st.StopCauseAt)
				}
			}
		})
	}
}
