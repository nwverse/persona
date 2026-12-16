package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
)

// Only the hub owns these inputs. They cannot be decoded from a proposal.
type executionDispatch struct {
	snapshot dc.Snapshot
	gate     dc.Gate
	lease    *dc.Lease
	source   SessionRef
	feedback string
	isolated bool
}

// checkedDispatchBrief snapshots all current requirements and decisions.
// No transcript or user input goes to the policy extension.
func (s *Service) checkedDispatchBrief(ctx context.Context, x executionDispatch, c dc.Config) (string, error) {
	q := x.snapshot
	material, err := visual.ReadDecisionSnapshot(ctx, s.store(), q.Todo)
	if err != nil || material.Todo() == nil || material.Todo().DoneAt != nil || material.Revision() != q.Requirements || len(material.Blockers()) != 0 || !slices.Contains(c.Projects, material.Todo().Project) {
		return "", dc.ErrRejected
	}
	run, err := s.readTodoRun(ctx, q.Todo)
	if err != nil || run == nil || fmt.Sprintf("%d.%d", run.ReopenEpoch, run.RunEpoch) != q.Attempt {
		return "", dc.ErrRejected
	}
	todo, ok := s.todoNow(q.Todo)
	if !ok || !machineHandoffOwnsAgent(todo, x.source.MachineID, x.source.SessionID) {
		return "", dc.ErrRejected
	}
	items := []string{material.Title(), material.Todo().Notes}
	for _, d := range material.Decisions() {
		items = append(items, d.Question, d.Choice)
	}
	if todo.Supervision != nil {
		items = append(items, todo.Supervision.DoneWhen...)
	}
	b, err := json.Marshal(items)
	if err != nil || len(b) > 32768 {
		return "", dc.ErrRejected
	}
	return fmt.Sprintf("Preserve every current requirement and decision in this list. Verify each item before delivery.\n%s\nReview feedback:\n%s", b, x.feedback), nil
}

// evaluateExecution receives the review line's already deduplicated signal.
// The serving path is observation only. An isolated run still uses the normal
// takeover, source, permission, workspace, persistence and launch checks.
func (s *Service) evaluateExecution(ctx context.Context, x executionDispatch, raw string, ordinary dc.Commit) (dc.Proposal, error) {
	q := x.snapshot
	c, err := dc.Parse([]byte(raw))
	if err != nil || c.Mode == "off" || c.Mode == "live" && !x.isolated || q.Phase != "execution" || q.Policy != "v1" || q.Key != dc.Seal(q).Key || !slices.Equal(q.Routes, c.Routes[q.Kind]) {
		return dc.Proposal{}, dc.ErrRejected
	}
	call, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reply, err := s.dispatchAdvice(call, c, q)
	if err != nil {
		return dc.Proposal{}, err
	}
	if c.Mode == "shadow" {
		return dc.Apply(ctx, q, reply, dc.Gate{Mode: "shadow"}, nil)
	}
	if x.lease == nil || x.source.SessionID == "" || x.source.MachineID == "" || x.gate.Lease != dc.Digest(x.source.MachineID, x.source.SessionID, q.Attempt) {
		return dc.Proposal{}, dc.ErrRejected
	}
	g := x.gate
	g.Mode = c.Mode
	g.Handoff = c.Handoff
	g.Wait = c.Wait
	ladder, err := reworkescalation.Load(ctx, s.store())
	if err != nil {
		return dc.Proposal{}, err
	}
	g.Escalation = ladder.Enabled()
	return x.lease.Execute(ctx, q, reply, g, func(ctx context.Context, p dc.Proposal, key string) (string, error) {
		now, err := s.getDispatchMode(ctx)
		if err != nil || now != raw {
			return "", dc.ErrRejected
		}
		brief, err := s.checkedDispatchBrief(ctx, x, c)
		if err != nil {
			return "", err
		}
		if p.Action != "handoff" {
			if ordinary == nil {
				return "", dc.ErrRejected
			}
			return g.Lease, ordinary(ctx, q, p, g, key)
		}
		profile, err := s.models().ActiveTiers(ctx)
		if err != nil || profile == nil {
			return "", dc.ErrRejected
		}
		prior, err := s.ReworkRouting(ctx, q.Todo)
		if err != nil || prior == nil || !prior.Active || prior.SessionID != x.source.SessionID || prior.ProfileID != profile.ID || prior.Tier == "" || prior.Tier != dispatchRole(q.Kind, "", profile.Tiers) {
			return "", dc.ErrRejected
		}
		i := slices.Index(q.Routes, q.Current)
		list := reworkescalation.TierList(profile, prior.Tier)
		if i < 0 || i != prior.Candidate || i+1 >= len(list) || list[i].Launcher != prior.Launcher || list[i].Model != prior.Model || list[i].Effort != prior.Effort {
			return "", dc.ErrRejected
		}
		next := list[i+1]
		if next.Launcher == "" || next.Model == "" {
			return "", dc.ErrRejected
		}
		req := todoHandoffPostRequest{OperationID: "dispatch_" + key, Launcher: next.Launcher, Model: next.Model, Effort: next.Effort, Prompt: brief, DeferOnMissingSources: true}
		req.dispatchCheck = func(ctx context.Context) error {
			if latest, err := s.getDispatchMode(ctx); err != nil || latest != raw {
				return dc.ErrRejected
			}
			current, err := s.checkedDispatchBrief(ctx, x, c)
			if err != nil || current != brief {
				return dc.ErrRejected
			}
			return nil
		}
		h, _, _, err := s.executeOwnerTodoHandoff(ctx, q.Todo, req)
		if err != nil {
			return "", err
		}
		if h == nil || h.DeliveryStatus != handoffDeliveryAccepted || h.TargetSession == "" || h.TargetMachine == "" {
			return "", dc.ErrRejected
		}
		return dc.Digest(string(h.TargetMachine), string(h.TargetSession), q.Attempt), nil
	})
}
