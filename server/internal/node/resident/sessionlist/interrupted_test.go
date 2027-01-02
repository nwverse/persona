package sessionlist

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type answeringHost struct{}

func (answeringHost) PaneHostStartTime(string) time.Time { return time.Time{} }
func (answeringHost) PaneHostAnswered(string) bool       { return true }

// Which stopped sessions a restart cut off, by when they started and were last seen to run, and what is recorded of it.
func TestMarkInterrupted(t *testing.T) {
	state := record.New(nil, nil)
	boot := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	before, recent, stale := boot.Add(-time.Hour), boot.Add(-3*time.Minute).Unix(), boot.Add(-4*time.Hour).Unix()
	const offline, cutOff = proto.StatusOffline, proto.StatusInterrupted
	cases := []struct {
		id        string
		st        recordtest.Row
		was, want string
		cause     proto.StopCause
	}{
		{"never seen to run", recordtest.Row{Pane: "p", StartedAt: before}, offline, cutOff, proto.StopUnknown},
		{"ended on its own", recordtest.Row{Pane: "p", StartedAt: boot.Add(time.Hour)}, offline, offline, proto.StopUnknown},
		{"no pane", recordtest.Row{StartedAt: before}, offline, offline, proto.StopUnknown},
		{"still running", recordtest.Row{Pane: "p", StartedAt: before}, offline, offline, proto.StopUnknown},
		{"working", recordtest.Row{Pane: "p", StartedAt: before}, proto.StatusWorking, proto.StatusWorking, proto.StopUnknown},
		{"blocked, no record", recordtest.Row{}, proto.StatusBlocked, proto.StatusBlocked, proto.StopUnknown},
		{"no record", recordtest.Row{}, offline, offline, proto.StopUnknown},
		{"ran until the restart", recordtest.Row{Pane: "p", StartedAt: before, RanAt: recent}, offline, cutOff, proto.StopRestart},
		{"cut off, recorded", recordtest.Row{Pane: "p", StartedAt: before, RanAt: recent, StopCause: proto.StopRestart}, offline, cutOff, proto.StopRestart},
		{"ran long before", recordtest.Row{Pane: "p", StartedAt: before, RanAt: stale}, offline, offline, proto.StopUnknown},
		{"an earlier restart", recordtest.Row{Pane: "p", StartedAt: before, RanAt: stale, StopCause: proto.StopRestart}, offline, offline, proto.StopRestart},
	}
	for _, cause := range []proto.StopCause{proto.StopTaskCompleted, proto.StopExit, proto.StopIdle, proto.StopUser, proto.StopTimeout} {
		cases = append(cases, cases[0])
		c := &cases[len(cases)-1]
		c.id, c.st.RanAt, c.st.StopCause, c.want, c.cause = "clean stop "+string(cause), recent, cause, offline, cause
	}
	rows := make([]proto.Session, len(cases))
	for i, tc := range cases {
		if rows[i] = (proto.Session{SessionID: tc.id, Status: tc.was, Assistant: tc.id == "cut off, recorded"}); !strings.Contains(tc.id, "no record") {
			recordtest.Set(state, tc.id, tc.st)
		}
	}
	restart := NewRestart(state, boot, time.Time{}, answeringHost{}, func() (map[string]bool, bool) { return nil, true }, nil)
	seen := map[string]bool{"still running": true}
	restart.coverOffline(rows, seen)
	for i, tc := range cases {
		if !seen[tc.id] {
			t.Errorf("offline row %q absent from the ledger for later sources", tc.id)
		}
		st, _ := state.Get(tc.id)
		if got := st.StopCause(); rows[i].Status != tc.want || got != tc.cause || rows[i].RestartGone() != (tc.want == cutOff) {
			t.Errorf("%s: status %q, stop cause %q, restart_gone %v, want %q, %q, %v", tc.id, rows[i].Status, got, rows[i].RestartGone(), tc.want, tc.cause, tc.want == cutOff)
		}
	}
}
