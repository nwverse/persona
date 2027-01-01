// Package views is the assistant's conversation cards and pages (docs/assistant/assistant-views.md,
// docs/assistant/dashboards.md): the view tools and their stored cards, the card actions and their delivery, the inline
// views a reply carries and the problems they tell the conversation's next message (view_errors.go), the pages
// (Dashboards: the page tool, their UI, events, taps, alerts, Overview cards, history and refresh) and the timeline's
// highlights and importance judge. It moved out of the root package as one component (#23800): it reaches the rest of
// the assistant only through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package views

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// PageRoutines is the page-routine collaborator consumed by views: routine identification and data-grant
// authorization, lifecycle notifications when a page is kept, removed, restored, deleted, or paused/resumed,
// schedule display metadata, and active-run lookup for manual refresh.
type PageRoutines interface {
	AccessChanged(ctx context.Context)
	Arm(ctx context.Context, id string, routineID string, now time.Time)
	BusyRun(ctx context.Context, id string, err error) (proto.Session, bool)
	Deleted(ctx context.Context, id string, routineID string)
	Grant(ctx context.Context, machine string, session string, id string, routinePage string, action string, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error)
	Of(ctx context.Context, machine string, session string) (string, string, bool, error)
	Removed(ctx context.Context, id string, routineID string)
	Restored(ctx context.Context, id string, routineID string)
	RoutineConversation(ctx context.Context, machine string, session string) (bool, error)
	Rule(ctx context.Context, id string, l i18n.Lang) string
	Times(ctx context.Context, id string) (time.Time, time.Time, time.Time, bool)
}

// ScheduleRefresh is the narrow schedule collaborator views uses to run and observe a watch page's manual refresh.
// *schedule.Component satisfies it directly.
type ScheduleRefresh interface {
	RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error)
	WaitTurnEndTracked(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool)
	LastTurnAPIError(ctx context.Context, machine string, sid string) string
}

// TimelineModels is the narrow models collaborator views uses for the timeline importance judge's client and cache
// fingerprint. *models.Component satisfies it directly.
type TimelineModels interface {
	PurposeModel(id string) *ai.Client
	ModelFingerprint(ctx context.Context, id string) (string, error)
}

// Host is what the views take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The assembly package's viewsHost implements it from typed root function ports.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	// AgentCallerSpace is Service.agentCallerSpace.
	AgentCallerSpace(ctx context.Context, machine string, self string) string
	// AssistantID is Service.id.
	AssistantID() string
	// BroadcastFeedItem is Service.broadcastFeedItem.
	BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem)
	// CanonicalMachine returns the machine ID used by the manager.
	CanonicalMachine(machine string) string
	// ConfirmOutboundOrErr is Service.confirmOutboundOrErr.
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	// ConversationAvailable is Service.conversationAvailable.
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// ConversationEvent is Service.conversationEvent.
	ConversationEvent(ctx context.Context, conversation string, ev any)
	// ConversationSpace is Service.conversationSpace.
	ConversationSpace(ctx context.Context, id string) (string, bool)
	// DenyMainRead is Service.denyMainRead.
	DenyMainRead(ctx context.Context, space string) bool
	// ExitRedacts is Service.exitRedacts.
	ExitRedacts(ctx context.Context, text string, sid string, space string) bool
	// GuestOf is Service.guestOf.
	GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error)
	// HandleModuleCardAction dispatches module-owned card actions (Health and owner-words progress); handled is false for regular cards.
	HandleModuleCardAction(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation string, key string, in wire.ViewActionInput) bool
	// IsBackgroundSupervisor reports whether session (or its attested fork base) is the background supervisor.
	IsBackgroundSupervisor(ctx context.Context, session string) bool
	// TimelineHistory returns the durable conversation history store with its enablement gate (nil when off).
	TimelineHistory(ctx context.Context) TimelineHistoryStore
	// MainChat is Service.mainChat.
	MainChat(ctx context.Context) (string, string)
	// OpenTaskPlansForSession is Service.openTaskPlansForSession.
	OpenTaskPlansForSession(ctx context.Context, session string) []time.Time
	// OutwardReader is Service.outwardReader.
	OutwardReader(ctx context.Context, machine string, session string) bool
	// PrepareOwnerSend fills model params and records owner-turn side effects (UserSpoke, approval detachment, and optional round preemption).
	PrepareOwnerSend(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error
	// PageRoutines returns the explicit page-routine collaborator (pageroutine.Component with request-scoped capture).
	PageRoutines() PageRoutines
	// PendingInteractionsForSession is Service.pendingInteractionsForSession.
	PendingInteractionsForSession(machine string, session string) []proto.Interaction
	// LogicalTimelinePage serves one logical-history page of the given conversation for the timeline tail scan;
	// hasMore reports whether another older page exists.
	LogicalTimelinePage(ctx context.Context, conversation *db.LogicalConversation, before *int, limit int) (items []proto.Item, hasMore bool, err error)
	// RedactedNotice is Service.redactedNotice.
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	// SameMachine is Service.sameMachine.
	SameMachine(a string, b string) bool
	// Schedule returns the narrow schedule collaborator for watch-page manual refresh (*schedule.Component).
	Schedule() ScheduleRefresh
	// SendOnce is Service.sendOnce.
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	// ShowInSidebar is Service.showInSidebar.
	ShowInSidebar(ctx context.Context, keys []string) error
	// StartingPageScope reports whether a starting conversation is outward or a scheduled routine while tools are listed.
	StartingPageScope(ctx context.Context, machine string, session string) (outward, routine, starting bool)
	// TimelineModels returns the narrow models collaborator for the timeline importance judge (*models.Component).
	TimelineModels() TimelineModels
	// ViewSettings returns the root's effective/last-good settings slice for dashboards, timeline highlights, and timezone.
	ViewSettings(ctx context.Context) SettingsView
}

// Component is the assistant's conversation cards, pages and timeline highlights, with the state that was the
// Service's.
type Component struct {
	host                      Host
	inlineFull                inlineFullBook              // views_inline.go: truncated replies whose full text was already scanned
	inlineReconcile           inlineReconcileState        // views_inline.go: coalesced working-session inline-view reconciles and bounded retries
	pages                     pagesRuntime                // pages_actions.go, pages_events.go: the pages' events, taps and turns (Dashboards)
	timelineImportanceChat    timelineImportanceChatModel // nil: purposeModel("timeline.importance"); tests may supply one
	timelineImportanceChatFP  string                      // valid only for the lifetime of the installed chat override
	timelineImportanceEvents  timelineHighlightsNotifications
	timelineImportanceWorkers timelineImportanceWorkerBook
	viewActions               viewActionWakeBook // view_actions.go: pending card actions waiting for their conversation
	viewEvents                viewNotifications  // views.go: only coalesced notifications; contents are stored first
	viewMemo                  viewMemo           // views.go: encoded cards for the feed snapshot, checked against the database
}

// New is the views component on h, its books empty as the Service's were.
func New(h Host) *Component {
	if h == nil {
		panic("views.New: nil Host")
	}
	return &Component{host: h}
}
