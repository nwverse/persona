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
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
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

// LogicalHistory is the narrow logical-history collaborator views uses for logical timeline tail paging, canonical
// machine ids, and physical machine equivalence. *logicalhistory.Component satisfies it directly.
type LogicalHistory interface {
	Page(ctx context.Context, st ports.LogicalConversationStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error)
	CanonicalMachine(machine string) string
	PhysicalDevices() ports.Devices
}

// OutboundConfirmer asks the owner on the phone before a dashboard mutation leaves a privacy boundary.
// *outboundonce.Gate satisfies it directly.
type OutboundConfirmer interface {
	ConfirmTo(ctx context.Context, machine, self, targetMachine, targetSession string, newDescendant bool, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error)
}

var _ LogicalHistory = (*logicalhistory.Component)(nil)

// PageCallerGuard classifies whether a conversation is blocked from dashboard / web_publish tool visibility.
// The zero value means allowed; non-zero values name the exact refusal reason preserved by PageCallerOf.
type PageCallerGuard struct{ reason uint8 }

var (
	PageCallerAllowed              = PageCallerGuard{reason: 0}
	PageCallerGuest                = PageCallerGuard{reason: 1}
	PageCallerOutward              = PageCallerGuard{reason: 2}
	PageCallerBackgroundSupervisor = PageCallerGuard{reason: 3}
	PageCallerStartingRoutine      = PageCallerGuard{reason: 4}
)

// ModuleCardActionHandler dispatches module-owned card actions (Health and owner-words progress).
// Returning false leaves the card to the regular views action flow.
type ModuleCardActionHandler func(w http.ResponseWriter, r *http.Request, st ViewActionStore, conversation string, key string, in wire.ViewActionInput) bool

// Option configures construction-time collaborators and runtime readers on a Component.
type Option func(*Component)

// WithRuntimeConfig wires construction-time runtime readers and independent collaborators (manager id, page routines,
// schedule refresh, timeline models, durable history store, and module card-action dispatch) so they leave Host.
func WithRuntimeConfig(
	assistantID func() string,
	pageRoutines func() PageRoutines,
	schedule func() ScheduleRefresh,
	timelineModels func() TimelineModels,
	timelineHistory func(context.Context) TimelineHistoryStore,
	moduleCardAction ModuleCardActionHandler,
) Option {
	return func(c *Component) {
		c.assistantIDFn, c.pageRoutinesFn, c.scheduleFn = assistantID, pageRoutines, schedule
		c.timelineModelsFn, c.timelineHistoryFn, c.moduleCardActionFn = timelineModels, timelineHistory, moduleCardAction
	}
}

// Host is what the views take from the rest of the assistant: the platform's base, and the required page-policy
// authorization checks enforced at assembly construction time (docs/server/architecture.md "The assistant root
// package"). The assembly package's viewsHost implements it from typed root function ports; other collaborators
// (settings, conversation delivery/events, sidebar, caller space, routines, schedule, timeline, outbound gate) are
// wired through construction options.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup

	PageCallerBlock(ctx context.Context, machine string, session string, listing bool, full bool) PageCallerGuard
	PageOwnerSpaceHidden(ctx context.Context, callerSpace string, ownerRef string) bool
	RedactPageAlert(ctx context.Context, l i18n.Lang, ownerRef string, title string, body string) (string, string)
}

// Component is the assistant's conversation cards, pages and timeline highlights, with the state that was the
// Service's.
type Component struct {
	host                      Host
	assistantIDFn             func() string
	pageRoutinesFn            func() PageRoutines
	scheduleFn                func() ScheduleRefresh
	timelineModelsFn          func() TimelineModels
	timelineHistoryFn         func(context.Context) TimelineHistoryStore
	moduleCardActionFn        ModuleCardActionHandler
	logicalHistoryFn          func() LogicalHistory
	outboundGateFn            func() OutboundConfirmer
	pendingInteractionsFn     func(machine, session string) []proto.Interaction
	openTaskPlansFn           func(ctx context.Context, session string) []time.Time
	mainChatFn                func(ctx context.Context) (string, string)
	viewSettingsFn            func(ctx context.Context) SettingsView
	conversationAvailableFn   func(ctx context.Context, machine string, id string) error
	conversationEventFn       func(ctx context.Context, conversation string, ev any)
	prepareOwnerSendFn        func(ctx context.Context, machine string, conversation string, params map[string]any, lang i18n.Lang, preempt bool) error
	sendOnceFn                func(ctx context.Context, machine string, params map[string]any) error
	showInSidebarFn           func(ctx context.Context, keys []string) error
	agentCallerSpaceFn        func(ctx context.Context, machine string, self string) string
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
func New(h Host, opts ...Option) *Component {
	if h == nil {
		panic("views.New: nil Host")
	}
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
