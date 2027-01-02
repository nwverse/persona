package models

import (
	"cmp"
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartHandoff opens the new conversation a queued Inbox hand-off goes to, on what the hand-off names (#40534). launch
// starts it and answers with its session. A preset's decision is recorded for the conversation it started.
func StartHandoff[T any](ctx context.Context, c *Component, in assistantwire.QueuedHandoff, id, defaultMachine string,
	launch func(assistantwire.StartParams) (T, *proto.Session, error)) (T, error) {
	p, preset, err := c.handoffStart(ctx, in, id, defaultMachine)
	if err != nil {
		var none T
		return none, err
	}
	out, sess, err := launch(p)
	if err == nil && preset != nil {
		row := ModelRoutingOf(*preset, sess.MachineID)
		row.SessionID = sess.SessionID
		c.RecordModelRouting(ctx, row)
	}
	return out, err
}

// handoffStart settles a preset as the start goes out, for the computer it starts on, with the named fields over its
// own; the preset's pick is returned when it chose what runs. A launcher named either way is required: one that can't
// run there fails the hand-off instead of being replaced.
func (c *Component) handoffStart(ctx context.Context, in assistantwire.QueuedHandoff, id, defaultMachine string) (assistantwire.StartParams, *TierPick, error) {
	p := assistantwire.StartParams{Text: in.Text, Images: in.Images, Origin: conversationhistory.OriginUser, ClientMsgID: id,
		Launcher: in.Launcher, Runtime: in.Runtime, Channel: in.Channel, Model: in.Model, Effort: in.Effort,
		ServiceTier: in.ServiceTier, MachineID: string(in.MachineID), RequireLauncher: in.Launcher != ""}
	if in.Tier == "" {
		return p, nil, nil
	}
	machine := cmp.Or(p.MachineID, defaultMachine)
	pick, err := c.PickTierCandidate(ctx, in.Tier, TierFacts{Machine: machine, Launcher: in.Launcher, Model: in.Model})
	if err != nil {
		return assistantwire.StartParams{}, nil, RefusePick(http.StatusBadRequest, err)
	}
	if pick.Bypass {
		return p, nil, nil // another launcher was named: the preset has nothing to say about it
	}
	preset := pick.Tier
	p.Launcher, p.RequireLauncher = preset.Launcher, true
	p.Model = cmp.Or(pick.ResolvedModel, in.Model, preset.Model)
	if p.Model == preset.Model { // the preset's effort and speed go with its own model
		p.Effort = cmp.Or(in.Effort, preset.Effort)
		p.ServiceTier = cmp.Or(in.ServiceTier, c.AssistantStartSpeedOf(ctx, machine, preset).ServiceTier())
	}
	return p, &pick, nil
}
