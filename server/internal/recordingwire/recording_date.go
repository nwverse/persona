package recordingwire

import (
	"strconv"
	"time"
)

// DateOnly returns the source civil date for imported minutes without a clock.
// The extension contract requires a timestamp, so a zero-length meeting at
// exactly UTC midnight carries a date. Native captures can start at midnight
// before the first audio arrives. A positive end also counts as timing evidence.
func (r *Recording) DateOnly() string {
	if r == nil || r.Writer == nil || r.Kind != RecordingMeeting || r.Duration != 0 ||
		r.StartedAt.IsZero() || r.EndedAt != nil && r.EndedAt.After(r.StartedAt) {
		return ""
	}
	at := r.StartedAt.UTC()
	if !at.Equal(at.Truncate(24 * time.Hour)) {
		return ""
	}
	return at.Format(time.DateOnly)
}

// StartLabel keeps a civil date independent of the reader's zone.
func (r *Recording) StartLabel(zone *time.Location) string {
	if date := r.DateOnly(); date != "" {
		return date
	}
	return r.StartedAt.In(zone).Format("2006-01-02 15:04")
}

// ListTime describes the available timing evidence in a recording list.
func (r *Recording) ListTime(zone *time.Location) string {
	if date := r.DateOnly(); date != "" {
		return date + " (time unknown)"
	}
	return r.StartLabel(zone) + " " + strconv.Itoa(int(r.Duration/60)) + "min"
}

// UseRecordingDate clears synthetic spans in legacy minutes without rewriting the archive.
func (m *Minutes) UseRecordingDate(r *Recording) bool {
	date := r.DateOnly()
	if date == "" {
		return false
	}
	m.When, m.Start, m.End = date, time.Time{}, time.Time{}
	return true
}
