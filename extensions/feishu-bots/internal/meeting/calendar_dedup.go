package meeting

import (
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// calendarDedupLookback covers the earliest possible join for an instance:
// auto-join only accepts events starting within 2 minutes, but old records and
// calendar/clock skew get a wider margin. A join later than this before StartAt
// cannot belong to this instance and is ignored for meeting-number matching.
const calendarDedupLookback = 30 * time.Minute

// calendarDedupGrace extends the instance window past its scheduled end so a
// long-running meeting whose calendar event already ended is still recognized
// as the same instance when its persisted record is loaded.
const calendarDedupGrace = 30 * time.Minute

// maxCalendarAutoAttempts bounds automatic re-joins for one calendar instance.
// The first join plus at most one recovery re-join after a possibly false end.
// Manual joins and explicit user re-joins are not counted here.
const maxCalendarAutoAttempts = 2

// calendarAttendanceIndex answers whether this bot already attended a calendar
// instance according to records persisted before the current process started.
// It never invents storage: it only reads MeetingRecords already in state.json.
type calendarAttendanceIndex struct {
	byEventID   map[string][]store.MeetingRecord
	byMeetingNo map[string][]store.MeetingRecord
}

func newCalendarAttendanceIndex(records []store.MeetingRecord) *calendarAttendanceIndex {
	idx := &calendarAttendanceIndex{
		byEventID:   map[string][]store.MeetingRecord{},
		byMeetingNo: map[string][]store.MeetingRecord{},
	}
	for _, rec := range records {
		// Failed join attempts (e.g. meeting not started yet) must stay retryable.
		if rec.Status == "failed" {
			continue
		}
		if id := strings.TrimSpace(rec.CalendarEventID); id != "" {
			idx.byEventID[id] = append(idx.byEventID[id], rec)
		}
		if no := feishu.ExtractMeetingNo(rec.MeetingNo); no != "" {
			idx.byMeetingNo[no] = append(idx.byMeetingNo[no], rec)
		}
	}
	return idx
}

// add records an in-process successful join so later iterations in the same
// scan and subsequent scans in this process dedup without waiting for a reload.
func (idx *calendarAttendanceIndex) add(rec store.MeetingRecord) {
	if rec.Status == "failed" {
		return
	}
	if id := strings.TrimSpace(rec.CalendarEventID); id != "" {
		idx.byEventID[id] = append(idx.byEventID[id], rec)
	}
	if no := feishu.ExtractMeetingNo(rec.MeetingNo); no != "" {
		idx.byMeetingNo[no] = append(idx.byMeetingNo[no], rec)
	}
}

// contains reports whether the calendar instance already has a successful join
// attempt for this bot. Matching always requires the persisted join time to fall
// inside the candidate instance's window, so a recurring series' next occurrence
// (same meeting number, later start) is never blocked by last week's record even
// when the calendar provider reuses one event_id across instances.
func (idx *calendarAttendanceIndex) contains(mt feishu.CalendarMeeting) bool {
	if idx == nil {
		return false
	}
	windowStart := mt.StartAt.Add(-calendarDedupLookback)
	windowEnd := mt.EndAt.Add(calendarDedupGrace)

	records := idx.byMeetingNo[feishu.ExtractMeetingNo(mt.MeetingNo)]
	if id := strings.TrimSpace(mt.EventID); id != "" {
		records = append(records, idx.byEventID[id]...)
	}

	seenIDs := map[string]struct{}{}
	attempts := 0
	legacyAmbiguous := false
	for _, rec := range records {
		// The same record can be indexed under both event_id and meeting number.
		if rec.ID != "" {
			if _, dup := seenIDs[rec.ID]; dup {
				continue
			}
			seenIDs[rec.ID] = struct{}{}
		}
		if rec.Status == "active" || rec.Status == "joining" {
			// Recovery owns the live session; never auto-join a second time. This
			// also holds for a long-running meeting whose calendar window expired.
			return true
		}
		if !rec.JoinedAt.IsZero() && (rec.JoinedAt.Before(windowStart) || rec.JoinedAt.After(windowEnd)) {
			continue
		}
		if rec.Status != "ended" {
			continue
		}
		if isDefinitiveEndReason(rec.EndReason) {
			// Explicit user leave, host-ended push, or a definitive API refusal
			// (bot removed / meeting gone): do not undo that outcome automatically.
			return true
		}
		if strings.TrimSpace(rec.CalendarEventID) == "" {
			// Records written by 0.1.10 and earlier carry no event_id and may be
			// several duplicate false-end records from one incident. Fold them into
			// a single legacy signal so the first fixed process still gets one
			// recovery join instead of being blocked by the old loop's history.
			legacyAmbiguous = true
			continue
		}
		// Newer records with an ambiguous end reason each count as one automatic
		// attempt; the cap prevents restart/version churn from rejoining forever.
		attempts++
	}
	if legacyAmbiguous {
		attempts++
	}
	return attempts >= maxCalendarAutoAttempts
}

// isDefinitiveEndReason reports whether an ended record reflects an explicit or
// high-confidence termination that auto-join must not reverse. Empty/unknown
// reasons are treated as possibly false and keep the bounded recovery path.
func isDefinitiveEndReason(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	switch {
	case r == "manual_leave":
		return true
	case strings.Contains(r, "meeting_ended_v1"):
		return true
	case strings.HasPrefix(r, "poll:api_error:http_404"),
		strings.Contains(r, "ended_text"):
		return true
	}
	// Codes classified as definitive in classifyMeetingEndedError (non-strict):
	// meeting/bot-not-in-meeting failures. Strict codes 20001/122001 stay ambiguous.
	for _, code := range []string{"121001", "121002", "121004", "121005", "121006", "121008", "131006"} {
		if strings.Contains(r, code) {
			return true
		}
	}
	return false
}
