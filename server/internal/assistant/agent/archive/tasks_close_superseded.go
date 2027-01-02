package archive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Archiving the Agents a later Agent took a task over from (#25467). A continuation (task_plan's continues) or a
// todo_id takeover stops the Agents working on the to-do. A planned continuation keeps their links until its
// replacement takes over. The terminals and released links stay in the task's history. When the task is done, its
// current Agent is stopped and archived as task_retired (tasks_close.go), but doneTaskAgents leaves released links
// out, so the Agent it replaced stayed in the lists until the closed-session pass took it days later, or never while
// a host still held it.
//
// This pass archives such an Agent with the same task_retired source once the task is done, without stopping
// anything: the takeover stopped it already. Only an Agent the same to-do let go of for a later Agent of its own
// counts, and only while no other to-do has linked it since: one moved to another task, removed from this one by
// hand (dismissed), a review's reviewer, or let go with no Agent after it is not this pass's. It must be closed and
// quiet in the sense of the closed-session archive (autoArchivable, with taskCloseIdle for its idle time), started
// by Persona, not archived or restored since the task was done (that was someone's choice), not filed under a
// direction, and without owner activity (sessionActivityReason).

// supersededArchivable says whether c, a superseded agent of a task done at doneAt, may be archived now.
func supersededArchivable(c proto.Session, doneAt, now time.Time, idle time.Duration) bool {
	if !c.StartedByPersona {
		return false
	}
	if at := c.ArchiveChangedAt; at != nil && !at.Before(doneAt) {
		return false // archived or restored since the task was done
	}
	return archiveread.AutoArchivable(c, now, idle, false, false, true, false, doneAt)
}

// ArchiveSuperseded archives the superseded agents of done tasks that may be archived now.
func (s *Owner) ArchiveSuperseded(ctx context.Context, h SupersededHost, now time.Time, idle time.Duration) {
	if !h.TodosLoaded() {
		return
	}
	agents := h.SupersededAgents()
	if len(agents) == 0 {
		return
	}
	reachable := map[string]bool{}
	for _, d := range h.DeviceList(ctx) {
		reachable[d.ID] = d.Reachable
	}
	lists := map[string]map[string]proto.Session{}
	var filed map[[2]string]bool
	filedRead := false
	for _, a := range agents {
		if !reachable[a.MachineID()] {
			continue
		}
		c, ok := h.DoneTaskAgentRow(ctx, lists, a)
		if !ok || !supersededArchivable(c, a.DoneAt(), now, idle) {
			continue
		}
		if !filedRead {
			var err error
			if filed, err = h.FiledSessions(ctx); err != nil {
				h.Logf("superseded task agents: %v", err)
				return
			}
			filedRead = true
		}
		canonical := h.Canonical(a.MachineID())
		isFiled := false
		for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
			isFiled = isFiled || filed[[2]string{canonical, id}]
		}
		if isFiled || h.SessionActivityReason(ctx, a.MachineID(), a.SessionID(), now) != "" || !h.SupersededCurrent(a) {
			continue
		}
		h.Logf("task %s: archiving agent %s/%s a later agent took the task over from", a.TodoID(), a.MachineID(), textfmt.Short(a.SessionID()))
		h.RetireSuperseded(ctx, a, c)
	}
}
