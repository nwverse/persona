package sessionlist

import (
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// A last observation older than this window cannot explain a restart.
const restartWindow = 2 * record.RanAtEvery

type Restart struct {
	state      *record.Store
	node, host time.Time

	hosts  HostEvidence
	claude func() (map[string]bool, bool)
	logger *log.Logger
}
type HostEvidence interface {
	PaneHostStartTime(string) time.Time
	PaneHostAnswered(string) bool
}

func NewRestart(state *record.Store, node, host time.Time, h HostEvidence, open func() (map[string]bool, bool), logger *log.Logger) Restart {
	return Restart{state, node, host, h, open, logger}
}

// A machine or terminal-host restart takes herdr's panes with it (#1879). A restart of personad alone (an update)
// leaves the host and its panes running, so restart classification compares against the actual host/herdr boundary
// (RestartBoundaryForPane) rather than only n.node, and exempts explicit clean stops.
func (n Restart) MarkInterrupted(rows []proto.Session, live map[string]bool) {
	var open map[string]bool
	var scanComplete bool
	for i := range rows {
		s := &rows[i]
		if s.Status != proto.StatusOffline || live[s.SessionID] {
			continue
		}
		st, ok := n.state.Get(s.SessionID)
		if !ok || st.Pane() == "" || st.StartedAt().IsZero() {
			continue
		}
		hostStart := n.hosts.PaneHostStartTime(st.Pane())
		interrupted, recordRestart, boundary := record.ClassifyRestartInterruption(st.StartedAt(), st.RanAt(), st.StopCause(), st.StopCauseAt(), n.node, n.host, hostStart, restartWindow)
		if !interrupted {
			continue
		}
		if !n.hosts.PaneHostAnswered(st.Pane()) {
			continue
		}
		if open == nil {
			open, scanComplete = n.claude()
		}
		if open[s.SessionID] {
			continue
		}
		s.Status = proto.StatusInterrupted
		if scanComplete && s.State == "" {
			s.SetRestartGone(true)
		}
		if recordRestart {
			n.state.Stopped(s.SessionID, proto.StopRestart)
			if n.logger != nil {
				n.logger.Printf("session %s: stopped by the restart (last seen running %s before it)", s.SessionID[:min(len(s.SessionID), 8)],
					boundary.Sub(time.Unix(st.RanAt(), 0)).Round(time.Second))
			}
		}
	}
}
