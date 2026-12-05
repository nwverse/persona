package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// The views' test hooks (#23800): what only the root's integration tests take of the views' state, which they seed
// and read through the Service. Each goes when the last test that uses it moves into the component.

// setTimelineImportanceChat makes the timeline's importance judge ask m instead of its purpose's model (nil: the
// purpose's again; timeline_importance.go).
func (s *Service) setTimelineImportanceChat(m timelineImportanceChatModel) {
	s.timelineImportanceChat = m
}

// waitTimelineImportance waits until the importance judge's jobs have finished.
func (s *Service) waitTimelineImportance() { s.timelineImportanceWorkers.wg.Wait() }

// timelineImportanceInCooldown: the importance judge holds (machine, session) back at now after a failed call.
func (s *Service) timelineImportanceInCooldown(machine wireids.MachineID, session wireids.SessionID, now time.Time) bool {
	return s.timelineImportanceWorkers.inCooldown(machine, session, now)
}

// pageEventWaiting is whether ui's invalidation waits to be told, and when ui was last told (pages_events.go).
func (s *Service) pageEventWaiting(ui string) (waiting bool, last time.Time) {
	e := &s.pages.events
	e.mu.Lock()
	defer e.mu.Unlock()
	_, waiting = e.queue.pending[ui]
	return waiting, e.queue.last[ui]
}

// pageRefreshOf is page id's refresh while one runs (pages_watch_ui.go): its state, when its routine started, and
// whether its turn is watched.
func (s *Service) pageRefreshOf(id string) (state string, startAt time.Time, watching, ok bool) {
	rs := &s.pages.events.refresh
	rs.mu.Lock()
	defer rs.mu.Unlock()
	e := rs.active[id]
	if e == nil {
		return "", time.Time{}, false, false
	}
	return e.state, e.startAt, e.watching, true
}

// pagesPreempted counts the tap deliveries that would have interrupted a turn (pages_actions.go: it must stay 0).
func (s *Service) pagesPreempted() int64 { return s.pages.preempted.Load() }

// viewEventsWaiting counts the card notifications waiting to be coalesced (views.go).
func (s *Service) viewEventsWaiting() int {
	s.viewEvents.mu.Lock()
	defer s.viewEvents.mu.Unlock()
	return len(s.viewEvents.pending)
}

// viewMemoConversations counts the conversations whose cards the feed snapshot's memo holds (views.go).
func (s *Service) viewMemoConversations() int {
	s.viewMemo.mu.Lock()
	defer s.viewMemo.mu.Unlock()
	return len(s.viewMemo.index)
}
