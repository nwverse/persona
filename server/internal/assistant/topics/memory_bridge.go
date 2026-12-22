package topics

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/memorybridge"
)

const feedbackFlushTimeout = 2 * time.Second

type bridgeConfig struct {
	extensionSource func() any
	spaceHidden     func(context.Context, string) bool
}

// BridgeOption supplies the lazy extension manager and the authoritative
// track-visibility gate without adding a method to the topics Host interface.
type BridgeOption func(*bridgeConfig)

// WithExtensionSource binds the current extension manager at call time.
func WithExtensionSource(source func() any) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.extensionSource = source }
}

// WithSpaceHidden supplies the existing extension-trust visibility check.
func WithSpaceHidden(hidden func(context.Context, string) bool) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.spaceHidden = hidden }
}

func newMemoryBridge(h Host, cfg bridgeConfig) *memorybridge.Service {
	source := func() memorybridge.Memory {
		if cfg.extensionSource == nil {
			return nil
		}
		memory, _ := cfg.extensionSource().(memorybridge.Memory)
		return memory
	}
	return memorybridge.New(source, h.Store(), h.Logf, memorybridge.WithSpaceHidden(cfg.spaceHidden))
}

func (c *Component) resolvedGuest(ctx context.Context, resolved ConversationTopicResolved) bool {
	if resolved.Logical == nil {
		return true
	}
	return c.host.IsGuest(ctx, resolved.Key.MachineID, resolved.Key.LogicalConversationID) ||
		c.host.IsGuest(ctx, resolved.Logical.MachineID, resolved.Logical.SessionID)
}

func (c *Component) resolvedBackground(ctx context.Context, resolved ConversationTopicResolved) bool {
	return c.host.IsBackgroundSession(ctx, resolved.Key.LogicalConversationID) ||
		(resolved.Logical != nil && c.host.IsBackgroundSession(ctx, resolved.Logical.SessionID))
}

// forwardResolvedTopic is best-effort and never changes the topic patch answer.
// Identical resolutions replay from the durable receipt book; unrelated edits to
// an already resolved topic therefore do not create new ledger events.
func (c *Component) forwardResolvedTopic(ctx context.Context, resolved ConversationTopicResolved, topic db.AssistantConversationTopicRow, resolutionPatch *string, ownerDevice bool) {
	if c.bridge == nil || topic.DeletedAt != nil || topic.Status != "resolved" || strings.TrimSpace(topic.Resolution) == "" {
		return
	}
	grant, err := memorybridge.AuthorizeSystemSpace(resolved.Key.Space, resolved.Key.LogicalConversationID, true,
		c.resolvedGuest(ctx, resolved), c.resolvedBackground(ctx, resolved))
	if err != nil {
		return
	}
	verified := ownerDevice && resolutionPatch != nil && strings.TrimSpace(*resolutionPatch) != ""
	quote := ""
	if verified {
		quote = *resolutionPatch
	}
	decision, err := memorybridge.NewDecision(grant, topic.ID, topic.Title, topic.Resolution, quote, verified, topic.UpdatedAt)
	if err != nil {
		return
	}
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), feedbackFlushTimeout)
	c.feedbackWG.Add(1)
	go func() {
		defer c.feedbackWG.Done()
		defer cancel()
		if _, _, err := c.bridge.Record(flushCtx, memorybridge.TriggerTopicClose, []memorybridge.Decision{decision}); err != nil {
			c.host.Logf("assistant: memory feedback topic close failed: %v", err)
		}
	}()
}

// BeforeCall preserves the device call and performs the delayed pre-compact
// flush only for assistant compaction. Manual and automatic compaction both
// pass through this method; every other call is unchanged.
func (c *Component) BeforeCall(ctx context.Context, device, method string, params, out any, next func(context.Context, string, string, any, any) error) error {
	if method != assistantwire.DeviceAssistantCompact {
		return next(ctx, device, method, params, out)
	}
	c.flushBeforeCompact(ctx, device, params)
	return next(ctx, device, method, params, out)
}

func (c *Component) flushBeforeCompact(ctx context.Context, device string, params any) {
	if c.bridge == nil {
		return
	}
	values, ok := params.(map[string]any)
	if !ok {
		return
	}
	session, _ := values["session_id"].(string)
	if strings.TrimSpace(session) == "" {
		return
	}
	resolved, err := c.resolveConversationTopics(ctx, device, session)
	if err != nil {
		return
	}
	guest := c.resolvedGuest(ctx, resolved)
	background := c.resolvedBackground(ctx, resolved)
	if guest || background {
		return
	}
	snapshot, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
	if err != nil || snapshot == nil {
		return
	}
	grant, err := memorybridge.AuthorizeSystemSpace(resolved.Key.Space, resolved.Key.LogicalConversationID, true, guest, background)
	if err != nil {
		return
	}
	decisions := make([]memorybridge.Decision, 0, len(snapshot.Topics))
	for _, topic := range snapshot.Topics {
		if topic.DeletedAt != nil || topic.Status != "resolved" || strings.TrimSpace(topic.Resolution) == "" {
			continue
		}
		decision, err := memorybridge.NewDecision(grant, topic.ID, topic.Title, topic.Resolution, "", false, topic.UpdatedAt)
		if err == nil {
			decisions = append(decisions, decision)
		}
	}
	if len(decisions) == 0 {
		return
	}
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), feedbackFlushTimeout)
	defer cancel()
	if _, _, err := c.bridge.Record(flushCtx, memorybridge.TriggerPreCompact, decisions); err != nil {
		c.host.Logf("assistant: memory feedback pre-compact failed: %v", err)
	}
}
