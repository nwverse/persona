package schedule

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// originTaskKind is conversationhistory.OriginTask's persisted origin value. The schedule package must not import
// conversationhistory because its tests import schedule, which would create a test import cycle.
const originTaskKind = "task"

// scheduleOriginStore is the small read-only host the origin book needs to read the persisted ledger. The schedule
// component does not own conversation starts, so the other origin-book callbacks are unused by Of.
type scheduleOriginStore struct{ store platform.Store }

func (h scheduleOriginStore) OriginStore() origins.Store { return h.store }
func (h scheduleOriginStore) Logf(string, ...any)        {}
func (h scheduleOriginStore) SameMachine(a, b string) bool {
	return a == b
}
func (h scheduleOriginStore) AssistantRow(proto.Session) bool { return false }
func (h scheduleOriginStore) SideStarting(string) bool        { return false }
func (h scheduleOriginStore) MainConversation(context.Context) string {
	return ""
}
func (h scheduleOriginStore) TitledBy(string) string { return "" }
func (h scheduleOriginStore) FirstMessage(context.Context, string, string) (string, bool, bool) {
	return "", false, false
}
func (h scheduleOriginStore) Evidence(context.Context) origins.Evidence               { return origins.Evidence{} }
func (h scheduleOriginStore) Backfilled(context.Context, []origins.InboxConversation) {}

// TaskOriginForRun resolves the immutable conversation that created the schedule task whose run session is self.
// It accepts only a unique task claim and a server-recorded task-start origin for the run session. Missing, conflicting,
// visitor, backfilled, or ref-mismatched provenance fails closed.
func (c *Component) TaskOriginForRun(ctx context.Context, machine, self string) (originMachine, originSession string, ok bool) {
	if machine == "" || self == "" {
		return "", "", false
	}
	tasks, runs, _, err := c.PeekSchedule(ctx)
	if err != nil {
		return "", "", false
	}
	if runs == nil {
		st := c.host.Store()
		if st == nil {
			return "", "", false
		}
		if found, readErr := st.Setting(ctx, RunsKey, &runs); readErr != nil {
			return "", "", false
		} else if !found {
			runs = nil
		}
	}

	var task *Task
	runOrigins := map[[2]string]struct{}{}
	for i := range tasks {
		candidate := &tasks[i]
		claimsRun := candidate.RunSessionID == self &&
			(candidate.RunMachineID == "" || candidate.RunMachineID == machine)
		for _, run := range runs {
			if run.RefID != candidate.ID || run.SessionID != self {
				continue
			}
			if run.MachineID != "" && run.MachineID != machine {
				continue
			}
			claimsRun = true
			if run.OriginMachineID != "" || run.OriginSessionID != "" {
				runOrigins[[2]string{run.OriginMachineID, run.OriginSessionID}] = struct{}{}
			}
		}
		if !claimsRun {
			continue
		}
		if task != nil && task.ID != candidate.ID {
			return "", "", false
		}
		task = candidate
	}
	if task == nil || task.Visitor || task.DMVisitor != "" {
		return "", "", false
	}

	store := c.host.Store()
	if store == nil {
		return "", "", false
	}
	book := origins.NewBook(scheduleOriginStore{store: store})
	record, read := book.Of(ctx, self)
	if !read || !record.Is(originTaskKind) || !record.ByStart() ||
		record.Ref() != task.ID || record.Visitor() || record.VisitorTree() != "" ||
		!record.Names(machine) {
		return "", "", false
	}

	originMachine, originSession = task.OriginMachineID, task.OriginSessionID
	if originMachine != "" || originSession != "" {
		if originMachine == "" || originSession == "" {
			return "", "", false
		}
		return originMachine, originSession, true
	}

	switch len(runOrigins) {
	case 1:
		for pair := range runOrigins {
			originMachine, originSession = pair[0], pair[1]
		}
		if originMachine == "" || originSession == "" {
			return "", "", false
		}
	default:
		// No run-history origin, or conflicting records: use the legacy source only when it is a different session.
		if len(runOrigins) != 0 || task.SessionID == "" || task.SessionID == self || task.MachineID == "" {
			return "", "", false
		}
		originMachine, originSession = task.MachineID, task.SessionID
	}
	if originMachine == "" || originSession == "" {
		return "", "", false
	}
	return originMachine, originSession, true
}
