// Package approvaldurable is the assistant's durable prepared approvals (#21461,
// docs/assistant/approval-clarification.md): a prepared card's durable descriptor, saved in prepared_approvals before
// the card shows, so that the owner's answer can still be carried out after the manager restarts; the executors that
// carry an answer out, by the descriptor's family; the claim before the one execution and the row's end after it; the
// restart's read and rehydration of a card that still waits, its end when it cannot come back, and the fail-closed
// reconcile of an execution a restart interrupted; and the descriptors of the assistant's own settings (one of its own
// or a batch of them, one the hub keeps). It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host and wired collaborators, and the root reaches it only through its exported names. A file or function a comment
// here names without a package is the root's unless this package declares it.
//
//persona:layer application
package approvaldurable

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the durable approvals ask of the assistant root beyond platform.Base and their construction-time
// collaborators (docs/server/architecture.md "The assistant root package"). approvaldurable_wire.go implements it.
type Host interface {
	platform.Base

	// PrepareOwnSetting validates and re-prepares the own-setting change at the current state. Missing or inapplicable
	// yields empty proposal/digest and a nil apply with no error.
	PrepareOwnSetting(ctx context.Context, call assistantwire.ToolCall, action, key string, value json.RawMessage, lang string) (proposal, digest string, apply func(context.Context) (string, error), err error)
	// BatchSettingsHooks are the settings tool's hooks for a batch of own settings.
	BatchSettingsHooks(call assistantwire.ToolCall) settings.BatchHooks
	// SaveBinding persists a repository-add binding and returns its view text.
	SaveBinding(ctx context.Context, meta json.RawMessage) (text string, duplicate bool, err error)
	// RecordEndOccurrenceStrictBy writes the strict history end for occurrence ix.
	RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, kept *proto.Resolution) error
}

// SourceExecutor executes an external-sources durable approval.
type SourceExecutor interface {
	ExecuteDurable(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
}

// MessageExecutor executes and discards message-send durable approvals.
type MessageExecutor interface {
	ExecuteMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
	DiscardMessageSend(ctx context.Context, d approvalops.Durable, status string)
}

// HubSettingBridge applies or discards hub-retained prepared settings across manager restarts.
type HubSettingBridge interface {
	ApplyHubSetting(ctx context.Context, interactionID string, r proto.Resolution) (string, error)
	DiscardHubSetting(ctx context.Context, interactionID, status string)
}

// DiscardRecorder records a card discard for notification bookkeeping.
type DiscardRecorder interface {
	RecordCardDiscarded(actionID, status string)
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// Component is the durable approvals: the executors by family, which a Service gets at their first use (the root's
// approvaldurable_wire.go).
type Component struct {
	host Host
	collaborators
	preparedExec  preparedExecutorBook
	sendFacts     sendFactCoordinator
	coord         coordinationState
	composingMu   sync.Mutex
	composing     map[string]time.Time
	originLocksMu sync.Mutex
	originLocks   map[string]*originLockEntry
}

// New is the durable approvals on h configured with opts.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
