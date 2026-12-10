package assistant

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The notifications log's side of the root package (notifications_log.go): the book the log shares with the
// follow-ups of a push nobody got (push_delivery_followup.go), the owner quotes (notify_decision_gate.go) and the
// snapshot's read (notified_snapshot.go); the entry the root's writers fill; and the narrow questions the log asks
// the rest of the package.

type notificationBook struct {
	mu                sync.Mutex
	loaded            bool
	items             []assistantwire.NotificationRecord
	ackedRuns         map[string]time.Time
	reopenedRuns      map[string]time.Time
	pendingFailures   map[string]pendingDeliveryFailure
	quotesLoaded      bool
	ownerQuotes       []consumedOwnerQuote
	followupTurns     map[string]*deliveryFollowupTurn
	feishuCopied      map[string]time.Time
	p0FallbackClaimed map[string]time.Time
	deliveryWG        sync.WaitGroup
	// view is the log as of its last change, for readers that must not wait on mu while a Postgres write holds it
	// (notified_snapshot.go). nil until the log has been read once.
	view   atomic.Pointer[notificationView]
	warmMu sync.Mutex
	warmCh chan struct{} // closed when the read that fills view is over; nil when none is under way
}

// notificationEntry is a notification as the root's writers know it; recordNotification writes it to the log.
type notificationEntry struct {
	id                   string
	pushID               assistantwire.PushID
	pushLevel            string
	kind                 assistantwire.NotificationKind
	source               string
	title                string
	body                 string
	at                   time.Time
	machineID            string
	sessionID            string
	conversationTitle    string
	todoID               string
	taskID               string
	taskTitle            string
	runID                string
	runStatus            assistantwire.NotificationRunStatus
	space                string
	spaceKnown           bool // space was told, not guessed: "" is then the main space (notified_snapshot.go)
	held                 bool
	heldReason           string
	deliverySuppressWake bool
	// deliveryFailed: the hub's push request itself failed, so nobody was told (deliveryReason says why).
	deliveryFailed bool
	deliveryReason string
	// needsOwner: a scheduled task's turn that asks the owner something, was cut off or is blocked; it starts unhandled
	// like a failed run (startingAck).
	needsOwner bool
}

// recordNotification appends a notify_user or scheduled-task push record to the durable log and broadcasts an update.
func (s *Service) recordNotification(ctx context.Context, in notificationEntry) {
	s.logNotification(ctx, assistantwire.NotificationRecord{
		ID: assistantwire.NotificationID(in.id), Kind: in.kind, Source: in.source, Title: in.title, Body: in.body, At: in.at,
		MachineID: wireids.MachineID(in.machineID), SessionID: wireids.SessionID(in.sessionID),
		ConversationTitle: in.conversationTitle, TodoID: wireids.TodoID(in.todoID),
		TaskID: assistantwire.ScheduledTaskID(in.taskID), TaskTitle: in.taskTitle,
		RunID: assistantwire.ScheduleRunID(in.runID), RunStatus: in.runStatus, Space: in.space, SpaceKnown: in.spaceKnown,
		Held: in.held, HeldReason: in.heldReason, PushID: in.pushID, PushLevel: in.pushLevel,
		DeliverySuppressWake: in.deliverySuppressWake, DeliveryFailed: in.deliveryFailed, DeliveryReason: in.deliveryReason,
	}, in.needsOwner)
}

// notificationsChanged tells the apps the log changed, so they read it again.
func (s *Service) notificationsChanged(ctx context.Context) {
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
}

// notificationTodo is the ID of the open to-do conversation session on machine works for (todoOfSession).
func (s *Service) notificationTodo(ctx context.Context, machine, session string) (string, bool) {
	t, ok := s.todoOfSession(ctx, machine, session)
	return t.ID, ok
}

// notificationMain is the owner's main conversation (Settings.Main), which the log calls by that name.
func (s *Service) notificationMain(ctx context.Context) string { return s.settings(ctx).Main }

// notificationSchedule is the schedule with its lock held, or an error when it cannot be read; the caller unlocks it.
func (s *Service) notificationSchedule(ctx context.Context) (*schedule.Schedule, error) {
	return s.schedule().LockedSchedule(ctx)
}
