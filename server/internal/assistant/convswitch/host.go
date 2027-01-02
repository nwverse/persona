// Package convswitch is the assistant's conversation switch book (docs/assistant/assistant.md "Logical assistant
// conversations", #14222): conversations_switch and POST /api/v1/assistant/conversation-switches, the durable batches
// of logical switches they plan, run, restore and report, and the loop that moves a queued item on once its
// conversation's turn ends. It moved out of the root package as one component (docs/server/architecture.md "The
// assistant root package"): it reaches the rest of the assistant only through its Host, and the root reaches it only
// through its exported methods. The logical switch each item runs, and the root's own automatic batches (the
// usage-limit fallback, the cross-machine failover), stay in the root, and the idle fresh_segment rotation is
// internal/assistant/autofresh; a file or function a comment here names without a package is the root's unless this
// package declares it.
//
//persona:layer application
package convswitch

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationSwitch owns one conversation, including its execution, input queue and operation receipts.
// The book journals an operation before Apply and observes that same operation after a restart.
type ConversationSwitch interface {
	Inspect(context.Context, OperationKey, proto.Session) (SwitchSnapshot, error)
	Begin(context.Context, string, string, LogicalSwitchRequest) (Receipt, error)
	Apply(context.Context, ConditionalSwitch) (Receipt, error)
	Observe(context.Context, OperationKey) (Receipt, error)
	CancelBeforeActivation(context.Context, OperationKey, string) (Receipt, error)
	AcceptIdle(context.Context, OperationKey) (Receipt, error)
}

// SwitchModels supplies declarations and policy for planning. Only the conversation can change a pick.
type SwitchModels interface {
	ExecDecl(context.Context) models.ExecDecl
	SameExecutionNow(context.Context, models.ConversationExecution, models.ConversationExecution) bool
	ChatTargetExecution(context.Context, assistantwire.ChatModelSwitchReq, models.ConversationExecution) (models.ConversationExecution, []proto.ExecutionSpec, error)
	LimitFallbackStillAllowed(context.Context, models.ConversationExecution, models.ConversationExecution, proto.Session) (allowed, known bool)
}

// RotationPolicy checks a queued rotation and records only committed results.
type RotationPolicy interface {
	Valid(context.Context, ConversationSwitchState, ConversationSwitchItem, ConversationSwitchAutoFresh) bool
	Committed(ConversationSwitchBatch)
}

// Host is what the switch book asks of the assistant root beyond platform.Base, platform.Routes, and its
// construction-time collaborators (docs/server/architecture.md "The assistant root package"). kernel/assembly
// implements it with narrow root callbacks.
type Host interface {
	platform.Base
	platform.Routes

	// AccessibleConversationOnMachine checks caller access, searching configured machines when none is named.
	AccessibleConversationOnMachine(ctx context.Context, machine string, self string, id string) (proto.Session, error)
	// DirectionMachine is Service.directionMachineNow: the computer hosting conversation id, by the settings as they are.
	DirectionMachine(ctx context.Context, id string) string
	// KnownSpace is Service.knownSpace: the conversation space of the tool's caller.
	KnownSpace(ctx context.Context, self string) (string, error)
	// LimitFallbackStatus holds busy quota switches before a live or resume pick can commit.
	LimitFallbackStatus(context.Context, ConversationSwitchItem, proto.Session, ConversationSwitchFallback) (valid, held bool)
	// MachineID is the assistant's own machine (its settings' MachineID), where a switch looks for a conversation no
	// machine was named for.
	MachineID(ctx context.Context) string
}

// Policy settles automatic batches on a private snapshot after the session steps.
// It reports whether it changed the snapshot.
type Policy func(context.Context, *ConversationSwitchState, time.Time) bool

// Component coordinates batch progress and schedules background checks.
type Component struct {
	host                 Host
	sameMachine          func(a, b string) bool
	policies             []Policy
	autoFreshOf          func() RotationPolicy
	modelsOf             func() SwitchModels
	switchesOf           func() ConversationSwitch
	outboundOf           func() OutboundConfirmer
	observerOf           func() ExecutionObserver
	historyOf            func() HistoryWaker
	pendingCleared       func(ctx context.Context, id string)
	conversationSwitches conversationSwitchBook
	followHandoffs       FollowHandoffs
}

// FollowHandoffs is the failed follow-defaults handoff cooldown book owned by the switch component.
func (c *Component) FollowHandoffs() *FollowHandoffs { return &c.followHandoffs }

// BatchOwnsOperation reports whether any durable batch in the switch book owns operation for machine/id.
func (c *Component) BatchOwnsOperation(ctx context.Context, machine, id, operation string) (bool, error) {
	if operation == "" {
		return false, nil
	}
	state, _, err := c.Load(ctx)
	if err != nil {
		return false, err
	}
	for _, batch := range state.Batches {
		for _, item := range batch.Items {
			if item.Machine == machine && item.ConversationID == id && item.OperationID == operation {
				return true, nil
			}
		}
	}
	return false, nil
}

// New constructs a switch book on h with its construction-time options (collaborators and policies).
func New(h Host, opts ...Option) *Component {
	return NewWithMachines(h, func(a, b string) bool { return a == b }, opts...)
}

// NewWithMachines lets the journal recognize a computer after its id changes.
// Keep the original item intact for receipt and version checks.
func NewWithMachines(h Host, sameMachine func(a, b string) bool, opts ...Option) *Component {
	c := &Component{host: h, sameMachine: sameMachine}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
