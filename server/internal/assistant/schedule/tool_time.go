package schedule

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	toolDayLayout   = "2006-01-02"
	toolClockLayout = "2006-01-02 Mon 15:04"
)

// ReadToolTime reads a tool's due/remind value (YYYY-MM-DD, clock time, RFC 3339 or relative).
func ReadToolTime(v string, now time.Time, loc *time.Location) (time.Time, bool, error) {
	return tododir.ReadToolTime(v, now, loc, toolDayLayout, ParseWhen)
}

// SetToolDue applies a tool due value to a to-do edit ("" clears it).
func SetToolDue(e *db.TodoEdit, v string, now time.Time, loc *time.Location) error {
	at, day, set, err := tododir.ParseToolDue(v, now, loc, toolDayLayout, ParseWhen)
	if set {
		e.SetDue = true
	}
	if err == nil {
		e.DueAt, e.DueDate = at, day
	}
	return err
}

// SetToolRemind applies a tool remind value to a to-do edit ("" clears it).
func SetToolRemind(e *db.TodoEdit, v string, now time.Time, loc *time.Location) error {
	at, set, err := tododir.ParseToolRemind(v, now, loc, toolDayLayout, toolClockLayout, ParseWhen)
	if set {
		e.SetRemind = true
	}
	if err == nil {
		e.RemindAt = at
	}
	return err
}
