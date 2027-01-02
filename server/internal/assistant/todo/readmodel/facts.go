package readmodel

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RunInputs are the sessions a read asked the computers for, by computer and session, the computers that did not
// answer, and the sessions' pending cards.
type RunInputs = runInputs

type runInputs struct {
	Sessions map[[2]string]proto.Session
	Failed   map[string]bool
	Cards    map[[2]string][]proto.Interaction
}

// RuntimeFact is what the running assistant knows of one row. The zero RuntimeFact knows nothing.
type RuntimeFact = runtimeFact

type runtimeFact struct {
	Agents                 []todobook.TodoAgent // the row's runs, titled as their conversations are now
	StartInFlight          bool
	OutsideDecisionPending bool               // something outside waits for the owner's answer on it
	ParkedCard             *proto.Interaction // the pending card its parked wait links to
}

// factsOf are the rows of list as the projection reads them, with their active runs' sessions and those runs' pending
// cards, which say what a run that asks is asking, and their role pipelines. superseded, when not nil, are the failed
// starts a related to-do covers.
func (r *Reader) factsOf(ctx context.Context, list []ListedTodo, req *Request, now time.Time, superseded map[string][2]string) ([]projection.Facts, error) {
	var runs RunInputs
	if !req.WithoutRuns {
		runs = r.runsOf(ctx, list)
	}
	if err := ctx.Err(); err != nil {
		todolist.RejectInput(ctx)
		return nil, err
	}
	facts := r.factsWithRuns(ctx, list, req.Zone, runs)
	if err := r.host.Pipelines(ctx, list, facts, runs, superseded, now); err != nil {
		todolist.RejectInput(ctx)
		return nil, err
	}
	return facts, nil
}

// RunFacts are the rows as the projection reads them, with their active runs' sessions, for a read that shows those
// runs without working the view out.
func (r *Reader) RunFacts(ctx context.Context, list []ListedTodo, zone *time.Location) []projection.Facts {
	return r.factsWithRuns(ctx, list, zone, r.runsOf(ctx, list))
}

// activeRuns visits the runs of row t its view reads: a released one only while a parked wait links to it.
func activeRuns(t *listedTodo, visit func(todobook.TodoAgent)) {
	linked := todobook.HasParkInteractionLink(t.Supervision)
	for _, a := range t.Agents {
		if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
			continue
		}
		visit(a)
	}
}

func (r *Reader) runsOf(ctx context.Context, list []ListedTodo) RunInputs {
	want := map[string]map[string]bool{}
	for i := range list {
		if !list[i].open() {
			continue
		}
		activeRuns(&list[i], func(a todobook.TodoAgent) {
			if want[a.MachineID] == nil {
				want[a.MachineID] = map[string]bool{}
			}
			want[a.MachineID][a.SessionID] = true
		})
	}
	runs := r.host.RunInputs(ctx, want)
	if len(want) != 0 {
		todolist.ObserveRunInputs(ctx, runs.Sessions, runs.Failed, runs.Cards, func(ctx context.Context) RunInputs { return r.host.RunInputs(ctx, want) }, func(runs RunInputs) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
			return runs.Sessions, runs.Failed, runs.Cards
		})
	}
	return runs
}

func (r *Reader) factsWithRuns(ctx context.Context, list []ListedTodo, zone *time.Location, runs RunInputs) []projection.Facts {
	facts := make([]projection.Facts, len(list))
	runtime := r.host.RuntimeFacts(ctx, list)
	dismissed := todolist.LookupDismissedAgents(list, func(t ListedTodo) string { return t.ID }, func(t ListedTodo) bool { return t.HasDismissedAgents }, func(t ListedTodo) bool { return t.DoneAt == nil && len(t.Agents) == 0 }, func(id string) bool {
		t, ok := r.book.Resident(id)
		return ok && slices.ContainsFunc(t.Agents, func(a todobook.TodoAgent) bool { return a.DismissedAt != nil })
	})
	for i := range list {
		t, now, f := &list[i], &runtime[i], &facts[i]
		t.Agents = now.Agents
		*f = Facts(*t, runs.Sessions, zone)
		f.StartInFlight, f.HasDismissedAgents, f.OutsideDecisionPending = now.StartInFlight, dismissed[i], now.OutsideDecisionPending
		if !t.open() {
			continue
		}
		activeRuns(t, func(a todobook.TodoAgent) {
			// A computer that did not answer lists nothing: its runs read as offline, and the to-do gets no Inactive
			// mark.
			f.Unreached = f.Unreached || runs.Failed[a.MachineID]
			f.Interactions = append(f.Interactions, runs.Cards[[2]string{a.MachineID, a.SessionID}]...)
		})
		if ix := now.ParkedCard; ix != nil && !slices.ContainsFunc(f.Interactions, func(at proto.Interaction) bool { return at.ID == ix.ID }) {
			f.Interactions = append(f.Interactions, *ix)
		}
	}
	return facts
}

// Agents are a to-do's runs as the projection reads them.
func Agents(agents []todobook.TodoAgent) []projection.Agent {
	return projection.MapAgents(agents, func(a todobook.TodoAgent) projection.Agent {
		return projection.Agent{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: &a.LinkedAt, ReleasedAt: a.ReleasedAt, Title: a.Title, StartError: a.StartError, DismissedAt: a.DismissedAt}
	})
}

// Facts is row t as the projection reads it: the fields a decoder of the row's JSON would fill (the test
// TestFactsMatchTheList holds the two together), the sessions of its active runs, and the owner's zone.
func Facts(t ListedTodo, sessions map[[2]string]proto.Session, loc *time.Location) projection.Facts {
	linked := todobook.HasParkInteractionLink(t.Supervision)
	f := projection.Facts{ID: t.ID, Title: t.Title, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Origin: t.Origin, DirectionID: t.DirectionID, EffectiveDirectionID: t.EffectiveDirectionID, EffectiveDirectionName: t.EffectiveDirectionName, PlanID: t.PlanID, StartError: t.StartError, DoneBy: t.DoneBy, ReopenedAt: t.ReopenedAt,
		CancelledAt: t.CancelledAt, CancelledReason: t.CancelledReason, DirectCancel: t.DirectCancel, HasDismissedAgents: t.HasDismissedAgents, Quiet: t.Quiet, PRURL: t.PRURL, WaitingKind: t.WaitingKind,
		Phase: t.Phase, WaitState: t.WaitState, RuntimeAt: t.RuntimeAt, ObservedDeploymentWait: t.ObservedDeploymentWait(),
		DueAt: t.DueAt, DueDate: t.DueDate, Priority: t.Priority, OwnerRequested: t.OwnerRequested, OwnerPriorityOverride: t.OwnerPriorityOverride, Project: t.Project, Kind: t.Kind, SeenAt: t.SeenAt,
		PartOf: t.PartOf, After: slices.Clone(t.After), InboxItem: t.InboxItem, SplitFrom: t.SplitFrom, MergedInto: t.MergedInto, ExternalRun: freshness.CloneExternalRun(t.ExternalRun), StateRevision: t.StateRevision, Loc: loc, WaitingOn: t.WaitingOn, LifecycleState: t.LifecycleState, Freshness: t.Freshness, ExpiresAt: t.ExpiresAt, AskTodo: askround.IsAskTodo(t.ID)}
	f.RepoGate = gates.RepoGateWait(t.RepoGate)
	if o := t.Orphaned; o != nil {
		f.OrphanReason, f.OrphanSince = o.Reason(), o.Since()
	}
	if t.StartWaiting {
		f.StartWait = t.startWait
	} else if t.startWait != nil {
		f.StartQueuedAt = t.startWait.Since
	}
	f.ActiveBlockers = t.ActiveBlockers
	f.BlockerWaits = t.readinessWaits
	f.BlockerReadFailed = t.BlockerReadFailed
	if f.BlockerWaits == nil {
		for _, b := range t.ActiveBlockers {
			f.BlockerWaits = append(f.BlockerWaits, projection.BlockerWait(b))
		}
	}
	f.RestoredAt, f.SomedayUntil = t.RestoredAt, t.SomedayUntil // the owner's marks on the hub (todo_marks.go)
	f.Agents = Agents(t.Agents)
	f.WithSessions(linked, func(m, id string) (proto.Session, bool) { c, ok := sessions[[2]string{m, id}]; return c, ok })
	if v := t.Supervision; v != nil {
		f.Supervision = &projection.Supervision{State: v.State, Supervisor: v.Supervisor, PendingSince: v.PendingSince,
			FollowedUpAt: v.FollowedUpAt, UpdatedAt: v.UpdatedAt}
		if p := v.Parked; p != nil {
			parked := &projection.Parked{WatchStopped: p.WatchStopped, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn}
			if receipt := v.Parking(); receipt != nil && receipt.Handoff == nil && !receipt.DueAt.IsZero() && receipt.DueResends >= parkwatch.MaxDueResends {
				parked.FollowUpAt = parkwatch.LaterTime(receipt.DueAt, receipt.Until).Add(parkwatch.DueResendAfter)
			}

			if p.Evidence != nil {
				ev := &projection.ParkEvidence{Kind: p.Evidence.Kind, Target: p.Evidence.Target, URL: p.Evidence.URL, Wake: p.Evidence.Wake, InteractionID: p.Evidence.InteractionID}
				if watch := p.Evidence.Watch; watch != nil {
					projected := &assistantwire.TodoWaitWatch{Machine: watch.Machine, Command: watch.Command, IntervalS: watch.Interval, TimeoutS: watch.Timeout, Trigger: assistantwire.TodoWaitWatchTrigger(watch.Trigger), ExitCode: watch.ExitCode, Match: watch.Match, Risk: assistantwire.TodoWaitWatchRisk(watch.Risk), MaxWaitS: watch.MaxWaitS, StallAfterS: watch.StallAfterS}
					if o := p.WatchObservation; o != nil {
						parked.WatchObservation = &assistantwire.TodoWaitWatchObservation{CheckedAt: o.CheckedAt.UTC(),
							Failure: o.Failure, Failures: o.Failures, Hit: o.Hit,
							Result: &assistantwire.TodoWaitWatchResult{ExitCode: o.Result.ExitCode,
								OutputHash: o.Result.OutputHash, Summary: o.Result.Summary, Matched: o.Result.Matched}}
					}
					ev.Watch = projected
				}
				if c := p.Evidence.Contact; c != nil {
					ev.Contact = &assistantwire.TodoWaitContact{Channel: c.Channel, URL: c.URL, Sender: c.Sender, SentAt: c.SentAt, Request: c.Request}
				}
				parked.Evidence = ev
			}
			if h := p.Handoff; h != nil {
				parked.Handoff = &assistantwire.TodoHandoffRef{TodoID: wireids.TodoID(h.TodoID), Title: h.Title, Check: h.Check}
			}
			f.Supervision.Parked = parked
		}
		if v.Reviews != nil {
			f.Supervision.Reviews = make([]projection.Review, len(v.Reviews))
		}
		for i, r := range v.Reviews {
			f.Supervision.Reviews[i] = projection.Review{At: r.At, Verdict: r.Verdict, By: r.By, Note: r.Note, Reason: r.Reason,
				Recommend: r.Recommend}
		}
		if v.Progress != nil {
			f.Supervision.Progress = &projection.Progress{Kind: v.Progress.Kind, At: v.Progress.At}
		}
	}
	f.Check = t.Check
	if p := t.PRStatus; p != nil {
		f.PRStatus = &projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt}
	}
	for _, p := range t.OtherPRs {
		f.OtherPRs = append(f.OtherPRs, projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt})
	}
	if d := t.Delivery; d != nil {
		f.Delivery = &projection.Delivery{State: d.State, At: d.At, Owner: d.WaitsForOwner(), Gate: d.Gate}
	}
	if a := t.Ask; a != nil {
		f.Ask = &projection.Ask{SourceCheck: a.SourceCheck, Outcome: a.Outcome, Verdict: a.Verdict, Recommend: a.Recommend, AskedAt: a.AskedAt,
			Risk: a.Risk, Question: a.Question, Link: a.Link, Links: slices.Clone(a.Links), Default: a.Default, ForBriefing: a.ForBriefing, Delivery: a.Delivery, Chosen: a.Chosen}
		if !a.Deadline.IsZero() {
			d := a.Deadline
			f.Ask.Deadline = &d
		}
		for _, o := range a.Options {
			f.Ask.Options = append(f.Ask.Options, assistantwire.OwnerAskOption{Label: o.Label, LeadsTo: o.LeadsTo, ExecutionPermission: o.ExecutionPermission})
		}
	}
	f.DecisionReview = t.DecisionReview
	if later := t.DecisionLater; later != nil {
		f.DecisionLaterUntil = later.LaterUntil
	}
	return f
}
