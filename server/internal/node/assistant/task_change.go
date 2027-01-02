package assistant

import (
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// TaskChange is one thing learned about a process's background tasks: a list read, a list or an event it reported
// (TaskNews), how a Stop ended (TurnInterrupted), or what it knew as a connection took it over (TasksTakenOver).
type TaskChange interface {
	// change applies it once, and says whether p's list, tasks, goes to its conversation's record.
	change(p *Process, at taskPlace) (tasks []string, save bool)
}

// taskPlace is who has p's conversation as a change applies.
type taskPlace struct {
	Seat
	id       string
	other    bool // another process already owns this id
	current  bool // p is the conversation's process on this connection
	kept     bool // p waits for the next connection
	recorded bool // the conversation has a record here
	over     bool // this connection handed its conversations over
}

// changeTasks applies c to p, unless p is on another connection by now: here is false then, and nothing was done.
// recorded: the conversation has a record on this one.
func (s Seat) changeTasks(p *Process, c TaskChange, recorded bool) (tasks []string, save, here bool) {
	id, _ := ExitSnapshot(p)
	at := taskPlace{Seat: s, id: id, recorded: recorded}
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	current := s.owner.bySession[id]
	at.current, at.other = current == p, current != nil && current != p
	at.kept = !at.current && s.at != nil && s.at.kept.Has(id, p)
	at.over = s.owner.recoveryClosed
	if on := p.Connection(); on != nil && on != s.on {
		return nil, false, false
	}
	tasks, save = c.change(p, at)
	return tasks, save, true
}

type observedTasks struct{ news TaskNews }

// TasksObserved is what p's lines or its connection told.
func TasksObserved(news TaskNews) TaskChange { return observedTasks{news} }

func (c observedTasks) change(p *Process, at taskPlace) ([]string, bool) {
	return p.Observe(c.news, at.current, at.kept)
}

type tasksTakenOver struct{ by Connection }

// TasksTakenOver is what a process taken over by a connection had learned. One that reported no list yet is left out: that
// says nothing about what the record still has to tell the conversation.
func TasksTakenOver(by Connection) TaskChange { return tasksTakenOver{by} }

func (c tasksTakenOver) change(p *Process, at taskPlace) ([]string, bool) {
	tasks, told := p.ToldTasks()
	return tasks, told && at.current && at.on == c.by && !p.Stopped() && !p.StoppingTasks()
}

type turnInterrupted struct{ failed bool }

// TurnInterrupted is the end of a Codex Stop; failed: its thread did not take it, so the process is let go.
func TurnInterrupted(failed bool) TaskChange { return turnInterrupted{failed} }

func (c turnInterrupted) change(p *Process, at taskPlace) (tasks []string, save bool) {
	left := !at.current && !at.kept && (at.other || at.over)
	p.TasksStopped(!left)
	if left {
		return nil, false
	}
	if c.failed {
		if at.kept {
			p.KeepLaunch(&at.at.launches)
			at.at.kept.Delete(at.id)
		} else if at.current {
			p.KeepLaunch(at.policy)
			p.RetireRunner()
			at.owner.leaveAllLocked(at.id, p)
		}
	}
	if at.at != nil && (at.kept || !at.recorded) {
		at.at.stopLocked(at.id, p)
	}
	return nil, !at.kept || c.failed
}

// CommitTasks checks the process and its binding inside the record transaction.
// A false result sends the observation to the new connection's store.
func (s Seat) CommitTasks(rows *record.Store, p *Process, change TaskChange) bool {
	return rows.CommitProcessTasks(p.ID(), func(recorded bool) (recordwire.AssistantLaunch, []string, bool, bool) {
		tasks, save, here := s.changeTasks(p, change, recorded)
		return LaunchOf(p, p.ID()), tasks, save, here
	})
}

// PersistAdoptedTasks publishes only what this generation still owns. A later
// connection receives its own adoption event if it won the race.
func (s Seat) PersistAdoptedTasks(rows *record.Store, adopted []*Process) {
	for _, p := range adopted {
		s.CommitTasks(rows, p, TasksTakenOver(s.on))
	}
}

func (s Seat) StoppedTasks() (stopped []recordwire.AssistantLaunch) {
	for id, p := range s.TakeStopped() {
		stopped = append(stopped, LaunchOf(p, id))
	}
	return stopped
}
