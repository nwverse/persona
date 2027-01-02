package convswitch

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	errOutboundGateUnavailable = errors.New("outbound confirmation gate unavailable")
	errModelsUnavailable       = errors.New("switch models unavailable")
)

// OutboundConfirmer asks the owner on the phone before a batch switch leaves a privacy boundary (*outboundonce.Gate).
type OutboundConfirmer interface {
	Confirm(ctx context.Context, machine, self, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error)
}

// ExecutionObserver reports live execution readiness and index invalidations for logical conversations (*logicalhistory.Component).
type ExecutionObserver interface {
	ConversationSwitchBlocked(machine, id string, row proto.Session, fresh bool) (blocked, needsYou bool)
	LogicalChanged()
}

// HistoryWaker wakes the durable history sync loop (*durablehistory.Component).
type HistoryWaker interface {
	Wake()
}

// Option configures independent construction-time collaborators and policies on Component.
type Option func(*Component)

// WithPolicies appends automatic settlement policies run in order on each working copy.
func WithPolicies(policies ...Policy) Option {
	return func(c *Component) {
		for _, p := range policies {
			if p != nil {
				c.policies = append(c.policies, p)
			}
		}
	}
}

// WithCollaborators wires independent Core collaborators onto Component at construction without routing them through Host.
// Any omitted or nil-returning collaborator fails closed where required.
func WithCollaborators(
	autoFreshOf func() RotationPolicy,
	modelsOf func() SwitchModels,
	switchesOf func() ConversationSwitch,
	outboundOf func() OutboundConfirmer,
	observerOf func() ExecutionObserver,
	historyOf func() HistoryWaker,
	pendingCleared func(ctx context.Context, id string),
) Option {
	return func(c *Component) {
		c.autoFreshOf = autoFreshOf
		c.modelsOf = modelsOf
		c.switchesOf = switchesOf
		c.outboundOf = outboundOf
		c.observerOf = observerOf
		c.historyOf = historyOf
		c.pendingCleared = pendingCleared
	}
}

// WithAutoFresh wires the rotation policy collaborator (*autofresh.Component).
func WithAutoFresh(fn func() RotationPolicy) Option {
	return func(c *Component) { c.autoFreshOf = fn }
}

// WithModels wires the model declarations and policy collaborator (*models.Component).
func WithModels(fn func() SwitchModels) Option {
	return func(c *Component) { c.modelsOf = fn }
}

// WithConversationSwitch wires the single-conversation switch collaborator (*logicalhistory.Component).
func WithConversationSwitch(fn func() ConversationSwitch) Option {
	return func(c *Component) { c.switchesOf = fn }
}

// WithOutboundGate wires the outbound confirmation gate (*outboundonce.Gate).
func WithOutboundGate(fn func() OutboundConfirmer) Option {
	return func(c *Component) { c.outboundOf = fn }
}

// WithExecutionObserver wires the logical execution readiness and index invalidation collaborator (*logicalhistory.Component).
func WithExecutionObserver(fn func() ExecutionObserver) Option {
	return func(c *Component) { c.observerOf = fn }
}

// WithHistoryWaker wires the durable history wake collaborator (*durablehistory.Component).
func WithHistoryWaker(fn func() HistoryWaker) Option {
	return func(c *Component) { c.historyOf = fn }
}

// WithPendingBatchCleared wires the notification fired when an unsettled explicit switch leaves the pending set.
func WithPendingBatchCleared(fn func(ctx context.Context, id string)) Option {
	return func(c *Component) { c.pendingCleared = fn }
}

func (c *Component) autoFresh() RotationPolicy {
	if c == nil || c.autoFreshOf == nil {
		return nil
	}
	return c.autoFreshOf()
}

func (c *Component) models() SwitchModels {
	if c == nil || c.modelsOf == nil {
		return nil
	}
	return c.modelsOf()
}

func (c *Component) conversationSwitch() ConversationSwitch {
	if c == nil || c.switchesOf == nil {
		return nil
	}
	return c.switchesOf()
}

func (c *Component) confirmOutbound(ctx context.Context, machine, self, tool, text, summary string, input json.RawMessage) (bool, string, error) {
	if c == nil || c.outboundOf == nil {
		return false, "", errOutboundGateUnavailable
	}
	gate := c.outboundOf()
	if gate == nil {
		return false, "", errOutboundGateUnavailable
	}
	return gate.Confirm(ctx, machine, self, tool, text, summary, input)
}

func (c *Component) switchBlocked(machine, id string, row proto.Session, fresh bool) (blocked, needsYou bool) {
	if c == nil || c.observerOf == nil {
		return true, false
	}
	obs := c.observerOf()
	if obs == nil {
		return true, false
	}
	return obs.ConversationSwitchBlocked(machine, id, row, fresh)
}

func (c *Component) logicalChanged() {
	if c == nil || c.observerOf == nil {
		return
	}
	if obs := c.observerOf(); obs != nil {
		obs.LogicalChanged()
	}
}

func (c *Component) historyWake() {
	if c == nil || c.historyOf == nil {
		return
	}
	if h := c.historyOf(); h != nil {
		h.Wake()
	}
}

func (c *Component) autoFreshValid(ctx context.Context, state ConversationSwitchState, item ConversationSwitchItem, af ConversationSwitchAutoFresh) bool {
	p := c.autoFresh()
	return p != nil && p.Valid(ctx, state, item, af)
}

func (c *Component) autoFreshCommitted(b ConversationSwitchBatch) {
	if p := c.autoFresh(); p != nil {
		p.Committed(b)
	}
}

func (c *Component) execDecl(ctx context.Context) (models.ExecDecl, bool) {
	m := c.models()
	if m == nil {
		return models.ExecDecl{}, false
	}
	return m.ExecDecl(ctx), true
}

func (c *Component) sameExecutionNow(ctx context.Context, a, b models.ConversationExecution) bool {
	m := c.models()
	return m != nil && m.SameExecutionNow(ctx, a, b)
}

func (c *Component) limitFallbackStillAllowed(ctx context.Context, before, target models.ConversationExecution, row proto.Session) (allowed, known bool) {
	m := c.models()
	if m == nil {
		return false, true
	}
	return m.LimitFallbackStillAllowed(ctx, before, target, row)
}

// linkDown reports whether err indicates an offline machine or closed node link on the hub bus,
// so an automatic return that could not start can retry on a later pass.
func linkDown(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && !buswire.DeliveredUnknown(re) {
		switch re.Code {
		case assistantwire.CodeMachineOffline, assistantwire.CodeNodeClosed:
			return true
		case assistantwire.CodeNoDevice, assistantwire.CodeStaleSnapshot:
			return false
		}
	}
	return errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrClosed)
}
