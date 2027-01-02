package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	identitypkg "github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/update"

	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

type parkDeploymentAdmission = deployverify.WaitAdmission

func (s *Service) externalDeploymentVerifier(ctx context.Context) deployverify.Verifier {
	if settings, ok := s.savedSettings(ctx); ok && settings.DeployVerify.On() {
		verifier, _ := s.ext.(deployverify.Verifier)
		return verifier
	}
	return nil
}

func (s *Service) forwardDeploymentSkipToWait(ctx context.Context, it *record.InboxItem, t todobook.Todo, url string) (todoForwardDelivery, bool) {
	p := todobook.TodoParking(t)
	d, bound := todobook.ParkedDeployment(p)
	if !bound || !d.Local() || p.AgentWait == nil || it.Connector == nil ||
		!inboxcontext.DeploymentWaitMatches(taskapp.NormalizePRURL(it.Connector.URL), taskapp.NormalizePRURL(url), string(it.Connector.HeadOID), d.Commit, it.UpdatedAt, p.At) {
		return todoForwardDelivery{}, false
	}
	identity, link, err := repository.ParseTaskLink(it.Connector.URL)
	if err != nil || link.Kind != "pull_request" || !strings.EqualFold(identity.Path, d.Repository) {
		return todoForwardDelivery{}, false
	}
	prs, err := s.todoDeliveryPRs(ctx, t)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}, true
	}
	if !slices.ContainsFunc(prs, func(pr string) bool { return taskapp.NormalizePRURL(pr) == taskapp.NormalizePRURL(url) }) {
		return todoForwardDelivery{}, false
	}
	if hub, err := s.runningHubCommit(ctx); err == nil {
		paths := s.deploy.listPaths
		if paths == nil {
			paths = update.DeployedCommitPaths(identitypkg.HomeDir())
		}
		list := s.deploy.files.For(hub, paths)
		if strings.EqualFold(hub, d.Commit) || list != nil && strings.EqualFold(list.Repository(), d.Repository) && list.Contains(d.Commit) {
			return todoForwardDelivery{}, false
		}
	}
	worker := p.AgentWait
	out, changed, err := s.book().ForwardDeploymentSkipToWait(ctx, t.ID, p.At, worker, clip(it.Context, 3500), s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, t.ID, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}, true
	}
	if changed {
		s.startAgentWaitSweep(ctx, time.Now())
	}
	return todoForwardDelivery{
		status: TodoForwardQueued, machineID: worker.Machine, sessionID: worker.Session,
		clientMsgID: waitUntilMessageID(t.ID, p), commitLedger: true,
	}, changed
}

func (s *Service) sweepParkDeployments(now time.Time, hub string) {
	s.tasks.judging.RunTimeout(context.Background(), "", 30*time.Second, func(ctx context.Context) {
		verifier := s.externalDeploymentVerifier(ctx)
		if hub == "" && verifier == nil || s.ensureTodosLoaded(ctx) != nil {
			return
		}
		externalAvailable := verifier != nil
		tasks := s.book().ParkedDeployments(hub, externalAvailable)
		if len(tasks) == 0 {
			return
		}
		paths := s.deploy.listPaths
		if paths == nil {
			paths = update.DeployedCommitPaths(identitypkg.HomeDir())
		}
		manifest := s.deploy.files.For(hub, paths)
		results := map[todobook.ParkDeployment]todobook.ParkDeploymentObservation{}
		for _, t := range tasks {
			if ctx.Err() != nil {
				return
			}
			held := todobook.TodoParking(t)
			d, _ := todobook.ParkedDeployment(held)
			o, checked := results[d]
			if !checked {
				if d.Local() {
					if !s.parkReadDue("deploy|"+d.Commit+"|"+hub, now) {
						continue
					}
					o = deployverify.LocalWait(ctx, d, hub, manifest, s.forge().Contains, s.runningHubCommit)
				} else {
					o = s.deploy.external.Wait(ctx, verifier, d, now)
				}
				results[d] = o
			}
			if o.HasBuild() && (d.Local() || s.externalDeploymentVerifier(ctx) != nil) {
				o.CheckedAt = time.Now().UTC()
				s.applyParkDeployment(ctx, t.ID, held, d, o)
			}
		}
	})
}

func (s *Service) applyParkDeployment(ctx context.Context, id string, held *todobook.TaskReview, d todobook.ParkDeployment, o todobook.ParkDeploymentObservation) {
	out, changed, err := s.book().ObserveDeployment(ctx, id, held.At, d, o, s.supervisionDB(), s.todoDB() != nil)
	if err == nil && changed {
		s.ledgerCommitEffects(ctx, id, out)
		s.notifyLedgerProgress(out.Progress())
	}
	if err != nil {
		s.logf("task %s: record deployed wait: %v", id, err)
	}
	if changed {
		v := out.Ledger()
		s.signal(supervisequeue.Signal{Todo: id, Kind: supervisequeue.SigReview, Key: reviewKey(&v), ParkWake: true})
	}
}
