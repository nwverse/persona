package httpauth

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// PreparedSettings retains executable hub operations in the hub. The public
// interaction and the assistant's journal contain only the random handle ID.
type PreparedSettings struct {
	mu   sync.Mutex
	byID map[string]*preparedSetting
}

type preparedSetting struct {
	manager            string
	apply              func(context.Context, proto.Resolution) (string, error)
	timer              *time.Timer
	autonomousEligible bool
}

// CardAnswerGrace is how much longer than a card's expiry the hub waits for the manager's answer about it. The manager
// ends an expired card itself and records how it ended; its answer should not lose to the hub's deadline over a slow
// write or two clocks a little apart.
const CardAnswerGrace = 30 * time.Second

// SettingPauseBudget matches the coordinator's cumulative clarification
// budget. The handle also covers the decision time left before and after that
// pause, plus the same answer grace as an ordinary hub-owned card.
// preparedSettingWaitingWindow matches the coordinator's additional unanswered
// waiting window (#10132), which can be followed by a clarification pause.
const (
	SettingPauseBudget           = 24 * time.Hour
	preparedSettingWaitingWindow = 24 * time.Hour
)

func (p *PreparedSettings) retain(manager string, ix proto.Interaction, apply func(context.Context, proto.Resolution) (string, error)) (*preparedSetting, error) {
	if manager == "" || ix.ID == "" || apply == nil {
		return nil, errors.New("a prepared setting needs its manager, interaction and apply path")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID == nil {
		p.byID = map[string]*preparedSetting{}
	}
	if _, exists := p.byID[ix.ID]; exists {
		return nil, errors.New("the prepared setting handle already exists")
	}
	entry := &preparedSetting{
		manager:            manager,
		apply:              apply,
		autonomousEligible: taskcaps.PreparedSettingAutonomousEligible(ix),
	}
	p.byID[ix.ID] = entry
	if !ix.ExpiresAt.IsZero() {
		p.arm(ix.ID, entry, ix.ExpiresAt.Add(SettingPauseBudget+CardAnswerGrace))
	}
	return entry, nil
}

// arm runs with p.mu held. An expired timer may already be running when a
// waiting card gets more time, or its ID is reused for another interaction.
func (p *PreparedSettings) arm(id string, entry *preparedSetting, deadline time.Time) {
	if entry.timer != nil {
		entry.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(deadline), func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.byID[id] == entry && entry.timer == timer {
			delete(p.byID, id)
		}
	})
	entry.timer = timer
}

func (p *PreparedSettings) drop(manager, id string, expected *preparedSetting) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.byID[id]; old != nil && old.manager == manager && (expected == nil || old == expected) {
		p.remove(id, old)
	}
}

func (p *PreparedSettings) remove(id string, entry *preparedSetting) {
	delete(p.byID, id)
	if entry.timer != nil {
		entry.timer.Stop()
	}
}

// take consumes the handle before execution. A rejected caller leaves it pending.
func (p *PreparedSettings) take(manager, id string, autonomous bool, expected *preparedSetting) (*preparedSetting, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.byID[id]
	if old == nil || expected != nil && old != expected {
		return nil, approval.ErrStale
	}
	if old.manager != manager {
		return nil, errors.New("the prepared setting is no longer pending")
	}
	if autonomous && !old.autonomousEligible {
		return nil, errors.New("a prepared setting apply requires a fresh owner Allow")
	}
	p.remove(id, old)
	return old, nil
}

func (p *PreparedSettings) apply(ctx context.Context, manager, id string, r proto.Resolution, autonomous bool, expected *preparedSetting) (string, error) {
	entry, err := p.take(manager, id, autonomous, expected)
	if err != nil {
		return "", err
	}
	return entry.apply(ctx, r)
}

// SettingCoordinator asks the owning manager while the executable handle stays here.
type SettingCoordinator struct {
	book         *PreparedSettings
	askVia       func(context.Context, proto.Interaction) (proto.Resolution, error)
	machineOwner func(string) string
	call         func(context.Context, string, string, any, any) error
}

func (p *PreparedSettings) Coordinate(ask func(context.Context, proto.Interaction) (proto.Resolution, error),
	owner func(string) string, call func(context.Context, string, string, any, any) error) SettingCoordinator {
	return SettingCoordinator{p, ask, owner, call}
}

// Wait asks the assistant to coordinate the card while the hub
// retains apply. Only Clarifying leaves the handle retained after this call;
// every other return cleans it up (a successful apply has already taken it).
func (h SettingCoordinator) Wait(ctx context.Context, manager string, ix proto.Interaction, replacement string,
	apply func(context.Context, proto.Resolution) (string, error), report func(proto.MCPWaitKind)) (approval.Outcome, error) {
	p := h.book
	entry, err := p.retain(manager, ix, apply)
	if err != nil {
		return approval.Outcome{}, err
	}
	keep := false
	defer func() {
		if !keep {
			p.drop(manager, ix.ID, entry)
		}
	}()
	if report != nil {
		report(proto.MCPWaitApproval)
		defer report(proto.MCPWaitComputer)
	}
	waitCtx := ctx
	if !ix.ExpiresAt.IsZero() {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithDeadline(ctx, ix.ExpiresAt.Add(CardAnswerGrace))
		defer cancel()
	}
	if h.askVia != nil { // the existing settings tests play the manager
		r, err := h.askVia(waitCtx, ix)
		if err != nil {
			if waitCtx.Err() != nil {
				return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
			}
			return approval.Outcome{}, err
		}
		switch {
		case r.UserAllowed():
			text, err := p.apply(waitCtx, manager, ix.ID, r, false, entry)
			return approval.Outcome{Text: text}, err
		case r.UserDenied():
			return approval.Outcome{Text: "The user declined the change: nothing changed."}, nil
		default:
			return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
		}
	}
	if h.machineOwner(ix.MachineID) != manager {
		return approval.Outcome{}, errors.New("the prepared setting's manager no longer owns the machine")
	}
	var out approval.Outcome
	err = h.call(waitCtx, manager, assistantwire.MethodFleetAskPrepared,
		map[string]any{"interaction": ix, "replacement": replacement}, &out)
	if err != nil {
		if waitCtx.Err() != nil {
			return approval.Outcome{Text: prompts.RenderSettingUnanswered()}, nil
		}
		return approval.Outcome{}, err
	}
	keep = out.Clarifying
	if keep {
		p.mu.Lock()
		if p.byID[ix.ID] == entry {
			switch {
			case out.Text == approval.WaitingText:
				// The unanswered waiting window can be followed by the full
				// cumulative clarification pause. Do not expire between them.
				p.arm(ix.ID, entry,
					time.Now().Add(preparedSettingWaitingWindow+SettingPauseBudget+CardAnswerGrace))
			case ix.ExpiresAt.IsZero() && entry.timer == nil:
				p.arm(ix.ID, entry, time.Now().Add(SettingPauseBudget+CardAnswerGrace))
			}
		}
		p.mu.Unlock()
	}
	return out, nil
}

func (h *PreparedSettings) Apply(ctx context.Context, manager string, p assistantwire.FleetApprovalApply) (assistantwire.FleetApprovalApplyResult, error) {
	if p.InteractionID == "" {
		// The original check formatted a nil decode error for a missing ID.
		return assistantwire.FleetApprovalApplyResult{}, errors.New("invalid prepared setting apply: %!w(<nil>)")
	}
	autonomousApply := p.Autonomous && !p.Resolution.Remembered &&
		p.Resolution.Allow != nil && *p.Resolution.Allow &&
		!p.Resolution.Dismiss && !p.Resolution.Cancel && !p.Resolution.Late &&
		p.Resolution.AnsweredBy == proto.AnsweredByAssistant && p.Resolution.Reason == "autonomous"
	if !autonomousApply && (p.Resolution.Remembered || !p.Resolution.UserAllowed()) {
		return assistantwire.FleetApprovalApplyResult{}, errors.New("a prepared setting apply requires a fresh owner Allow")
	}
	text, err := h.apply(ctx, manager, string(p.InteractionID), p.Resolution, autonomousApply, nil)
	if errors.Is(err, approval.ErrStale) {
		return assistantwire.FleetApprovalApplyResult{Stale: true}, nil
	}
	if err != nil {
		return assistantwire.FleetApprovalApplyResult{}, err
	}
	return assistantwire.FleetApprovalApplyResult{Text: text}, nil
}

func (h *PreparedSettings) Discard(manager string, p assistantwire.FleetApprovalDiscard) (assistantwire.FleetApprovalDiscardResult, error) {
	if p.InteractionID == "" {
		return assistantwire.FleetApprovalDiscardResult{}, errors.New("invalid prepared setting discard: %!w(<nil>)")
	}
	h.drop(manager, string(p.InteractionID), nil)
	return assistantwire.FleetApprovalDiscardResult{OK: true}, nil
}

// Pending reports whether the interaction still has a retained operation.
func (p *PreparedSettings) Pending(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byID[id] != nil
}
