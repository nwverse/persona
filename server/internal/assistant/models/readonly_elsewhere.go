package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// readonlyElsewhereMost bounds the whole search for a stand-in. A handoff has no deadline of its own, and the claim
	// behind the owner's retry (rolepipeline's recoveryClaimLease) should outlive it.
	readonlyElsewhereMost = 8 * time.Second
	// readonlyElsewhereSpare is how long before that nothing more is settled. OwnService cannot tell a caller that leaves
	// from a computer that does not answer: it would keep "unknown" in the shared cache in place of the last answer. The
	// mark the pickers give it (PickerDiscoveryDeadline) is borrowed here to make it give up first and keep that answer.
	readonlyElsewhereSpare = 100 * time.Millisecond
)

// readonlyElsewhere answers a refusal of a role that has no Agent enforcing read-only on its computer: the role on the
// first stand-in there that does, is within quota and can start, with what it stands in for. When the computer's launchers
// were read and none of them can, the refusal is a NoReadonlyAgentError. It stands as it is when somebody chose the Agent or
// its model, when the launchers could not be read and when the time is up. The draft stays read-only throughout.
func (c *Component) readonlyElsewhere(ctx context.Context, req LaunchResolveReq, refusal error) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	refuse := func() (assistantwire.ResolvedLaunchWire, *TierPick, error) {
		return assistantwire.ResolvedLaunchWire{}, nil, refusal
	}
	ctx, cancel := context.WithTimeout(ctx, readonlyElsewhereMost)
	defer cancel()
	ends, _ := ctx.Deadline()
	settled := ends.Add(-readonlyElsewhereSpare)
	ctx = context.WithValue(ctx, PickerDiscoveryDeadline{}, settled)
	// From then on an unread answer may read as none: a provider that skips this computer as usable, nothing as hidden.
	// So whatever is found by then does not count, and neither does finding nothing.
	late := func() bool { return ctx.Err() != nil || !time.Now().Before(settled) }
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil || req.Draft.Machine == "" || req.Draft.Channel != "" {
		return refuse()
	}
	name, ok := profile.LookupTier(req.Draft.Preset)
	if !ok {
		return refuse()
	}
	role, swapped := profile.Tiers[name].List(), hasLaunchSelection(req.Draft.Launcher, req.Draft.Runtime, "") || req.Draft.Model != ""
	if swapped && !c.namesTheRole(ctx, req.Draft, name, role[0]) {
		return refuse()
	}
	refused := c.refusedReadonly(ctx, req.Draft.Machine, refusal, role)
	// The role's model and effort belong to the Agent that was refused.
	req.Draft.Launcher, req.Draft.Runtime, req.Draft.Model, req.Draft.Effort, req.Draft.Speed = "", "", "", "", ""
	req.Draft.ReadonlyWork, req.FailClosedReadonly, req.Caller.Ceiling = true, true, "readonly"
	if swapped {
		if wire, pick, err := c.resolveReadonly(ctx, req); err == nil && !late() {
			return wire, pick, nil // another candidate of the role itself
		}
	}
	launchers, known := c.readonlyStandIns(ctx, req.Draft.Machine)
	if !known || late() {
		return refuse()
	}
	for _, launcher := range launchers {
		req.Draft.Launcher = launcher
		wire, pick, err := c.resolveReadonly(ctx, req)
		if late() {
			return refuse()
		}
		if err != nil {
			continue
		}
		of, by := KindName(c.LauncherAgent(WithUnhidden(ctx, refused), req.Draft.Machine, refused)), KindName(wire.Runtime)
		if of == "" || of == by { // the same Agent with other options
			of, by = refused, launcher
		}
		wire.ReadonlyFallback = &assistantwire.ReadonlyFallbackWire{Preferred: of, Actual: by, Reason: assistantwire.ReadonlyFallbackOutsideRole}
		return wire, pick, nil
	}
	return assistantwire.ResolvedLaunchWire{}, nil, &assistantwire.NoReadonlyAgentError{Refusal: refusal}
}

// namesTheRole reports that a draft names the first candidate of its role and nothing else: the web's swap to a role
// sends that one, as the role is stored or as it is shown (RoleSnapshot fills in the runtime and the model).
func (c *Component) namesTheRole(ctx context.Context, d assistantwire.LaunchDraftInput, name string, first TierCandidate) bool {
	is := func(own TierCandidate) bool {
		return d.Launcher == own.Launcher && (d.Runtime == "" || d.Runtime == own.Runtime) && (d.Model == "" || d.Model == own.Model)
	}
	if is(first) {
		return true
	}
	shown, err := c.RoleSnapshot(ctx)
	return err == nil && shown != nil && is(shown.Tiers[name].First())
}

// refusedReadonly is the launcher a refusal is about, or the role's first candidate that enforces nothing when the
// refusal does not say. Another one of the role may have been left out for its health or its quota.
func (c *Component) refusedReadonly(ctx context.Context, machine string, refusal error, role []TierCandidate) string {
	var re *rpc.Error
	var about struct {
		Launcher string `json:"launcher"`
	}
	if errors.As(refusal, &re) && json.Unmarshal(re.Data, &about) == nil && about.Launcher != "" {
		return about.Launcher
	}
	for _, own := range role {
		if agent := c.LauncherAgent(WithUnhidden(ctx, own.Launcher), machine, own.Launcher); agent != "" && !runtimeEnforcesReadonly(agent) {
			return own.Launcher
		}
	}
	return role[0].Launcher
}

func (c *Component) resolveReadonly(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	wire, pick, err := c.resolveLaunchCandidates(ctx, req)
	if err != nil {
		return wire, pick, err
	}
	if wire.Capability != "readonly" {
		return wire, pick, errors.New("the launch is not read-only")
	}
	if pick = c.CheckResolvedTaskQuota(ctx, wire, pick); pick != nil && pick.QuotaBlocked {
		return wire, pick, errors.New(pick.QuotaNote)
	}
	return wire, pick, nil
}

// readonlyStandIns are the launchers a computer may use for somebody else's read-only work, in the order launchers
// replace each other: never a hidden one, a desktop app or an external adapter. The resolver judges each of them. known is
// false when the computer's list could not be read.
func (c *Component) readonlyStandIns(ctx context.Context, machine string) (names []string, known bool) {
	list, known := c.LaunchersHere(ctx, machine)
	if !known {
		return nil, false
	}
	list = slices.Clone(list)
	if d, ok := c.host.Device(ctx, machine); ok && d.ClaudeVersion != "" {
		list = append(list, proto.Launcher{Name: "claude", Agent: "claude"})
	}
	hidden := c.HiddenLaunchers(ctx)
	list = slices.DeleteFunc(list, func(l proto.Launcher) bool {
		return !StartableLauncher(l) || l.RemoteAgent || l.IsAgyProfile() || l.ReadonlyUnsupported || slices.Contains(hidden, l.Name)
	})
	SortReplacementOrder(list, func(l proto.Launcher) (string, string) { return l.Name, l.Agent })
	for _, l := range list {
		if !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	return names, true
}
