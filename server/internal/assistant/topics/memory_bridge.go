package topics

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/memorybridge"
)

const (
	feedbackFlushTimeout   = 2 * time.Second
	feedbackConcurrentMost = 4
)

type bridgeConfig struct {
	extensionSource   func() any
	spaceHidden       func(context.Context, string) bool
	spaceDomain       func(context.Context, string) string
	memoryCaller      func(context.Context, string, string) (string, []string)
	outwardReader     func(context.Context, string, string) bool
	logicalOf         func() *logicalhistory.Component
	modelsOf          func() *models.Component
	guestsOf          func() *meetingbook.Port
	assistantID       func() string
	defaultLauncher   func(context.Context) string
	todoOpen          func(context.Context, string) bool
	todoJourney       func(context.Context, string) (topicprogress.JourneyInput, error)
	todoViews         func(context.Context, []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection
	requestMachine    func(context.Context, string) string
	persistent        func(context.Context, string, string) bool
	recoverySpace     func(context.Context, assistantwire.ContextParams) (string, bool)
	backgroundSession func(context.Context, string) bool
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

// WithSpaceDomain supplies the track's authoritative profile domain.
func WithSpaceDomain(domain func(context.Context, string) string) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.spaceDomain = domain }
}

// WithMemoryCaller supplies the verified role and project bounds for a
// conversation. The root resolves both from session/task state, never request
// or model input.
func WithMemoryCaller(caller func(context.Context, string, string) (string, []string)) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.memoryCaller = caller }
}

// WithOutwardReader supplies the existing conversation sharing/outward-origin check.
func WithOutwardReader(outward func(context.Context, string, string) bool) BridgeOption {
	return func(cfg *bridgeConfig) { cfg.outwardReader = outward }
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
	return c.isGuest(ctx, resolved.Key.MachineID, resolved.Key.LogicalConversationID) ||
		c.isGuest(ctx, resolved.Logical.MachineID, resolved.Logical.SessionID)
}

func (c *Component) resolvedBackground(ctx context.Context, resolved ConversationTopicResolved) bool {
	if c.backgroundFn == nil {
		return true // fail closed for memory-bridge authorization until the root supplies the background check
	}
	return c.backgroundFn(ctx, resolved.Key.LogicalConversationID) ||
		(resolved.Logical != nil && c.backgroundFn(ctx, resolved.Logical.SessionID))
}

func (c *Component) resolvedDomain(ctx context.Context, space string) string {
	if c.spaceDomain == nil {
		return "unresolved" // fail closed until the root supplies the authoritative profile
	}
	return c.spaceDomain(ctx, space)
}

func (c *Component) memoryCallers(ctx context.Context, resolved ConversationTopicResolved) []memorybridge.Caller {
	if c.memoryCaller == nil {
		return nil
	}
	role, projects := c.memoryCaller(ctx, resolved.Key.MachineID, resolved.Key.LogicalConversationID)
	return []memorybridge.Caller{memorybridge.NewCaller(role, projects, nil)}
}

func (c *Component) resolvedOutward(ctx context.Context, resolved ConversationTopicResolved) bool {
	if c.outward == nil || resolved.Logical == nil {
		return true
	}
	return c.outward(ctx, resolved.Logical.MachineID, resolved.Logical.SessionID) ||
		c.outward(ctx, resolved.Key.MachineID, resolved.Key.LogicalConversationID)
}

// forwardResolvedTopic is best-effort and never changes the topic patch answer.
// Identical resolutions replay from the durable receipt book; unrelated edits to
// an already resolved topic therefore do not create new ledger events.
func (c *Component) forwardResolvedTopic(ctx context.Context, resolved ConversationTopicResolved, topic db.AssistantConversationTopicRow, resolutionPatch *string, ownerDevice bool) {
	if c.bridge == nil || topic.DeletedAt != nil || topic.Status != "resolved" || strings.TrimSpace(topic.Resolution) == "" {
		return
	}
	outward := c.resolvedOutward(ctx, resolved)
	grant, err := memorybridge.AuthorizeSystemSpace(resolved.Key.Space, c.resolvedDomain(ctx, resolved.Key.Space),
		resolved.Key.LogicalConversationID, true, c.resolvedGuest(ctx, resolved), c.resolvedBackground(ctx, resolved), outward, c.memoryCallers(ctx, resolved)...)
	if err != nil {
		return
	}
	verified := ownerDevice && !outward && resolutionPatch != nil && strings.TrimSpace(*resolutionPatch) != ""
	quote := ""
	if verified {
		quote = *resolutionPatch
	}
	decision, err := memorybridge.NewDecision(grant, topic.ID, topic.Title, topic.Resolution, quote, verified, topic.UpdatedAt)
	if err != nil {
		return
	}
	if c.feedbackSem == nil {
		return
	}
	select {
	case c.feedbackSem <- struct{}{}:
	default:
		c.host.Logf("assistant: memory feedback queue is full; the conclusion waits for pre-compact")
		return
	}
	runCtx := context.Background()
	if c.host != nil {
		if ctx := c.host.RunCtx(); ctx != nil {
			runCtx = ctx
		}
	}
	flushCtx, cancel := context.WithTimeout(runCtx, feedbackFlushTimeout)
	c.feedbackWG.Add(1)
	go func() {
		defer c.feedbackWG.Done()
		defer cancel()
		defer func() { <-c.feedbackSem }()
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
	outward := c.resolvedOutward(ctx, resolved)
	grant, err := memorybridge.AuthorizeSystemSpace(resolved.Key.Space, c.resolvedDomain(ctx, resolved.Key.Space),
		resolved.Key.LogicalConversationID, true, guest, background, outward, c.memoryCallers(ctx, resolved)...)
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
