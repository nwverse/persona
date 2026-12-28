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
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host supplies the assistant services used by urgent calls.
// urgent_call_rules.go supplies the callbacks for kernel/assembly/urgentcall.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Routes

	// Presence reads live owner presence (at computer, in a meeting) and whether an inbox item was already handled.
	Presence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence
	// ChannelsCopied forwards a notification to chat channels without ringing.
	ChannelsCopied(machine string, session string, title string, body string)
	// ChannelsPushed forwards a call notification to chat channels.
	ChannelsPushed(machine string, session string, title string, body string)
	// ExitRedacts reports whether the caller must replace outgoing text with a generic notice (Service.exitPolicy).
	ExitRedacts(ctx context.Context, text string, sid string, space string) bool
	JustMeNow(machine string, session string) bool
	// MainConversation is the assistant's machine and main conversation (Service.settings), which a test call rings
	// for.
	MainConversation(ctx context.Context) (machine, conversation string)
	// NorthStarNoted is the north star's RecordingNoted (northstar.Component).
	NorthStarNoted()
	// PendingIx returns the card still awaiting an answer.
	PendingIx(id string) (proto.Interaction, bool)
	// PushResult always tags the push with the urgent call's card source, regardless of ctx.
	PushResult(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	RecordNotify(ctx context.Context, machine string, session string, missed string)
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	// ReviewCallLive tracks newly answered calls with a device ID and removes
	// ended, declined or missed calls from the live list.
	ReviewCallLive(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time)
	// Ringer returns nil when the hub lacks call.ring.
	Ringer() CallRinger
	SelfSpace(ctx context.Context, self string) (string, bool)
	// ToolsChanged tells the hub the assistant's tools changed (urgent_call comes with the switch): it asks for them
	// again, and conversations the node starts from then on list them.
	ToolsChanged()
	// TrackRedacts reports whether the space requires redaction regardless of the text (Service.trackPolicy).
	TrackRedacts(ctx context.Context, space string) bool
	WorkEvent(machine string, session string, kind string, detail map[string]any)
}

// Component is urgent calls on a Host, with the state the Service held before the move: the loop's wake-up. A Service
// gets it at its first use through assembly.NewUrgentCall.
type Component struct {
	host Host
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
func New(h Host) *Component { return &Component{host: h, urgentWake: make(chan struct{}, 1)} }
