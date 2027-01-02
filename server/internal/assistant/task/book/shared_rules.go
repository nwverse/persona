package book

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/threadguard"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// othersTask refuses an open todo t of agent c that is not conversation self's to supervise: the user's own todo, or
func OthersTask(c proto.Session, t Todo, self string) error {
	switch {
	case t.Origin == "":
		return fmt.Errorf("%s is on the user's own todo %q (%s): it stays theirs", agentLabel(c), t.Title, t.ID)
	case t.Origin != self && (t.Supervision == nil || t.Supervision.Supervisor != self):
		return fmt.Errorf("%s works for task %q (%s) of another conversation: it stays that conversation's", agentLabel(c), t.Title, t.ID)
	}
	return nil
}

func stoppedAgent(c proto.Session) bool { return outboundonce.StoppedAgent(c) }

type highlightsTodoInfo struct {
	title       string
	urgent      bool
	directionID string
}

// criterionView uses dated provider facts without rewriting the checked revision or its author.
func CriterionView(t Todo, c db.TodoCriterion) db.TodoCriterion {
	proofAt := c.EvidenceAt
	if proofAt == nil {
		proofAt = c.At
	}
	c.Artifacts = ArtifactViews(t, c.Artifacts, proofAt)
	if c.State == "met" && slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale }) {
		c.State = "pending"
	}
	return c
}

// artifactViews shares dated provider observations across formal criteria and task goals.
func ArtifactViews(t Todo, artifacts []assistantwire.CriterionArtifact, proofAt *time.Time) []assistantwire.CriterionArtifact {
	artifacts = slices.Clone(artifacts)
	facts := slices.Clone(t.OtherPRs)
	if t.PRStatus != nil {
		facts = append(facts, *t.PRStatus)
	}
	for i := range artifacts {
		a := &artifacts[i]
		// Expiry requires a pinned revision and provider evidence, never an old claim flag.
		a.Stale = false
		// An unverified-version PR artifact has no pinned checked commit and must never be
		// projected as merged or verified proof from later provider observations.
		if a.Kind == assistantwire.CriterionArtifactKindPr && a.VersionUnverified {
			a.ObservedState = assistantwire.CriterionObservedStateUnknown
			continue
		}

		for _, observation := range t.CriterionObservations {
			if observation.Kind != a.Kind || triageNormalizePRURL(observation.URL) != triageNormalizePRURL(a.URL) || a.Kind == assistantwire.CriterionArtifactKindDeploy && observation.HeadOid != a.HeadOid {
				continue
			}
			observedAt, _ := time.Parse(time.RFC3339Nano, observation.ObservedAt)
			// An Inbox event older than this criterion's own recheck is history, not a new version change.
			if proofAt != nil && observedAt.Before(*proofAt) {
				continue
			}
			prior, _ := time.Parse(time.RFC3339Nano, a.ObservedAt)
			if observedAt.Before(prior) {
				continue
			}
			a.CurrentHeadOid, a.CurrentBuild, a.ObservedAt, a.ObservedState, a.VersionChangedAt = observation.CurrentHeadOid, observation.CurrentBuild, observation.ObservedAt, observation.ObservedState, observation.VersionChangedAt
			changedAt, _ := time.Parse(time.RFC3339Nano, observation.VersionChangedAt)
			a.Stale = a.Kind == assistantwire.CriterionArtifactKindPr && a.ObservedState != "merged" && a.HeadOid != "" && (a.CurrentHeadOid != "" && a.HeadOid != a.CurrentHeadOid || proofAt != nil && changedAt.After(*proofAt))
		}
		if a.Kind == assistantwire.CriterionArtifactKindDeploy {
			// A build identity is not proof that a checked change was removed.
			a.Stale = a.HeadOid != "" && a.ObservedState == "not_in"
		}
		if a.Kind != assistantwire.CriterionArtifactKindPr {
			continue
		}
		for _, f := range facts {
			if triageNormalizePRURL(f.URL) != triageNormalizePRURL(a.URL) {
				continue
			}
			prior, _ := time.Parse(time.RFC3339Nano, a.ObservedAt)
			if f.CheckedAt.Before(prior) {
				continue
			}
			if a.ObservedState == "merged" && f.State != "merged" {
				continue
			}
			a.CurrentHeadOid, a.ObservedAt = f.HeadOID, f.CheckedAt.UTC().Format(time.RFC3339Nano)
			a.ObservedState = "review"
			if f.State == "merged" || f.State == "closed" {
				a.ObservedState = assistantwire.CriterionObservedState(f.State)
			} else if f.Conflicts {
				a.ObservedState = "conflicts"
			}
			if f.State != "merged" && a.HeadOid != "" && f.HeadOID != "" && a.HeadOid != f.HeadOID {
				a.Stale = true
			}
		}
		// A forge-confirmed merge is terminal; later head observations cannot revoke it.
		if a.Kind == assistantwire.CriterionArtifactKindPr && a.ObservedState == "merged" {
			a.Stale = false
		}
	}
	return artifacts
}

var (
	// decisionRecheckAfter: a decision that waited this long goes back to its supervisor once before it can be shown again.
	decisionRecheckAfter = 24 * time.Hour
)

// TaskFollowers are the sessions placement rule 1 gives to their task: the active Agents of the open supervised tasks,
// by canonical computer and session. The write, the single-direction read and the tree ask follows, so the three
// never disagree on which Agents follow a task.
type TaskFollowers map[[2]string]bool

// resolvingAliases calls read, which takes the book's lock itself, until it knows the canonical id of every machine it
// meets. They are resolved between the calls, never under the lock: that can read the store. What it returns was read
// in one lock section.
func resolvingAliases(canonical func(string) string, read func(aliases map[string]string) ([]Todo, []string)) []Todo {
	aliases := map[string]string{}
	for {
		rows, unresolved := read(aliases)
		if len(unresolved) == 0 {
			return rows
		}
		for _, machine := range unresolved {
			aliases[machine] = canonical(machine)
		}
	}
}

func applyRuntime(st stages.TodoStage, t *Todo) {
	t.Phase, t.WaitState, t.RuntimeAt = st.Phase, st.WaitState, st.RuntimeAt
	t.RuntimeObservedWait, t.RuntimeBlock = st.ObservedWait, st.BlockedReport
	t.MergeTrain = st.MergeTrain
}

func rolePipelineSummaryHoldsSession(p *assistantwire.RolePipelineSummary, machine string, ids []string, same func(string, string) bool) bool {
	if p == nil || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	if h := p.Handler; h != nil && h.Kind == assistantwire.RolePipelineHandlerKindStageAgent &&
		same(string(h.MachineID), machine) && slices.Contains(ids, string(h.SessionID)) {
		return true
	}
	return false
}

// agentLink is one Agent's link, with the to-do it is of and where that is filed.
type todoAgentLink struct {
	TodoAgent
	Todo, Direction string
	DirectionStored bool
}

// todoParties are the conversations a to-do names: the one that opened it and the one that Supervises it ("" none).
type todoParties struct {
	todo, origin, supervisor string
	open, cancelled          bool
}

// copyTodos copies the rows keep picks, so a row that is not asked for costs nothing. keep is a rule of the row alone.
func copyTodos(rows map[string]*Todo, keep func(*Todo) bool) []Todo {
	var out []Todo
	for _, t := range rows {
		if t != nil && keep(t) {
			out = append(out, copyTodoLocked(t))
		}
	}
	return out
}

func followsClubRun(t *Todo) bool {
	return t != nil && t.DoneAt == nil && t.ExternalRun != nil && t.ExternalRun.Source == clubAgentRunSource
}

type stalledTask struct {
	id, title, state string // state is the ledger's: parked, needs_user or pending_review
	since            time.Time
}

type efficiencySample struct {
	todoID  string
	sample  selfcheck.TodoSample
	readPRs bool // it finished or was reviewed within the window, so its repositories count
}

func efficiencySampleOf(t *Todo, since, until time.Time) efficiencySample {
	probe := t.IsProbe()
	sample := selfcheck.NewTodoSample(probe)
	readPRs := false
	if t.DoneAt != nil && !t.DoneAt.IsZero() && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "" {
		sample = sample.WithCompleted(*t.DoneAt)
		readPRs = !probe && !t.DoneAt.Before(since) && t.DoneAt.Before(until)
	}
	if t.Supervision != nil && t.Supervision.AutoReview != nil {
		ar := t.Supervision.AutoReview
		at := ar.StartedAt
		if ar.EndedAt != nil && !ar.EndedAt.IsZero() {
			at = *ar.EndedAt
		}
		rProbe := probeDir(ar.Cwd) || probeDir(ar.RepoRoot)
		rState := assistantwire.AutoReviewRunState(ar.State)
		sample = sample.WithAutoReview(at, rProbe, rState, ar.Outcome, ar.Blocking)
		if !readPRs && !probe && !rProbe && !at.IsZero() && !at.Before(since) && at.Before(until) && selfcheck.IsValidTerminalReview(rState, ar.Outcome, ar.Blocking) {
			readPRs = true
		}
	}
	if readPRs {
		urls := make([]string, 0, 2+len(t.PRs)+len(t.OtherPRs))
		urls = append(urls, t.PRURL)
		urls = append(urls, t.PRs...)
		if t.PRStatus != nil {
			urls = append(urls, t.PRStatus.URL)
		}
		for _, p := range t.OtherPRs {
			urls = append(urls, p.URL)
		}
		for _, a := range t.RegisteredDeliverables() {
			urls = append(urls, a.URL)
		}
		texts := []string{t.Notes, t.DoneReason}
		if t.Check != nil {
			texts = append(texts, t.Check.Reason)
		}
		if t.Supervision != nil && t.Supervision.Progress != nil {
			p := t.Supervision.Progress
			texts = append(texts, p.Text, p.Detail)
			texts = append(texts, p.Evidence...)
		}
		sample = sample.WithURLs(urls...).WithTexts(texts...)
	}
	return efficiencySample{todoID: t.ID, sample: sample, readPRs: readPRs}
}

// briefingHolds reads which decisions are held for a briefing, and answers by to-do id from what it read. It is asked
// before mu is taken, never under it (#39237), and only when a cached answer is out of date.
type briefingHolds func() func(todo string) (held bool, until time.Time)

// pieceEdit is a change to a to-do's place in a request or to what it waits for; nil leaves that part as it is.
type pieceEdit struct {
	PartOf *string
	After  *[]string
}

func todoWorkIdentityKeys(t *Todo) []string {
	return projection.WorkIdentityKeys(projection.Facts{Title: t.Title, PRURL: t.PRURL})
}

func todoRelatedKeys(t *Todo) []string {
	return projection.RelatedKeys(projection.Facts{Title: t.Title, PlanID: t.PlanID, PRURL: t.PRURL})
}

// todoEvidence is what of one to-do todosHidden decides by, copied under the to-dos' lock.
type todoEvidence struct {
	conversations []string    // its origin and its supervisor
	links         []TodoAgent // every run it ever had: released, dismissed and done included
	open          bool        // its view reads its active runs (todoFactsOf): it is open, or its start failed
}

func evidenceOf(t *Todo) *todoEvidence {
	e := &todoEvidence{conversations: []string{t.Origin}, links: CopyAgents(t.Agents), open: t.DoneAt == nil || t.StartError != ""}
	if t.Supervision != nil {
		e.conversations = append(e.conversations, t.Supervision.Supervisor)
	}
	if t.Brief != nil {
		e.conversations = append(e.conversations, briefs.ConversationsOf(t.Brief.BriefRecord, t.Brief.Log)...)
		e.conversations = append(e.conversations, t.Brief.HistoryConversations()...)
	}
	return e
}

func mergeEvidence(dst *todoEvidence, t *Todo) {
	if dst == nil || t == nil {
		return
	}
	src := evidenceOf(t)
	dst.conversations = append(dst.conversations, src.conversations...)
	dst.links = append(dst.links, src.links...)
	dst.open = dst.open || src.open
}

// pendingAutoLink is a link queued for the database.
type pendingAutoLink struct {
	todoID     string
	machineID  string
	sessionID  string
	title      string
	cwd        string
	agent      string
	startError string
	source     string
	via        string
	linkedAt   time.Time
	run        *db.TodoRun
	released   []string // the done todos it took part in, whose links it released
}

// botmuxChatStale: a machine whose last list is older votes no more in its chats (live agents list every 10 s at least).
const botmuxChatStale = 10 * time.Minute

func sameThread(a, b TodoThread) bool { return threadguard.SameThread(a, b) }

// SupervisorOf is the conversation that follows to-do t up ("" none).
func SupervisorOf(t Todo) string {
	if t.Supervision == nil {
		return ""
	}
	return t.Supervision.Supervisor
}

func triageNormalizePRURL(raw string) string { return taskapp.NormalizePRURL(raw) }

var (
	spaceKey = db.TodoSpaceKey
)

func copyTodoLocked(t *Todo) Todo { return CopyTodo(t) }

// projectBookRows snapshots selected rows after one unlocked history read.
// Both the selection and projection run under the book read lock.
func projectBookRows[R any](ctx context.Context, b *Book, ids map[string]bool, keep func(*Todo) bool, project func(Todo) R, tx ...records.TodoReader) ([]R, error) {
	defer b.window.Pin()()
	var extra map[string]*Todo
	if len(tx) == 0 {
		var err error
		extra, err = b.window.Missing(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	endLock := telemetry.ListLock(ctx, "", "todo_book")
	b.mu.RLock()
	endLock()
	defer b.mu.RUnlock()
	history := b.history
	batch, err := history.BatchLocked(ctx, &b.mu, ids, func(id string) bool {
		return b.rows[id] != nil && (keep == nil || keep(b.rows[id]))
	}, tx...)
	if err != nil {
		return nil, err
	}
	headerOnly := records.HeaderOnly(ctx)
	return records.SelectMergedLocked(b.rows, extra, ids, keep, func(t *Todo) (R, bool) {
		if headerOnly && (history.Cold(t.ID) || t.Historical != nil) {
			return project(CopyHeader(t, history.Cold(t.ID))), true
		}
		row := *t
		if !history.Detail(t.ID, batch, &row.Notes, &row.Supervision) {
			var zero R
			return zero, false
		}
		out := copyTodoLocked(&row)
		if row.Supervision != t.Supervision && t.Supervision != nil {
			out.Supervision.Progress = t.Supervision.Progress.View()
		}
		return project(out), true
	}), nil
}
