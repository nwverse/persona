package work

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/work/internal/door"
)

// TestLook opens the owner state to the worktest kit. Its methods simulate the lifecycle events integration tests
// cannot drive through production operations (a lost start hook, a manager restart and a tool-ended status). The door
// key is only nameable inside the work module, so the root package reaches these through worktest.
type TestLook struct{ state *State }

// Look obtains the test handle with the internal door key.
func (s *State) Look(_ door.Key) TestLook { return TestLook{state: s} }

// ClearStretch removes the live work start and receipt reservation, simulating a lost start hook.
func (l TestLook) ClearStretch(id string) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()
	delete(l.state.working, id)
	delete(l.state.receipted, id)
}

// ResetOutcomes clears retained outcome keys, simulating a manager restart's in-memory loss.
func (l TestLook) ResetOutcomes() {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()
	l.state.outcomes = map[string]time.Time{}
}

// MarkAwaitingAnswer records that a stopped status still ends in a tool, so the next answer update retries settlement.
func (l TestLook) MarkAwaitingAnswer(machine, sid string) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()
	if l.state.awaitingAnswer == nil {
		l.state.awaitingAnswer = map[SessionRef]bool{}
	}
	l.state.awaitingAnswer[SessionRef{MachineID: machine, SessionID: sid}] = true
}

// AgeSends shifts every in-memory send note back by by, and when st is non-nil the same JSON rows under SendsOutKey,
// so a restart fixture sees the sends as older without changing the storage shape. st is the owner's own typed
// settings store surface; production code never calls this.
func (l TestLook) AgeSends(by time.Duration, st sendSettingStore) error {
	l.state.mu.Lock()
	for _, o := range l.state.sendsOut {
		for _, n := range o.notes {
			n.at = n.at.Add(-by)
			n.until = n.until.Add(-by)
		}
	}
	l.state.mu.Unlock()
	if st == nil {
		return nil
	}
	var list []storedAgent
	if _, err := st.Setting(context.Background(), SendsOutKey, &list); err != nil {
		return err
	}
	for i := range list {
		for j := range list[i].Sends {
			list[i].Sends[j].At = list[i].Sends[j].At.Add(-by)
			list[i].Sends[j].Until = list[i].Sends[j].Until.Add(-by)
		}
	}
	return st.PutSetting(context.Background(), SendsOutKey, list)
}
