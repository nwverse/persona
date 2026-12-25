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
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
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

// Host supplies the assistant services used by conversation cards and pages.
// The implementation lives in kernel/assembly/views.go
// (docs/server/architecture.md "The assistant root package").
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	AgentCallerSpace(ctx context.Context, machine string, self string) string
	// AssistantID is Service.id.
	AssistantID() string
	BroadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem)
	// CanonicalMachine returns the machine ID used by the manager.
	CanonicalMachine(machine string) string
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	ConversationAvailable(ctx context.Context, machine string, id string) error
	ConversationEvent(ctx context.Context, conversation string, ev any)
	ConversationSpace(ctx context.Context, id string) (string, bool)
	DashboardsSetting(ctx context.Context) bool
	DenyMainRead(ctx context.Context, space string) bool
	DetachPendingApprovalsOnOwnerMessage(machine string, session string)
	ExitRedacts(ctx context.Context, text string, sid string, space string) bool
	GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error)
	// HealthCardAction is healthtell.Component.CardAction.
	HealthCardAction(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation string, key string, in wire.ViewActionInput)
	IsBackground(ctx context.Context, id string) bool
	IsTimelineImportanceEligible(ctx context.Context, machine string, sid string) bool
	LastTurnAPIError(ctx context.Context, machine string, sid string) string
	LoadHighlightItemMeta(ctx context.Context, machine string, session string, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary
	MainChat(ctx context.Context) (string, string)
	OpenTaskPlansForSession(ctx context.Context, session string) []time.Time
	OutwardReader(ctx context.Context, machine string, session string) bool
	OwnerInterjects(id string, params map[string]any)
	OwnerWordsProgress() modapi.OwnerWordsProgressPort
	// PageRoutines returns the explicit page-routine collaborator (pageroutine.Component with request-scoped capture).
	PageRoutines() PageRoutines
	PendingInteractionsForSession(machine string, session string) []proto.Interaction
	PushPageAlert(ctx context.Context, n assistantwire.Notification)
	ReadTimelineImportanceItems(ctx context.Context, machine string, sid string, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool)
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error)
	SameMachine(a string, b string) bool
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	SendOnce(ctx context.Context, machine string, params map[string]any) error
	ShowInSidebar(ctx context.Context, keys []string) error
	// StartingPageScope reports whether a starting conversation is outward or a scheduled routine while tools are listed.
	StartingPageScope(ctx context.Context, machine string, session string) (outward, routine, starting bool)
	SupervisionHoldKey(ctx context.Context, self string) string
	TimelineHighlightsEnabled(ctx context.Context) bool
	TimelineImportanceFingerprint(ctx context.Context) (string, error)
	TimelineImportancePurposeModel() *ai.Client
	UserSpoke(ctx context.Context, r assistantwire.SessionRef)
	WaitTurnEndTracked(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool)
	ZoneName(ctx context.Context) string

	// The root's request, model-error and card-action rules the views apply as the rest of the assistant does.

	// InfoTagFailure is the root's infoTagFailure: why a model call failed, never the text.
	InfoTagFailure(err error) string
	// ModelPaused is the root's modelPaused: the model's connection is held; quota: its quota is used up.
	ModelPaused(err error) (paused, quota bool)
	// ViewActionRetryable is the root's viewActionRetryable: a card action's failed delivery is tried again, and the
	// words for what it waits on.
	ViewActionRetryable(l i18n.Lang, err error) (bool, string)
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
