package secondopinionadapt

import (
	"strings"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type planTaskData struct {
	Title         string
	Prompt        string
	Context       string
	Machine       string
	Cwd           string
	Repo          string
	Launcher      string
	Model         string
	Effort        string
	Permission    string
	Readonly      bool
	Goal          string
	DoneWhen      []string
	Supervisor    string
	WritePrefixes []string
	ChangedFiles  []string
	WorkspaceHint string
	UserGoal      string
}

// PlanTaskData is the already-read plan task fields the second-opinion input needs.
type PlanTaskData = planTaskData

// PlanInput assembles the server-authoritative plan review input from the loaded plan tasks and the resolved
// direction. It does no I/O or identity lookup.
func PlanInput(planID string, tasks []PlanTaskData, directionID, directionName, directionGoal string) assistantwire.SecondOpinionPlanInput {
	in := assistantwire.SecondOpinionPlanInput{
		PlanID: assistantwire.PlanID(planID),
		Tasks:  make([]assistantwire.SecondOpinionPlanTaskInput, len(tasks)),
	}
	in.DirectionID = assistantwire.SecondOpinionDirectionID(directionID)
	in.DirectionName = directionName
	in.DirectionGoal = directionGoal
	for i, t := range tasks {
		if in.UserGoal == "" && t.UserGoal != "" {
			in.UserGoal = t.UserGoal
		}
		item := assistantwire.SecondOpinionPlanTaskInput{
			Title: t.Title, Prompt: t.Prompt, Context: t.Context, Machine: t.Machine, Cwd: t.Cwd, Repo: t.Repo,
			Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, Permission: t.Permission, Readonly: t.Readonly,
			Goal: t.Goal, DoneWhen: strings.Join(t.DoneWhen, "; "), Supervisor: t.Supervisor,
		}
		item.WritePrefixes, item.ChangedFiles = t.WritePrefixes, t.ChangedFiles
		item.WorkspaceHint = t.WorkspaceHint
		in.Tasks[i] = item
	}
	return in
}

// DecisionInput assembles the decision review input from the loaded to-do, ask and resolved direction. It does no I/O
// or identity lookup.
func DecisionInput(t todobook.Todo, ask assistantwire.TodoDecisionAsk, directionID, directionName, directionGoal string) assistantwire.SecondOpinionDecisionInput {
	in := assistantwire.SecondOpinionDecisionInput{
		TodoID: wireids.TodoID(t.ID), Title: t.Title, Notes: t.Notes,
		DirectionID:   assistantwire.SecondOpinionDirectionID(directionID),
		DirectionName: directionName, DirectionGoal: directionGoal,
	}
	in.AskedAt, in.Question, in.Headline, in.Detail = ask.AskedAt, ask.Question, ask.Headline, ask.Detail
	in.Verdict, in.Summary, in.Recommend, in.WhyOwner = ask.Verdict, ask.Summary, ask.Recommend, ask.WhyOwner
	in.CostOfWaiting, in.Risk, in.Stands, in.Background, in.FollowUpPreview = ask.CostOfWaiting, ask.Risk, ask.Stands, ask.Background, ask.FollowUpPreview
	for _, o := range ask.Options {
		in.Options = append(in.Options, assistantwire.SecondOpinionDecisionOptionInput{Label: o.Label, LeadsTo: o.LeadsTo})
	}
	if t.Supervision != nil {
		for _, r := range t.Supervision.Reviews {
			in.Reviews = append(in.Reviews, assistantwire.SecondOpinionDecisionReviewInput{
				Verdict: r.Verdict, Note: r.Note, Reason: r.Reason, At: r.At,
			})
		}
	}
	return in
}
