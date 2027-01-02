package approvaldurable

import (
	"context"
	"fmt"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const defaultHistoryTimeout = 5 * time.Second

type collaborators struct {
	sourcesOf        func() SourceExecutor
	messagesOf       func() MessageExecutor
	cards            *cardbook.Book
	journalOf        func() (JournalSteps, JournalPort)
	hubBridgeOf      func() HubSettingBridge
	tellResolvedFn   func(assistantwire.FleetResolved)
	waitingWindowOf  func() time.Duration
	historyTimeoutOf func() time.Duration
}

// WithCollaborators wires independent collaborators and dynamic timing/hub providers onto Component without routing
// them through Host. Nil or nil-returning collaborators fail closed.
func WithCollaborators(
	sourcesOf func() SourceExecutor,
	messagesOf func() MessageExecutor,
	cards *cardbook.Book,
	journalOf func() (JournalSteps, JournalPort),
	hubBridgeOf func() HubSettingBridge,
	tellResolved func(assistantwire.FleetResolved),
	waitingWindowOf func() time.Duration,
	historyTimeoutOf func() time.Duration,
) Option {
	return func(c *Component) {
		c.sourcesOf, c.messagesOf, c.cards = sourcesOf, messagesOf, cards
		c.journalOf, c.hubBridgeOf, c.tellResolvedFn = journalOf, hubBridgeOf, tellResolved
		c.waitingWindowOf, c.historyTimeoutOf = waitingWindowOf, historyTimeoutOf
	}
}

func (c *Component) historyTimeout() time.Duration {
	if c.historyTimeoutOf != nil {
		if d := c.historyTimeoutOf(); d > 0 {
			return d
		}
	}
	return defaultHistoryTimeout
}

func (c *Component) approvalWaitingWindow() time.Duration {
	if c.waitingWindowOf != nil {
		if d := c.waitingWindowOf(); d > 0 {
			return d
		}
	}
	return 0
}

func (c *Component) hubBridge() HubSettingBridge {
	if c.hubBridgeOf == nil {
		return nil
	}
	return c.hubBridgeOf()
}

func (c *Component) livePreparedCreatedAt(id string) (time.Time, bool) {
	if c.cards == nil {
		return time.Time{}, false
	}
	return c.cards.LivePreparedCreatedAt(id)
}

func (c *Component) tellResolved(done assistantwire.FleetResolved) {
	if c.tellResolvedFn != nil {
		c.tellResolvedFn(done)
	}
}

func (c *Component) journal() (JournalSteps, JournalPort) {
	if c.journalOf == nil {
		return nil, nil
	}
	return c.journalOf()
}

func (c *Component) executeExternalSources(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if c.sourcesOf == nil {
		return "", fmt.Errorf("%w: external sources executor is unavailable", approvalops.ErrNotApplied)
	}
	src := c.sourcesOf()
	if src == nil {
		return "", fmt.Errorf("%w: external sources executor is unavailable", approvalops.ErrNotApplied)
	}
	return src.ExecuteDurable(ctx, d, r)
}

func (c *Component) executeMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if c.messagesOf == nil {
		return "", fmt.Errorf("%w: message send executor is unavailable", approvalops.ErrNotApplied)
	}
	msg := c.messagesOf()
	if msg == nil {
		return "", fmt.Errorf("%w: message send executor is unavailable", approvalops.ErrNotApplied)
	}
	return msg.ExecuteMessageSend(ctx, d, r)
}

func (c *Component) discardMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	if c.messagesOf == nil {
		return
	}
	if msg := c.messagesOf(); msg != nil {
		msg.DiscardMessageSend(ctx, d, status)
	}
}
