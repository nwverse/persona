package assistant

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const supervisorFollowUpAfter = 15 * time.Minute

// supervisorFollowUpSignal uses the persisted assignment ledger, independently of report delivery and the judge.
// A fresh assignment does not settle the owner's outstanding verification, but its stopped worker still needs supervision.
func supervisorFollowUpSignal(t Todo, agents []proto.Session, now time.Time) (superviseSignal, bool) {
	v := t.Supervision
	if v == nil || t.DoneAt != nil {
		return superviseSignal{}, false
	}
	for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
		if c.Status != proto.StatusIdle && c.Status != proto.StatusDone && c.Status != proto.StatusBlocked && c.Status != proto.StatusInterrupted {
			continue
		}
		assigned := taskRepositoryAgentLinkedAt(t, c.MachineID, c.SessionID)
		if w := v.ownerSessionWork(c.MachineID, c.SessionID); w != nil && w.AssignedAt.After(assigned) {
			assigned = w.AssignedAt
		}
		if assigned.IsZero() {
			continue
		}
		// Any supervisor review after this assignment already owns the outcome.
		reviewed := false
		for _, r := range v.Reviews {
			if !r.At.Before(assigned) {
				reviewed = true
				break
			}
		}
		if reviewed {
			continue
		}
		text := strings.ToLower(c.LastText)
		waiting := c.AwaitsReply || reportedWaitIntent(text) && (strings.Contains(text, "supervisor") || strings.Contains(text, "主管") || strings.Contains(text, "主对话") || strings.Contains(text, "上司") || strings.Contains(text, "your decision") || strings.Contains(text, "your reply") || strings.Contains(text, "your approval")) || strings.Contains(text, "等主管") || strings.Contains(text, "等你回复") || strings.Contains(text, "等您回复") || strings.Contains(text, "等你确认") || strings.Contains(text, "等你拍板") // i18n-ignore: literal worker output, not UI copy.
		freshCheckWork := v.state(t) == reviewUserCheck || v.state(t) == reviewPending
		if !waiting && !freshCheckWork {
			continue
		}
		since := assigned
		if c.UpdatedAt.After(since) {
			since = c.UpdatedAt
		}
		if now.Sub(since) < supervisorFollowUpAfter {
			continue
		}
		return superviseSignal{Todo: t.ID, Machine: c.MachineID, Session: c.SessionID, Kind: sigIdle,
			Key:    "supervisor-follow-up:" + c.SessionID + "@" + assigned.UTC().Format(time.RFC3339Nano),
			Detail: c.LastText, At: since.Add(supervisorFollowUpAfter)}, true
	}
	return superviseSignal{}, false
}

// supervisorFollowUp is a decision backstop, not routine noise or a turn judgment.
func (g superviseSignal) supervisorFollowUp() bool {
	return g.Kind == sigIdle && strings.HasPrefix(g.Key, "supervisor-follow-up:")
}
