package modapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	PersonalTodosPath = assistantwire.PersonalTodosPath
	TodoRemindersJob  = "todo-reminders"
)

// TasksExperimentModules lists the opt-in modules that require the Tasks Kernel setting at manager startup.
func TasksExperimentModules() []string { return []string{"personal-todos"} }

// FullDeviceRequest reports whether the hub relayed a request with full device credentials. An omitted role is
// allowed for in-process callers, as on the legacy to-do routes.
func FullDeviceRequest(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == "" || role == "full"
}

// PersonalTodoPort lets the personal checklist use the canonical to-do ledger and its reminder and import workers.
type PersonalTodoPort interface {
	List(ctx context.Context) ([]PersonalTodo, error)
	Get(ctx context.Context, id PersonalTodoID) (PersonalTodo, error)
	Create(ctx context.Context, title, notes string, plan PersonalTodoPlan) (PersonalTodo, error)
	Edit(ctx context.Context, id PersonalTodoID, edit PersonalTodoEdit) (PersonalTodo, error)
	Delete(ctx context.Context, id PersonalTodoID) error
	Someday(ctx context.Context, id PersonalTodoID, until *time.Time) (PersonalTodo, error)
	ClearSomeday(ctx context.Context, id PersonalTodoID) (PersonalTodo, error)
	Restore(ctx context.Context, id PersonalTodoID) (PersonalTodo, error)
	ImportReminders(ctx context.Context, items []ImportedReminder) (ReminderImportResult, error)
	Location(ctx context.Context) *time.Location
	RunReminders(ctx context.Context) error
}

// PersonalTodoID is the same ID the legacy to-do API returns.
type PersonalTodoID = wireids.TodoID

// PersonalTodo is the individual checklist item. A historical item with task work can be read here and edited for
// scheduling, while its content and completion remain managed by the task.
type PersonalTodo struct {
	ID           PersonalTodoID `json:"id"`
	Title        string         `json:"title"`
	Notes        string         `json:"notes"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DoneAt       *time.Time     `json:"done_at,omitempty"`
	DueAt        *time.Time     `json:"due_at,omitempty"`
	DueDate      string         `json:"due_date,omitempty"`
	RemindAt     *time.Time     `json:"remind_at,omitempty"`
	RemindedAt   *time.Time     `json:"reminded_at,omitempty"`
	Priority     string         `json:"priority,omitempty"`
	SomedayUntil *time.Time     `json:"someday_until,omitempty"`
	RestoredAt   *time.Time     `json:"restored_at,omitempty"`
	ScheduleOnly bool           `json:"schedule_only,omitempty"`
}

// PersonalTodoPlan is the optional scheduling part of a write. Omitted fields keep their stored values. Null clears
// the reminder, or the due date when supplied as due_at or due_date.
type PersonalTodoPlan struct {
	DueAt    json.RawMessage `json:"due_at"`
	DueDate  json.RawMessage `json:"due_date"`
	RemindAt json.RawMessage `json:"remind_at"`
	Priority *string         `json:"priority"`
}

// PersonalTodoEdit changes the supplied fields of one item.
type PersonalTodoEdit struct {
	PersonalTodoPlan
	Title *string `json:"title"`
	Notes *string `json:"notes"`
	Done  *bool   `json:"done"`
}

// ReminderExternalID is the identifier Apple Reminders gives an item.
type ReminderExternalID string

// ImportedReminder is the shared request item for both Apple Reminders import routes.
type ImportedReminder struct {
	ExternalID ReminderExternalID `json:"external_id"`
	Title      string             `json:"title"`
	Notes      string             `json:"notes"`
	DueAt      json.RawMessage    `json:"due_at"`
	DueDate    json.RawMessage    `json:"due_date"`
}

// ReminderImportResult counts what happened to the items in one import batch.
type ReminderImportResult struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
}

var (
	ErrPersonalTodoNotFound    = errors.New("personal to-do not found")
	ErrPersonalTodoInvalid     = errors.New("invalid personal to-do input")
	ErrPersonalTodoConflict    = errors.New("personal to-do operation conflicts with its current state")
	ErrPersonalTodoUnavailable = errors.New("personal to-do ledger unavailable")
)
