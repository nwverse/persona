package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// trayTodoRows projects the list rows onto the fields the tray reads. The tray used to decode its input from the
// complete list JSON, which made every whole-list read encode notes, the full supervision ledger and every other
// client field only to throw them away. Keep the returned rows immutable: the counts book shares them with the live
// tray rounds until a newer list read replaces the slice.
func trayTodoRows(list []listedTodo) []assistantwire.TrayTodo {
	if list == nil {
		return nil
	}
	out := make([]assistantwire.TrayTodo, len(list))
	for i := range list {
		out[i] = trayTodoOf(&list[i])
	}
	return out
}

func trayTodoOf(row *listedTodo) assistantwire.TrayTodo {
	return assistantwire.TrayTodo{
		ID:                   wireids.TodoID(row.ID),
		Title:                row.Title,
		Kind:                 assistantwire.TrayTodoKind(row.Kind),
		ItemType:             assistantwire.TrayItemType(row.ItemType),
		Audience:             row.Audience,
		Origin:               row.Origin,
		PlanID:               assistantwire.TrayPlanID(row.PlanID),
		PartOf:               wireids.TodoID(row.PartOf),
		After:                append([]string(nil), row.After...),
		PrerequisiteBlockers: append([]string(nil), row.PrerequisiteBlockers...),
		CreatedAt:            row.CreatedAt,
		UpdatedAt:            row.UpdatedAt,
		DoneAt:               trayTime(row.DoneAt),
		DoneBy:               row.DoneBy,
		CancelledAt:          trayTime(row.CancelledAt),
		ReopenedAt:           trayTime(row.ReopenedAt),
		SeenAt:               trayTime(row.SeenAt),
		RestoredAt:           trayTime(row.RestoredAt),
		SomedayUntil:         trayTime(row.SomedayUntil),
		DueAt:                trayTime(row.DueAt),
		DueDate:              row.DueDate,
		StartError:           assistantwire.TrayStartError(row.StartError),
		Quiet:                row.Quiet,
		Agents:               trayAgents(row.Agents),
		Supervision:          traySupervision(row.Supervision),
		Ask:                  trayAsk(row.Ask),
		DecisionReview:       trayDecisionReview(row.DecisionReview),
		DecisionLater:        row.DecisionLater,
		Delivery:             trayDelivery(row.Delivery),
		ResultReport:         trayResultReport(row.ResultReport),
		Wait:                 row.Wait,
		PrimaryWait:          row.PrimaryWait,
		Check:                trayCheck(row.Check),
		RepoGate:             row.RepoGate,
		PRURL:                row.PRURL,
		PRStatus:             trayPR(row.PRStatus),
		OtherPRs:             trayPRs(row.OtherPRs),
		ActiveBlockers:       append([]assistantwire.TodoActiveBlocker(nil), row.ActiveBlockers...),
		Brief:                trayBrief(row.Brief),
		Responsible:          trayResponsible(row.Responsible),
		ChildSummary:         trayChildSummary(row.ChildSummary),
		View:                 row.View,
	}
}

func trayTime(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

func trayAgents(agents []TodoAgent) []assistantwire.TrayAgent {
	if agents == nil {
		return nil
	}
	out := make([]assistantwire.TrayAgent, len(agents))
	for i, agent := range agents {
		out[i] = assistantwire.TrayAgent{
			MachineID:   wireids.MachineID(agent.MachineID),
			SessionID:   wireids.SessionID(agent.SessionID),
			ReleasedAt:  trayTime(agent.ReleasedAt),
			DismissedAt: trayTime(agent.DismissedAt),
			StartError:  assistantwire.TrayStartError(agent.StartError),
		}
	}
	return out
}

func traySupervision(v *Supervision) *assistantwire.TraySupervision {
	if v == nil {
		return nil
	}
	out := &assistantwire.TraySupervision{
		Supervisor: v.Supervisor,
		State:      assistantwire.TrayReviewState(v.State),
		UpdatedAt:  v.UpdatedAt,
		Reviews:    make([]assistantwire.TrayReview, len(v.Reviews)),
	}
	if v.Reviews == nil {
		out.Reviews = nil
	}
	for i, review := range v.Reviews {
		out.Reviews[i] = assistantwire.TrayReview{At: review.At, Verdict: review.Verdict}
	}
	if parked := v.Parked; parked != nil && parked.Evidence != nil {
		out.Parked = &assistantwire.TrayParked{Evidence: &assistantwire.TrayParkEvidence{
			Kind:          assistantwire.TrayParkEvidenceKind(parked.Evidence.Kind),
			InteractionID: wireids.InteractionID(parked.Evidence.InteractionID),
		}}
	}
	if v.Progress != nil {
		out.Progress = &assistantwire.TrayProgress{At: v.Progress.At}
	}
	return out
}

func trayAsk(ask *todoAsk) *assistantwire.TrayAsk {
	if ask == nil {
		return nil
	}
	return &assistantwire.TrayAsk{
		Verdict:   ask.Verdict,
		AskedAt:   ask.AskedAt,
		Outcome:   ask.Outcome,
		Questions: append([]proto.Question(nil), ask.Questions...),
	}
}

func trayDecisionReview(review *decisionReview) *assistantwire.TrayDecisionReview {
	if review == nil {
		return nil
	}
	return &assistantwire.TrayDecisionReview{DismissalID: assistantwire.TrayDismissalID(review.DismissalID), ReviewAt: review.ReviewAt}
}

func trayDelivery(delivery *TodoDelivery) *assistantwire.TrayDelivery {
	if delivery == nil {
		return nil
	}
	return &assistantwire.TrayDelivery{State: assistantwire.TrayDeliveryState(delivery.State), Unblock: delivery.Unblock, At: delivery.At}
}

func trayResultReport(report *taskResultReport) *assistantwire.TrayResultReport {
	if report == nil {
		return nil
	}
	return &assistantwire.TrayResultReport{State: assistantwire.TrayReportState(report.State)}
}

func trayCheck(check *TodoCheck) *assistantwire.TrayCheck {
	if check == nil {
		return nil
	}
	return &assistantwire.TrayCheck{Verdict: check.Verdict}
}

func trayPR(pr *TodoPRStatus) *assistantwire.TrayPR {
	if pr == nil {
		return nil
	}
	return &assistantwire.TrayPR{URL: pr.URL, State: assistantwire.TrayPRState(pr.State), Draft: pr.Draft, CheckedAt: pr.CheckedAt}
}

func trayPRs(prs []TodoPRStatus) []assistantwire.TrayPR {
	if prs == nil {
		return nil
	}
	out := make([]assistantwire.TrayPR, len(prs))
	for i := range prs {
		out[i] = *trayPR(&prs[i])
	}
	return out
}

func trayBrief(brief *TaskBrief) *assistantwire.TrayBrief {
	if brief == nil {
		return nil
	}
	return &assistantwire.TrayBrief{Goal: brief.Goal}
}

func trayResponsible(responsible *TodoResponsible) *assistantwire.TrayResponsible {
	if responsible == nil {
		return nil
	}
	return &assistantwire.TrayResponsible{
		Kind: assistantwire.TrayResponsibleKind(responsible.Kind),
		Name: responsible.Name,
	}
}

func trayChildSummary(summary *assistantwire.TodoChildSummary) *assistantwire.TrayChildSummary {
	if summary == nil {
		return nil
	}
	return &assistantwire.TrayChildSummary{Working: summary.Working}
}
