// Package urgentcall is the assistant's urgent calls (docs/assistant/urgent-call.md, #8734): the owner's settings and
// their routes, the urgent_call tool and the gates a matter must pass to ring, the ring through the hub's call.ring,
// what the phones report, and the loop that rings a missed matter once more, then pushes it and reminds. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported methods. The owner's
// "what counts as urgent" list in persona_settings is built from the settings tool's own types, so it stays in the
// root's urgent_call_rules.go.
//
//persona:layer application
package urgentcall

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ChannelSyncKind distinguishes the two chat-channel fan-out paths for urgent-call notifications.
// The zero value is invalid and ignored by host implementations.
type ChannelSyncKind struct{ kind uint8 }

var (
	// ChannelSyncCopied copies a matter that did not ring (fallback P0 push) to the chat channels.
	ChannelSyncCopied = ChannelSyncKind{kind: 1}
	// ChannelSyncPushed copies a call's P0 push (missed, declined, reminder, or failed ring) to the chat channels.
	ChannelSyncPushed = ChannelSyncKind{kind: 2}
)

// NoticeRedaction reports whether an urgent-call notice leaving a conversation was redacted and whether the space's
// track itself redacts all exits (when only the words redacted it, callers preserve the original title's matter key).
type NoticeRedaction struct{ mode uint8 }

var (
	NoticeUnredacted    = NoticeRedaction{mode: 0}
	NoticeWordRedacted  = NoticeRedaction{mode: 1}
	NoticeTrackRedacted = NoticeRedaction{mode: 2}
)

// NorthStarRecorder is the independent north-star collaborator (*northstar.Component) for recording call/notification
// outcomes. Nil is safe and acts as a no-op.
type NorthStarRecorder interface {
	RecordingNoted()
	RecordNotify(ctx context.Context, machine string, session string, missed string)
}

// ReviewCallLiveUpdater is the independent live-calls collaborator (livecalls.Component.ReviewCallLive) that updates a
// review meeting call's live presence on the answering device.
type ReviewCallLiveUpdater func(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time)

// Option configures independent construction-time collaborators on a Component.
type Option func(*Component)

// WithNorthStar wires the north-star recorder (*northstar.Component). Nil or a nil return is a safe no-op.
func WithNorthStar(fn func() NorthStarRecorder) Option {
	return func(c *Component) { c.northStarFn = fn }
}

// WithJustMeNow wires the meeting-book "just me" turn check (meetingbook.Hooks.JustMeNow). Nil defaults to false.
func WithJustMeNow(fn func(machine, session string) bool) Option {
	return func(c *Component) { c.justMeNowFn = fn }
}

// WithRinger wires the hub call ringer reader (hub.(CallRinger)). Nil or a nil return rings nothing.
func WithRinger(fn func() CallRinger) Option {
	return func(c *Component) { c.ringerFn = fn }
}

// WithReviewCallLive wires the live-calls review updater. Nil is a safe no-op.
func WithReviewCallLive(fn ReviewCallLiveUpdater) Option {
	return func(c *Component) { c.reviewCallLiveFn = fn }
}

// WithToolsChanged wires the hub notification when urgent-call enablement toggles the urgent_call tool. Nil is a no-op.
func WithToolsChanged(fn func()) Option {
	return func(c *Component) { c.toolsChangedFn = fn }
}

// Host is what urgent calls take from the rest of the assistant: the platform's base and routes, and what they ask of
// the other parts, each the root Service's member it names (docs/server/architecture.md "The assistant root package").
// The root's construction ports live in urgent_call_rules.go, and kernel/assembly implements this interface.
type Host interface {
	platform.Base
	platform.Routes

	// Presence reads live owner presence (at computer, in a meeting) and whether an inbox item was already handled.
	Presence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence
	// MainConversation is the assistant's machine and main conversation (Service.settings), which a test call rings for.
	MainConversation(ctx context.Context) (machine, conversation string)
	// PendingIx is Service.pendingIx: the card that is still waiting for an answer.
	PendingIx(id string) (proto.Interaction, bool)
	// PushResult is Service.pushResult, tagged with the urgent call's card source whatever ctx carries.
	PushResult(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	// RedactNotice checks whether title+body leaving conversation conv must be redacted for its space's exit policy.
	// When redacted, it returns the replacement title/body and whether redaction came from the track or only the words.
	RedactNotice(ctx context.Context, conv string, title string, body string) (string, string, NoticeRedaction)
	// SyncChannels fans out an urgent-call fallback copy or call push to chat channels.
	SyncChannels(kind ChannelSyncKind, machine string, session string, title string, body string)
	// WorkEvent is Service.workEvent.
	WorkEvent(machine string, session string, kind string, detail map[string]any)
}

// Component is urgent calls on a Host, with the state the Service held before the move: the loop's wake-up. A Service
// gets it at its first use through assembly.NewUrgentCall.
type Component struct {
	host             Host
	northStarFn      func() NorthStarRecorder
	justMeNowFn      func(machine, session string) bool
	ringerFn         func() CallRinger
	reviewCallLiveFn ReviewCallLiveUpdater
	toolsChangedFn   func()
	// urgentWake wakes Loop (urgent_call_loop.go): a call rang or a push-first escalation was scheduled.
	urgentWake chan struct{}
	// runtimeMu serializes persisted runtime state (outbound context packets, pending escalations, feedback streaks).
	runtimeMu sync.Mutex
	// settingsMu serializes CAS read-modify-write updates to assistant.urgent_call settings (R10).
	settingsMu sync.Mutex
	// observeMu protects the bounded in-memory retry queue for oncall cards whose initial observation hit a transient store error (MF-2).
	observeMu    sync.Mutex
	observeRetry []pendingObserveRetry
	// observeInFlight holds the keys of the claimed observation retries while they run (claimDueObserveRetries); a key
	// maps to true once another observation of its card got through meanwhile (clearObserveRetries).
	observeInFlight map[string]bool
}

// New is urgent calls on h, with the loop's wake-up the Service made in its New.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h, urgentWake: make(chan struct{}, 1)}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) northStarNoted() {
	if c.northStarFn != nil {
		if ns := c.northStarFn(); ns != nil {
			ns.RecordingNoted()
		}
	}
}

func (c *Component) recordNotify(ctx context.Context, machine, session, missed string) {
	if c.northStarFn != nil {
		if ns := c.northStarFn(); ns != nil {
			ns.RecordNotify(ctx, machine, session, missed)
		}
	}
}

func (c *Component) justMeNow(machine, session string) bool {
	if c.justMeNowFn == nil {
		return false
	}
	return c.justMeNowFn(machine, session)
}

func (c *Component) ringer() CallRinger {
	if c.ringerFn == nil {
		return nil
	}
	return c.ringerFn()
}

func (c *Component) reviewCallLive(ctx context.Context, call db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	if c.reviewCallLiveFn != nil {
		c.reviewCallLiveFn(ctx, call, state, device, now)
	}
}

func (c *Component) toolsChanged() {
	if c.toolsChangedFn != nil {
		c.toolsChangedFn()
	}
}
