package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxAutomaticParks    = 3
	closeoutBackfillMost = 4
)

var (
	reportedWaitDeadline = taskapp.ReportedWaitDeadline
	reportedTimedAction  = taskapp.ReportedTimedAction
	reportedWaitIntent   = taskapp.ReportedWaitIntent
)
var closeoutPRWait = lazyre.New(`(?i)\b(review|reviews|re-review|merge|merging)\b`)

// The optional park line uses task_review's existing evidence contract, not another waiting schema.
func closeoutPark(reply string, previous *todobook.TaskReview, now time.Time, loc *time.Location) (todobook.Parked, bool) {
	c, artifacts, ok := closeout.ParseForWait(reply)
	if !ok || strings.HasSuffix(c.Waiting, "…") || closeoutDisproved(c) {
		return todobook.Parked{}, false
	}
	if (c.Unblock == stages.UnblockUser || c.Unblock == stages.UnblockAgent) && !reportedTimedAction(c.Waiting, now, loc) {
		return todobook.Parked{}, false
	}
	if c.Waiting == "" && c.Unblock == stages.UnblockOther && (c.Delivery == stages.DeliveryPR || c.Delivery == stages.DeliveryMerged || c.Delivery == stages.DeliveryOff) {
		c.Waiting = c.Missing
	}
	if c.Waiting == "" {
		return todobook.Parked{}, false
	}
	// Own unfinished work stays actionable even beside an upstream PR or a recorded receipt.
	if todobook.CloseoutOwnPRWork.MatchString(c.Waiting) ||
		containsAny(c.Waiting, []string{"等我", "待我", "由我", "我来", "自己复审", "自己评审", "自分で", "私が"}) { // i18n-ignore: literal Agent closeout inputs.
		return todobook.Parked{}, false
	}
	// i18n-ignore: literal Agent closeout inputs; an owner's decision must stay actionable.
	if containsAny(strings.ToLower(c.Waiting), []string{"owner decision", "user decision", "user approval", "用户决定", "用户批准", "用户拍板"}) {
		return todobook.Parked{}, false
	}
	var body string
	if start := strings.LastIndex(reply, "<closeout"); start >= 0 {
		var complete bool
		body, _, complete = strings.Cut(reply[start:], "</closeout>")
		if !complete {
			return todobook.Parked{}, false
		}
	}
	var input struct {
		WaitingOn string                 `json:"waiting_on"`
		Until     string                 `json:"until"`
		Evidence  *todobook.ParkEvidence `json:"evidence"`
	}
	explicit := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*"))
		key, value, found := strings.Cut(line, ":")
		if !found || key != "park" {
			continue
		}
		if explicit || json.Unmarshal([]byte(value), &input) != nil {
			return todobook.Parked{}, false
		}
		explicit = true
	}
	if explicit && (input.Evidence == nil || !strings.Contains(strings.ToLower(c.Waiting),
		strings.ToLower(strings.TrimSpace(input.Evidence.Target)))) {
		return todobook.Parked{}, false
	}
	// The evidence derived below is for a wait that passed the owner, own-work and Agent/user-unblock checks above,
	// so its next step is external (admission requires next_actor). An explicit park line and a reused receipt
	// keep their own: an Agent states it, and an older receipt without it goes back to the supervisor.
	if !explicit {
		prText := c.Waiting
		for _, a := range artifacts {
			prText += "\n" + a.Ref
		}
		prSource := closeoutPRSource(prText)
		if prSource != "" && prSource != closeoutPRSource(reply) {
			return todobook.Parked{}, false
		}
		// Reuse an inspected receipt only when this closeout explicitly names the same target and source.
		if previous != nil && previous.Evidence != nil && previous.Reply == nil && previous.Decided == "" &&
			closeoutBinds(c, artifacts, previous.Evidence) {
			input.WaitingOn, input.Evidence = previous.WaitingOn, previous.Evidence.Clone()
			if input.Evidence.Kind == "date" {
				input.Until = previous.Until.Format(time.RFC3339Nano)
			}
		} else if deployment := todobook.ReportedDeploymentWait(c.Waiting); deployment != nil {
			input.WaitingOn = todobook.ParkExternalEvent
			input.Evidence = &todobook.ParkEvidence{Kind: todobook.ParkExternalEvent, Target: c.Waiting, Wake: c.Waiting,
				NextActor: todobook.NextActorExternal, Deploy: deployment}
		} else if at, dated := reportedWaitDeadline(c.Waiting, now, loc); dated {
			input.WaitingOn, input.Until = parkDate, at.Format(time.RFC3339Nano)
			input.Evidence = &todobook.ParkEvidence{Kind: "date", Target: c.Waiting, Wake: c.Waiting, NextActor: todobook.NextActorExternal}
		} else if source := prSource; source != "" && upstreamCloseout(c.Waiting) {
			// The PR is an external object, not proof that a reviewer was contacted.
			input.WaitingOn = todobook.ParkExternalEvent
			input.Evidence = &todobook.ParkEvidence{Kind: "external_event", Target: c.Waiting, URL: source, Wake: c.Waiting,
				NextActor: todobook.NextActorExternal}
		} else if externalCloseout(c.Waiting) {
			source := strings.TrimRight(todobook.CloseoutSource.FindString(c.Waiting), ".,;)")
			if source == "" {
				for _, a := range artifacts {
					if a.Kind != "build" && a.Kind != "url" {
						continue
					}
					u, err := url.Parse(a.Ref)
					if err != nil {
						continue
					}
					name := strings.Trim(strings.TrimSuffix(u.Path, "/"), "/")
					if i := strings.LastIndex(name, "/"); i >= 0 {
						name = name[i+1:]
					}
					if len(name) >= 3 && strings.Contains(c.Waiting, name) && parkwatch.SourceURL(a.Ref) {
						if source != "" && source != a.Ref {
							return todobook.Parked{}, false
						}
						source = a.Ref
					}
				}
			}
			if source == "" || parkwatch.ReviewURL(source) {
				return todobook.Parked{}, false // review/contact evidence must not be invented from a PR link
			}
			input.WaitingOn = todobook.ParkExternalEvent
			input.Evidence = &todobook.ParkEvidence{Kind: "external_event", Target: c.Waiting, URL: source, Wake: c.Waiting,
				NextActor: todobook.NextActorExternal}
		}
		if input.Evidence != nil && input.Until == "" && input.Evidence.Kind != parkDate {
			// Synthesized closeout waits carry no until field in plain closeout text; apply the documented
			// bounded automatic-closeout fallback deadline (#9914, #21277).
			input.Until = parkDefault.String()
		}
	}
	p, err := readPark(c.Waiting, input.Until, input.WaitingOn, input.Evidence, now)
	if err != nil {
		return todobook.Parked{}, false
	}
	return p, true
}

func upstreamCloseout(waiting string) bool {
	// i18n-ignore: literal Agent upstream-wait inputs, not a sent-contact assertion.
	intent := closeoutPRWait.MatchString(waiting) || containsAny(waiting, []string{"评审", "复审", "复评", "合并", "合入", "レビュー", "マージ"})
	// i18n-ignore: require an external actor; generic pending/waiting wording is not evidence of one.
	external := containsAny(strings.ToLower(waiting), []string{"upstream", "maintainer", "reviewer", "上游", "维护者", "评审人", "评审者", "メンテナー", "レビュアー", "レビュー担当"})
	return intent && external
}

func closeoutPRSource(reply string) string {
	var source string
	for _, link := range todobook.CloseoutSource.FindAllString(reply, -1) {
		link = triageNormalizePRURL(strings.TrimRight(link, ".,;)]}`"))
		if !parkwatch.ReviewURL(link) {
			continue
		}
		if source != "" && source != link {
			return "" // Different PRs in the same reply need a supervisor to disambiguate the wait.
		}
		source = link
	}
	return source
}

// Reconcile pre-start stops even when their idle receipt was already told, and timed runtime waits without relying
// on the outcome of a stopped-turn judgment. Read each ready task once per runtime report or manager start.
func (s *Service) backfillCloseout(ctx context.Context, t todobook.Todo, lists machineSessions, now time.Time) (todobook.Todo, bool) {
	if t.Supervision == nil || t.DoneAt != nil {
		return t, false
	}
	st := t.Supervision.StateOf(t)
	if st != "" && st != todobook.ReviewRework {
		return t, false
	}
	waiting := t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil
	externalWithoutURL := waiting && t.WaitState.WaitingOn == assistantwire.WaitExternal &&
		!waitsForSupervisor(t, t.WaitState) && todobook.RuntimeWaitSource(t, t.WaitState) == ""
	if externalWithoutURL && taskReportedDoneProgress(t) && todobook.RuntimeDeploymentWait(t.WaitState) == nil {
		return t, false
	}
	timedRuntimeWait := externalWithoutURL || waiting && t.WaitState.WaitingOn == assistantwire.WaitDate
	agents := s.taskAgentsIn(ctx, t, lists)
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && lists[a.MachineID].err != nil {
			return t, false
		}
	}
	agents = todobook.CurrentTaskAgents(agents, todobook.SupersededAgents(t, agents))
	if current, changed := s.backfillStoppedWait(ctx, t, agents, now); changed {
		return current, true
	}
	if len(agents) != 1 || agents[0].Status != proto.StatusDone || !timedRuntimeWait && agents[0].UpdatedAt.After(s.born) {
		return t, false
	}
	b := &s.supervise
	b.mu.Lock()
	scanned := b.closeoutScanned[t.ID]
	for _, g := range b.pending {
		if g.Todo != t.ID {
			continue
		}
		switch g.Kind {
		case supervisequeue.SigIdle, supervisequeue.SigStalled, supervisequeue.SigOrphaned, supervisequeue.SigAllStopped, supervisequeue.SigStuck, supervisequeue.SigStuckEscalated:
		default:
			if timedRuntimeWait && g.Kind == supervisequeue.SigReport {
				continue
			}
			b.mu.Unlock()
			return t, false
		}
	}
	b.mu.Unlock()
	if scanned {
		return t, false
	}
	agents, wake, ok := s.mechanicalAgents(ctx, t, agents, now)
	if !ok || !wake.IsZero() || len(agents) != 1 || !timedRuntimeWait && agents[0].UpdatedAt.After(s.born) {
		return t, false
	}
	b.mu.Lock()
	if b.closeoutScanned[t.ID] {
		b.mu.Unlock()
		return t, false
	}
	if b.closeoutScanned == nil {
		b.closeoutScanned = map[string]bool{}
	}
	b.closeoutScanned[t.ID] = true
	b.mu.Unlock()
	// Reuse this sweep's reachable inventory; admission still rechecks current-turn identity before the write CAS.
	if s.parkCloseout(ctx, t, agents[0], now) {
		if e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID); ok && e.Machine == agents[0].MachineID &&
			e.Session == agents[0].SessionID && e.Rev == agents[0].Rev && e.Signal != nil && e.Signal.Kind == supervisequeue.SigIdle {
			s.tasks.turns.SettleReceipts(ctx, turnReceipts([]supervisequeue.Signal{{Todo: t.ID, Kind: supervisequeue.SigIdle, Key: e.Signal.Key}}), turns.Batch{})
		}
		b.mu.Lock()
		for key, g := range b.pending {
			if g.Todo == t.ID {
				switch g.Kind {
				case supervisequeue.SigIdle, supervisequeue.SigStalled, supervisequeue.SigOrphaned, supervisequeue.SigAllStopped, supervisequeue.SigStuck, supervisequeue.SigStuckEscalated:
					delete(b.pending, key)
				}
			}
		}
		b.mu.Unlock()
	}
	if current, ok := s.book().Now(t.ID); ok {
		return current, true
	}
	return t, true
}

// Missing transcript/facts and failed writes do not consume the one startup inspection.
func (s *Service) retryCloseoutBackfill(id string) {
	s.supervise.mu.Lock()
	delete(s.supervise.closeoutScanned, id)
	s.supervise.mu.Unlock()
}

func externalCloseout(waiting string) bool {
	text := strings.ToLower(waiting)
	// i18n-ignore: these are literal Agent closeout inputs, not user-facing strings.
	if containsAny(text, []string{"approval", "permission", "reply", "review", "owner", "批准", "拍板", "回复", "复审", "返事", "承認"}) {
		return false
	}
	// i18n-ignore: literal Agent closeout inputs.
	return containsAny(text, []string{"deploy", "release", "event", "check run", "部署", "发布", "事件", "デプロイ", "リリース"})
}

func closeoutBinds(c proto.Closeout, artifacts []proto.WorkArtifact, e *todobook.ParkEvidence) bool {
	source := e.URL
	if e.Contact != nil && source == "" {
		source = e.Contact.URL
	}
	bound := source != "" && (strings.Contains(c.Waiting, source) || slices.ContainsFunc(artifacts, func(a proto.WorkArtifact) bool {
		return a.Ref == source
	}))
	if !bound {
		return false
	}
	text := strings.ToLower(c.Waiting)
	if strings.Contains(text, strings.ToLower(e.Target)) {
		return true
	}
	switch e.Kind {
	case "external_event":
		if parkwatch.ReviewURL(e.URL) {
			return upstreamCloseout(c.Waiting)
		}
		return externalCloseout(c.Waiting)
	case "merge_review":
		// i18n-ignore: literal Agent closeout inputs; the exact source already binds the recorded reviewer.
		return containsAny(text, []string{"review", "merge", "复审", "合并", "レビュー", "マージ"})
	case "person_reply":
		// i18n-ignore: literal Agent closeout inputs, paired with the exact sent-message source.
		return containsAny(text, []string{"reply", "respond", "回复", "返事"})
	}
	return false
}

func runtimeCloseoutPark(t todobook.Todo, now time.Time) (todobook.Parked, bool) {
	w := t.WaitState
	if t.Phase != assistantwire.TaskPhaseWaiting || w == nil {
		return todobook.Parked{}, false
	}
	if b := t.CurrentRuntimeBlock(); b != nil {
		_, checksTab := runtimeWaitPR(w.Target.Ref)
		if b.Recheck || checksTab {
			return todobook.Parked{}, false // the recorded recheck covers unsupported waits and checks
		}
	}
	e := &todobook.ParkEvidence{Target: w.Target.Ref, Wake: w.Reason, NextActor: todobook.NextActorExternal}
	var until string
	if !w.Until.IsZero() {
		until = w.Until.UTC().Format(time.RFC3339Nano)
	}
	switch w.WaitingOn {
	case assistantwire.WaitDate:
		e.Kind = parkDate
	case assistantwire.WaitExternal:
		if waitsForSupervisor(t, w) {
			return todobook.Parked{}, false
		}
		e.Kind = todobook.ParkExternalEvent
		e.Deploy = todobook.RuntimeDeploymentWait(w)
		e.URL = todobook.RuntimeWaitSource(t, w)
		if todobook.GithubParkPRURL(e.URL) != "" && upstreamCloseout(w.Reason) {
			e.PREvent = prEventTerminalOrReview
			// i18n-ignore: literal Agent merge-wait input.
			if containsAny(strings.ToLower(w.Reason), []string{"merge", "合入", "合并", "マージ"}) {
				e.PREvent = prEventMerged
			}
		}
		if e.URL == "" && e.Deploy == nil {
			if taskReportedDoneProgress(t) {
				return todobook.Parked{}, false
			}
			// The runtime report names the wait. A timer can bring it back without claiming a provider subscription.
			deadline := w.Until
			if deadline.IsZero() {
				if t.RuntimeAt.IsZero() {
					return todobook.Parked{}, false
				}
				deadline = t.RuntimeAt.Add(stages.UnobservedWait)
			}
			return todobook.Parked{Reason: clip(oneLine(w.Reason), 200), Until: deadline,
				WaitingOn: todobook.ParkExternalEvent, Evidence: e}, true
		}
	default:
		return todobook.Parked{}, false // an owner decision or an unresolved reference goes through supervision
	}
	// This deadline was already accepted or recovered from a stopped turn. Keep its original instant even
	// when recovery is late; only new manual parks need a full minute of remaining lead time.
	validationNow := now
	if !w.Until.IsZero() && w.Until.Sub(now) < parkMin {
		validationNow = w.Until.Add(-parkMin)
	}
	p, err := readPark(w.Reason, until, e.Kind, e, validationNow)
	return p, err == nil
}

// A third unchanged attempt goes to the supervisor. Replaying one stopped turn never spends another attempt.
// closeoutParkHost supplies the external target and investigation gates that
// stay in the root while Book owns the park ledger write boundary.
type closeoutParkHost struct {
	s      *Service
	target todobook.ParkTarget
}

func (h closeoutParkHost) CheckParkCloseout(ctx context.Context, cur todobook.Todo, evidence *todobook.ParkEvidence) error {
	if err := verifyParkTarget(cur, h.target); err != nil {
		return err
	}
	return h.s.investigationTransitionError(ctx, cur, cur.Supervision, evidence)
}

func (s *Service) parkCloseout(ctx context.Context, t todobook.Todo, c proto.Session, now time.Time) bool {
	if cur, ok := s.book().Now(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || s.agentSupervised(t) || c.UpdatedAt.After(now) {
		return false
	}
	var p todobook.Parked
	var ok bool
	if t.HasTaskRuntime() {
		p, ok = runtimeCloseoutPark(t, now)
	} else {
		_, reply, _ := s.triageRead(ctx, c.MachineID, c)
		if reply == "" {
			reply = c.LastText
		}
		if reply == "" {
			s.retryCloseoutBackfill(t.ID)
			return false
		}
		var previous *todobook.TaskReview
		if n := len(t.Supervision.Reviews); n > 0 {
			previous = &t.Supervision.Reviews[n-1]
		}
		p, ok = closeoutPark(reply, previous, now, s.location(ctx))
	}
	if !ok {
		return false
	}
	target, err := s.resolveParkTarget(ctx, t, p.Evidence)
	if t.HasTaskRuntime() && p.WaitingOn == todobook.ParkExternalEvent && p.Evidence.URL == "" && parkwatch.SourceURL(p.Evidence.Target) {
		// Even a timed recheck must not treat a link back to the task or its supervisor as an external source.
		source := *p.Evidence
		source.URL = p.Evidence.Target
		target, err = s.resolveParkTarget(ctx, t, &source)
	}
	if err != nil || verifyParkTarget(t, target) != nil {
		return false
	}
	dependency := todobook.AutomaticDependency(p)
	prWait := p.Evidence.Kind == "merge_review" ||
		p.Evidence.Kind == "external_event" && parkwatch.ReviewURL(p.Evidence.URL)
	if prWait {
		excluded, err := s.stagePRExclusions(ctx, t.ID) // the task's own PR, unless a saved role or removal says otherwise
		if (t.PRURL != p.Evidence.URL && !slices.Contains(t.PRs, p.Evidence.URL)) || err != nil || excluded[taskapp.NormalizePRURL(p.Evidence.URL)] {
			return false
		}
		fact := todobook.PrFacts(t, p.Evidence.URL)
		if fact == nil || fact.CheckedAt.After(now) || now.Sub(fact.CheckedAt) > triagePRStatusFreshFor {
			s.retryCloseoutBackfill(t.ID)
			return false
		}
		if fact.State != "open" || fact.HeadOID == "" || fact.Draft || fact.Conflicts || fact.Review == "changes_requested" ||
			fact.Checks == "failure" || fact.Checks == "failing" {
			return false
		}
		dependency += "|" + fact.HeadOID + "|" + fact.Review + "|" + fact.Checks
	}
	turn := c.MachineID + "/" + c.SessionID + "@" + c.UpdatedAt.UTC().Format(time.RFC3339Nano)
	latest, present := s.session(ctx, c.MachineID, c.SessionID)
	recoveredStop := false
	if b := t.CurrentRuntimeBlock(); b != nil && t.WaitState != nil {
		sameAgent := b.Agent.MachineID == c.MachineID && b.Agent.SessionID == c.SessionID
		if b.Closeout {
			recoveredStop, _ = roundbind.CloseoutStop(sameAgent, b.Since, b.Rev, c.UpdatedAt, c.Rev, sameTurn(c, b.Since), "", false)
		} else {
			recoveredStop = sameAgent && b.Since.Equal(c.UpdatedAt)
		}
	}
	if !present || !sameTurn(latest, c.UpdatedAt) || (latest.Status != proto.StatusDone && !(recoveredStop && latest.Status == proto.StatusIdle)) ||
		latest.State == proto.StateWorking || latest.State == proto.StateNeedsYou ||
		latest.PendingInteractions > 0 || proto.HasQueuedInput(latest) || latest.TurnError != "" || latest.ReadOnlyReason != "" {
		return false
	}
	parked := false
	out, changed, parked, err := s.book().ParkCloseout(ctx, t.ID, dependency, now, p, prWait, t, turn,
		closeoutParkHost{s: s, target: target}, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		s.retryCloseoutBackfill(t.ID)
		s.logf("task %s: closeout parking failed: %v", t.ID, err)
		return false
	}
	if parked {
		s.logf("task %s: automatically parked from closeout (evidence=%s, until=%s)",
			t.ID, p.Evidence.Kind, p.Until.UTC().Format(time.RFC3339))
	}
	return parked
}

// automaticParkSummaryTo fixes the logical target routeTo would choose. Delivery still checks reachability; an
// optimistic dispatcher lookup here only covers the no-main fallback and keeps generation and revalidation consistent.
func (s *Service) automaticParkSummaryTo(ctx context.Context, cfg Settings, t todobook.Todo) string {
	if to := s.digestTo(ctx, cfg, supervisequeue.Signal{Todo: t.ID}); to != "" {
		return to
	}
	return s.dispatcherOf(t.ID, func(string) bool { return true })
}

// One morning batch, starting the day after admission; never one immediate model wake per new park.
func (s *Service) automaticParkSummary(ctx context.Context, t todobook.Todo, now time.Time) (supervisequeue.Signal, bool) {
	r := t.Supervision.Parking()
	if t.DoneAt != nil || r == nil || r.Automatic == nil || !now.Before(r.Until) {
		return supervisequeue.Signal{}, false
	}
	a := r.Automatic
	day := now.Format(time.DateOnly)
	to := s.automaticParkSummaryTo(ctx, s.settings(ctx), t)
	if now.Hour() < 9 || !a.FirstAt.In(now.Location()).Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())) ||
		to == "" || a.SummaryDay == day && a.SummaryTo == to {
		return supervisequeue.Signal{}, false
	}
	return supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigParkedSummary, Key: day + "|" + a.Dependency,
		To: to, At: now}, true
}

func (s *Service) automaticParksTold(ctx context.Context, list []supervisequeue.Signal) {
	for _, g := range list {
		if g.Kind != supervisequeue.SigParkedSummary {
			continue
		}
		day := g.At.Format(time.DateOnly)
		out, _, err := s.book().AutomaticParksTold(ctx, g.Todo, g.Key, day, g.To, s.supervisionDB(), s.todoDB() != nil)
		if err == nil {
			s.ledgerCommitEffects(ctx, g.Todo, out)
			s.notifyLedgerProgress(out.Progress())
		}
		if err != nil {
			s.logf("task %s: automatic parking summary receipt: %v", g.Todo, err)
		}
	}
}

// A final blocked closeout is not an ordinary progress report. Recover its durable wait even when an earlier
// progress report initialized runtime working. A settled helper does not prevent the primary's deployment wait.
func (s *Service) backfillStoppedWait(ctx context.Context, t todobook.Todo, agents []proto.Session, now time.Time) (todobook.Todo, bool) {
	if !t.HasTaskRuntime() || len(agents) == 0 || t.Supervision.Waits != nil {
		return t, false
	}
	var primary proto.Session
	gone := todobook.SupersededAgents(t, agents)
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || gone[[2]string{a.MachineID, a.SessionID}] {
			continue
		}
		var session proto.Session
		for _, c := range agents {
			if c.MachineID == a.MachineID && c.SessionID == a.SessionID {
				session = c
				break
			}
		}
		if session.SessionID == "" || session.UpdatedAt.IsZero() || session.UpdatedAt.Before(a.LinkedAt) || !s.taskAgentSettledIn(t, agents, session) || session.State == proto.StateWorking || session.Starting || session.AwaitsReply || session.Loop != nil || proto.HasQueuedInput(session) || session.TurnError != "" || session.ReadOnlyReason != "" {
			return t, false
		}
		if a.Via == "" {
			if primary.SessionID != "" {
				return t, false
			}
			primary = session
		}
	}
	if primary.SessionID == "" || primary.UpdatedAt.After(now) {
		return t, false
	}
	if work := t.Supervision.OwnerSessionWork(primary.MachineID, primary.SessionID); work != nil &&
		work.Instruction != nil && work.Instruction.NeedsReport {
		return t, false // a verified new owner instruction needs the supervisor's disposition first
	}
	if t.WaitState != nil {
		if todobook.RuntimeDeploymentWait(t.WaitState) != nil && s.parkCloseout(ctx, t, primary, now) {
			current, _ := s.book().Now(t.ID)
			return current, true
		}
		return t, false
	}
	if (t.Phase != assistantwire.TaskPhaseWorking && t.Phase != assistantwire.TaskPhaseReviewing) || !primary.UpdatedAt.After(t.RuntimeAt) {
		return t, false
	}
	_, reply, _ := s.triageRead(ctx, primary.MachineID, primary)
	if reply == "" {
		reply = primary.LastText
	}
	co, artifacts, ok := closeout.ParseForWait(reply)
	if !ok || closeoutDisproved(co) || (co.Status != proto.CloseoutBlocked && co.Status != proto.CloseoutNotDone) || co.Waiting == "" {
		return t, false
	}
	latest, exists := s.session(ctx, primary.MachineID, primary.SessionID)
	if !exists || (primary.Rev > 0 && latest.Rev > 0 && latest.Rev != primary.Rev) ||
		((primary.Rev <= 0 || latest.Rev <= 0) && !sameTurn(latest, primary.UpdatedAt)) ||
		latest.State == proto.StateWorking || latest.PendingInteractions > 0 || proto.HasQueuedInput(latest) {
		return t, false
	}
	declaration := co.Waiting
	if len(reportedDeploymentHead.FindAllString(declaration, -1)) == 0 {
		for _, artifact := range artifacts {
			if artifact.Kind == "commit" {
				if match := reportedDeploymentHead.FindStringSubmatch("commit " + artifact.Ref); len(match) == 2 && match[1] == artifact.Ref {
					declaration += " commit " + artifact.Ref
				}
			} else if artifact.Kind == "pr" {
				for _, raw := range todobook.CloseoutSource.FindAllString(artifact.Ref, -1) {
					if url := todobook.GithubParkPRURL(strings.TrimRight(raw, ").,;")); strings.HasPrefix(url, "https://github.com/nwverse/persona/pull/") && slices.Contains(todobook.PolledPRs(t), url) {
						declaration += " " + strings.Join(reportedDeploymentHead.FindAllString(artifact.Ref, -1), " ")
						break
					}
				}
			}
		}
	}
	var wait *assistantwire.TaskWaitState
	phase := assistantwire.TaskPhaseWorking
	if d := reportedTaskDeploymentWait(t, declaration, now); d != nil && co.Unblock != stages.UnblockUser && !strings.HasSuffix(co.Waiting, "…") {
		deploymentNote := " [wait until local_hub nwverse/persona contains commit " + d.Commit + "]"
		reason := knowledge.ClipBytes(oneLine(co.Waiting), 600-len(deploymentNote)) + deploymentNote
		candidate := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Ref: d.Commit, Summary: clip(oneLine(co.Waiting), 200)}, Reason: reason, Until: primary.UpdatedAt.Add(todobook.ReportedBlockRecheck)}
		if todobook.RuntimeDeploymentWait(candidate) == nil {
			candidate.Reason = deploymentNote
		}
		if todobook.RuntimeDeploymentWait(candidate) != nil {
			wait, phase = candidate, assistantwire.TaskPhaseWaiting
		}
	}
	if wait == nil {
		// Parse the completed turn's date against its own stop time, so a later recovery cannot move it.
		if p, ok := closeoutPark(reply, nil, primary.UpdatedAt, s.location(ctx)); ok && p.WaitingOn == parkDate {
			wait = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate,
				Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTime, Ref: p.Until.UTC().Format(time.RFC3339Nano)},
				Reason: knowledge.ClipBytes(oneLine(co.Waiting), 600), Until: p.Until}
			phase = assistantwire.TaskPhaseWaiting
		}
	}
	if old := t.CurrentRuntimeBlock(); old != nil {
		if wait == nil {
			return t, false // the existing reported blocker already owns its reminder and deadline
		}
		if wait.WaitingOn == assistantwire.WaitExternal && !old.Due.IsZero() && old.Due.Before(wait.Until) {
			wait.Until = old.Due
		}
	}
	block, _ := todobook.NewTaskRuntimeBlock(t, SessionRef{MachineID: primary.MachineID, SessionID: primary.SessionID}, wait, "", co.Waiting, primary.UpdatedAt)
	block.Closeout = true
	block.Rev = cmp.Or(primary.Rev, latest.Rev)
	if err := s.recordTaskRuntimeReport(ctx, t, primary.MachineID, primary.SessionID, supervisequeue.UpReportBlocked, phase, wait, "", block, primary.UpdatedAt); err != nil {
		return t, false
	}
	current, exists := s.book().Now(t.ID)
	if !exists {
		return t, false
	}
	s.logf("task %s: recovered stopped closeout wait (deployment=%t, due=%s)", t.ID, wait != nil, block.Due.UTC().Format(time.RFC3339))
	if wait != nil {
		s.parkCloseout(ctx, current, primary, now)
		current, _ = s.book().Now(t.ID)
	} else if !taskHasActiveBoundWake(current, now) {
		s.signal(supervisequeue.Signal{Todo: t.ID, Kind: supervisequeue.SigReport, Report: supervisequeue.UpReportBlocked, Key: "closeout-wait@" + primary.UpdatedAt.UTC().Format(time.RFC3339Nano), Machine: primary.MachineID, Session: primary.SessionID,
			Detail: prompts.RenderAgentWaitUnscheduled(prompts.AgentWaitUnscheduled{Lang: string(s.botLang(ctx)), Text: co.Waiting})})
	}
	return current, true
}
