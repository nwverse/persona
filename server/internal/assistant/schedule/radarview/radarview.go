// Package radarview renders schedule radar rows and owns the opaque alert identifiers and acknowledgement rules shared
// by the scheduler and the read-only snapshot. It has no store or service dependency.
//
//persona:layer library
package radarview

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Observations renders unresolved schedule failures as failed job rows. AddRadar supplies the visibility filter.
func Observations(failures []assistantwire.ScheduleRadarFailure, todo func(string) (assistantwire.ScheduleRadarTodo, bool),
	links assistantwire.ScheduleRadarLinks) []prompts.MatterObservation {
	out := make([]prompts.MatterObservation, 0, len(failures))
	for _, f := range failures {
		owner, origin, title := f.Owner, f.Owner, f.Title
		link := ""
		if f.TodoID != "" && todo != nil {
			if t, ok := todo(string(f.TodoID)); ok {
				if t.Done || t.FollowedUpAt != nil && t.FollowedUpAt.After(f.At) ||
					t.ResumedAt != nil && t.ResumedAt.After(f.At) ||
					t.ProgressAt != nil && t.ProgressAt.After(f.At) {
					continue
				}
				if t.Supervisor != "" {
					owner = t.Supervisor
				}
				if t.Origin != "" {
					origin = t.Origin
				}
				if t.Title != "" {
					title = t.Title
				}
				if links.Todo != nil {
					link = links.Todo(string(t.ID))
				}
			}
		}
		if link == "" && owner != "" && links.Conversation != nil {
			link = links.Conversation(string(f.MachineID), owner)
		}
		supervisor := owner
		if links.Name != nil {
			if name := links.Name(owner); name != "" {
				supervisor = name
			}
		}
		reason := fmt.Sprintf("%s; failed_at=%s; supervisor=%s; occurrences=%d", f.Reason,
			f.At.UTC().Format(time.RFC3339), supervisor, f.Count)
		kind := f.Kind
		if kind == "" {
			kind = assistantwire.RadarAlertFailure
		}
		reason += fmt.Sprintf("; task=%s; alert_id=%s:%d", f.TaskID, kind, f.At.Unix())
		if link != "" {
			reason += "; link=" + link
		}
		rowID := string(f.TodoID)
		if rowID == "" {
			rowID = string(f.TaskID)
		}
		out = append(out, prompts.MatterObservation{Kind: "job", ID: rowID, Owner: owner, Origin: origin,
			Title: title, State: "failed", Reason: reason, Since: f.At})
	}
	return out
}

// ParseAlertID decodes kind:unix-seconds, the opaque id rendered in a radar row.
func ParseAlertID(raw string) (assistantwire.RadarAlertKind, time.Time, bool) {
	kindText, seconds, ok := strings.Cut(strings.TrimSpace(raw), ":")
	kind := assistantwire.RadarAlertKind(kindText)
	if !ok || !kind.Valid() {
		return "", time.Time{}, false
	}
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || n <= 0 {
		return "", time.Time{}, false
	}
	return kind, time.Unix(n, 0).UTC(), true
}

// NewAck records who explicitly cleared which displayed occurrence and when.
func NewAck(occurrence, now time.Time, by, note string) *assistantwire.ScheduleRadarAck {
	ack := &assistantwire.ScheduleRadarAck{At: now.UTC(), AlertAt: occurrence.UTC(), By: strings.TrimSpace(by)}
	runes := []rune(strings.TrimSpace(note))
	if len(runes) > 300 {
		runes = runes[:300]
	}
	ack.Note = string(runes)
	return ack
}

// Acknowledged reports whether an occurrence at or before the explicit clear is suppressed.
func Acknowledged(ack *assistantwire.ScheduleRadarAck, at time.Time) bool {
	return ack != nil && !ack.At.IsZero() && at.Unix() <= ack.At.Unix()
}

// FailureReason maps raw provider and launcher errors to a stable, safe class.
func FailureReason(errorText string) string {
	text := strings.ToLower(errorText)
	switch {
	case strings.Contains(text, "502"), strings.Contains(text, "bad gateway"):
		return "upstream_502"
	case strings.Contains(text, "503"), strings.Contains(text, "service unavailable"):
		return "upstream_503"
	case strings.Contains(text, "504"), strings.Contains(text, "gateway timeout"):
		return "upstream_504"
	case strings.Contains(text, "timeout"), strings.Contains(text, "deadline exceeded"):
		return "timeout"
	case strings.Contains(text, "401"), strings.Contains(text, "unauthorized"), strings.Contains(text, "sign in"):
		return "authentication"
	case strings.Contains(text, "429"), strings.Contains(text, "rate limit"):
		return "rate_limited"
	default:
		return "execution_failed"
	}
}
