package meeting

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// calendarOccurrence is the identity of one calendar instance for auto-join.
type calendarOccurrence struct {
	botID     string
	eventID   string
	meetingNo string
	startAt   time.Time
}

// calendarAutoAttemptLimit bounds automatic join requests for one instance,
// including the first successful/unknown outcome and one recovery re-join.
const calendarAutoAttemptLimit = 2

// calendarLegacyWindow matches MeetingRecords written by 0.1.10 and earlier,
// which carried neither calendar_event_id nor end_reason.
const calendarLegacyWindow = 30 * time.Minute

// calendarRecoveryMaxWait caps how long calendar scanning waits for an
// in-flight RecoverActiveMeetings pass. Recovery normally finishes quickly;
// this only guards against a stuck client callback blocking scans forever.
const calendarRecoveryMaxWait = 90 * time.Second

// autoJoinKey builds the durable ledger key. Event-id instances are keyed by
// event id + start time so a recurring series that reuses one event id still
// gets distinct entries; empty event ids fall back to meeting number + start.
func autoJoinKey(botID, eventID, meetingNo string, startAt time.Time) string {
	botID = strings.TrimSpace(botID)
	eventID = strings.TrimSpace(eventID)
	meetingNo = feishu.ExtractMeetingNo(meetingNo)
	startUnix := strconv.FormatInt(startAt.UTC().Unix(), 10)
	if eventID != "" {
		return botID + "|ev|" + eventID + "|" + startUnix
	}
	return botID + "|no|" + meetingNo + "|" + startUnix
}

func occurrenceFromCalendar(botID string, mt feishu.CalendarMeeting) calendarOccurrence {
	return calendarOccurrence{
		botID:     strings.TrimSpace(botID),
		eventID:   strings.TrimSpace(mt.EventID),
		meetingNo: feishu.ExtractMeetingNo(mt.MeetingNo),
		startAt:   mt.StartAt.UTC(),
	}
}

func occurrenceFromRecord(rec store.MeetingRecord) calendarOccurrence {
	start := rec.CalendarStartAt
	if start.IsZero() {
		start = rec.JoinedAt
	}
	return calendarOccurrence{
		botID:     strings.TrimSpace(rec.BotID),
		eventID:   strings.TrimSpace(rec.CalendarEventID),
		meetingNo: feishu.ExtractMeetingNo(rec.MeetingNo),
		startAt:   start.UTC(),
	}
}

// lookupAutoJoinRecord reads the ledger entry for an occurrence. When the
// calendar provider omits event_id but an earlier attempt stored one (or vice
// versa), the meeting-number + start-time identity is the fallback.
func (m *Manager) lookupAutoJoinRecord(occ calendarOccurrence) (store.AutoJoinRecord, bool) {
	if m.store == nil {
		return store.AutoJoinRecord{}, false
	}
	if rec, ok := m.store.GetAutoJoinRecord(autoJoinKey(occ.botID, occ.eventID, occ.meetingNo, occ.startAt)); ok {
		return rec, true
	}
	// Cross-identity fallback: same bot + meeting number + same start time.
	for _, rec := range m.store.ListAutoJoinRecords() {
		if rec.BotID != occ.botID || rec.MeetingNo != occ.meetingNo {
			continue
		}
		if rec.StartAt.Equal(occ.startAt) {
			return rec, true
		}
	}
	return store.AutoJoinRecord{}, false
}

// updateAutoJoinRecord applies mutate to the ledger entry for occ, creating a
// minimal entry when absent, and persists it. The returned error means the
// intent could not be durably recorded and callers must not perform the external
// action they were about to take.
func (m *Manager) updateAutoJoinRecord(occ calendarOccurrence, mutate func(*store.AutoJoinRecord)) error {
	if m.store == nil {
		return nil
	}
	key := autoJoinKey(occ.botID, occ.eventID, occ.meetingNo, occ.startAt)
	rec, ok := m.store.GetAutoJoinRecord(key)
	if !ok {
		// Reuse an entry found via the meeting-number/start-time fallback so a
		// provider changing event_id between scans does not fork the ledger.
		if existing, found := m.lookupAutoJoinRecord(occ); found {
			rec = existing
			key = existing.Key
		}
	}
	if rec.Key == "" {
		rec = store.AutoJoinRecord{
			Key:       key,
			BotID:     occ.botID,
			EventID:   occ.eventID,
			MeetingNo: occ.meetingNo,
			StartAt:   occ.startAt,
		}
	} else if strings.TrimSpace(rec.EventID) == "" && occ.eventID != "" {
		rec.EventID = occ.eventID
	}
	if mutate != nil {
		mutate(&rec)
	}
	// UpdatedAt is assigned by the store with the real clock. Avoid calling the
	// injected m.now here: a crash-point clock panic must not fire before the
	// intent record is durably written (the leave-before-API ordering).
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Time{}
	}
	return m.store.UpsertAutoJoinRecord(rec)
}

// autoJoinBlocked reports whether scanning must skip this calendar occurrence
// based on the durable ledger. It also folds legacy 0.1.10 MeetingRecords into
// one recovery attempt when no ledger entry exists.
func (m *Manager) autoJoinBlocked(occ calendarOccurrence) (bool, string) {
	if rec, ok := m.lookupAutoJoinRecord(occ); ok {
		if rec.Left {
			return true, "user_left"
		}
		if rec.DefinitiveEnd {
			return true, "definitive_end"
		}
		if rec.LastStatus == "active" {
			// The join already succeeded and the session map / recovery owns it.
			// Do not let a repeat scan consume another attempt or rewrite the
			// outcome as failed when the in-memory arbitration rejects it.
			return true, "already_active"
		}
		if rec.Attempts >= calendarAutoAttemptLimit {
			return true, "attempt_limit"
		}
		// A pending/unknown attempt without any end evidence means the bot may
		// already be in the meeting: do not re-issue a join after restart.
		if rec.Attempts > 0 && rec.LastStatus == "pending" {
			return true, "attempt_unknown"
		}
		return false, ""
	}
	// No ledger entry yet (e.g. first upgrade from 0.1.19 or earlier that had
	// MeetingRecord-based dedup). Reconstruct the durable decision from
	// MeetingRecords, then mirror it into the ledger so history eviction can no
	// longer reopen the instance.
	if rec, ok := m.meetingRecordFallback(occ); ok {
		switch {
		case rec.Status == "active" || rec.Status == "joining":
			_ = m.updateAutoJoinRecord(occ, func(l *store.AutoJoinRecord) {
				l.LastStatus = "active"
				l.Attempts = 1
			})
			return true, "active"
		case isDefinitiveEndReason(rec.EndReason):
			_ = m.updateAutoJoinRecord(occ, func(l *store.AutoJoinRecord) {
				l.DefinitiveEnd = true
				l.Left = rec.EndReason == "manual_leave"
				l.LastStatus = "ended"
				l.Attempts = 1
			})
			return true, "definitive_end"
		}
		// Ambiguous ended record: allow the single bounded recovery join, which
		// is also the legacy 0.1.10 behavior.
		_ = m.updateAutoJoinRecord(occ, func(l *store.AutoJoinRecord) {
			l.Attempts = 1
			l.LastStatus = "legacy_ended"
		})
		return false, ""
	}
	return false, ""
}

// meetingRecordFallback finds the MeetingRecord for this occurrence when the
// independent ledger has no entry. Event ids must match when both are present
// (different ids = a different occurrence, even with the same meeting number).
// When neither side has an event id, the join/start time must lie within the
// instance window; records far away belong to another occurrence.
func (m *Manager) meetingRecordFallback(occ calendarOccurrence) (store.MeetingRecord, bool) {
	if m.store == nil {
		return store.MeetingRecord{}, false
	}
	windowStart := occ.startAt.Add(-calendarLegacyWindow)
	windowEnd := occ.startAt.Add(calendarLegacyWindow)
	var best store.MeetingRecord
	found := false
	for _, rec := range m.store.ListMeetings(occ.botID) {
		if feishu.ExtractMeetingNo(rec.MeetingNo) != occ.meetingNo {
			continue
		}
		eid := strings.TrimSpace(rec.CalendarEventID)
		if eid != "" && occ.eventID != "" && eid != occ.eventID {
			continue
		}
		start := rec.CalendarStartAt
		if start.IsZero() {
			start = rec.JoinedAt
		}
		// Even when event ids match, a recurring series may reuse one id across
		// occurrences: the time window distinguishes them.
		if !start.IsZero() && (start.Before(windowStart) || start.After(windowEnd)) {
			continue
		}
		if !found || rec.JoinedAt.After(best.JoinedAt) {
			best = rec
			found = true
		}
	}
	return best, found
}

// noteJoinAttempt durably consumes one automatic join attempt before calling
// Feishu. Returns an error when the ledger cannot be persisted; callers must
// not issue the external request in that case.
func (m *Manager) noteJoinAttempt(occ calendarOccurrence) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.Attempts++
		rec.LastStatus = "pending"
	})
}

// rollbackJoinAttempt reverses the consumed attempt for an explicitly rejected
// request (a structured Feishu API error), which is known not to have joined.
func (m *Manager) rollbackJoinAttempt(occ calendarOccurrence) {
	_ = m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		if rec.Attempts > 0 {
			rec.Attempts--
		}
		rec.LastStatus = "failed"
	})
}

// markJoinOutcome records the known result of an automatic join.
func (m *Manager) markJoinOutcome(occ calendarOccurrence, status string) {
	_ = m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.LastStatus = status
	})
}

// markLeftIntent durably records a user leave before the leave API call.
func (m *Manager) markLeftIntent(occ calendarOccurrence) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.Left = true
		rec.DefinitiveEnd = true
		rec.LastStatus = "left"
	})
}

// markHostEnd records a host-ended push for the session's occurrence.
func (m *Manager) markHostEnd(occ calendarOccurrence) {
	_ = m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.DefinitiveEnd = true
		rec.LastStatus = "ended"
	})
}

// markFinalEnd records the end classification after a session finalizes.
func (m *Manager) markFinalEnd(occ calendarOccurrence, reason string) {
	definitive := isDefinitiveEndReason(reason) || reason == "manual_leave"
	_ = m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		if reason == "manual_leave" {
			rec.Left = true
		}
		rec.DefinitiveEnd = definitive
		if rec.Left {
			rec.LastStatus = "left"
		} else {
			rec.LastStatus = "ended"
		}
	})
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
	for _, code := range []string{"121001", "121002", "121004", "121005", "121006", "121008", "131006"} {
		if strings.Contains(r, code) {
			return true
		}
	}
	return false
}
