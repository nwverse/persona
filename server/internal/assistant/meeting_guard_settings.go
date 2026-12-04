package assistant

import (
	"github.com/nwverse/persona/server/internal/i18n"
)

// The owner's reminders while a meeting records (#22603, docs/assistant/meeting-minutes.md "Reminders while a meeting
// records"): hub transcription bills by the second, and a meeting nobody ended (its recorder out of reach, or simply
// forgotten) billed hours of room noise. The recording module reminds after quiet minutes with no speech and at the
// limit of recording, and with the auto-end on ends a quiet meeting whose reminder nobody answered. Decided with the
// owner: reminders on by default, the auto-end off. A calendar-matched meeting is reminded at the limit too: calendar
// items carry no end yet (a follow-up reminds at its end plus 30 minutes once they do).

// The defaults and bounds, in minutes; 0 turns a reminder off.
const (
	defaultMeetingQuietMinutes = 20
	defaultMeetingLimitMinutes = 180
	minMeetingQuietMinutes     = 5
	maxMeetingQuietMinutes     = 240
	minMeetingLimitMinutes     = 30
	maxMeetingLimitMinutes     = 720
)

// codeBadMeetingGuard: a reminder's minutes are out of bounds.
const codeBadMeetingGuard = "bad_meeting_guard"

func meetingQuietMinutesOf(v Settings) int {
	if m := v.MeetingQuietMinutes; m != nil && meetingMinutesOK(*m, minMeetingQuietMinutes, maxMeetingQuietMinutes) {
		return *m
	}
	return defaultMeetingQuietMinutes
}

func meetingLimitMinutesOf(v Settings) int {
	if m := v.MeetingLimitMinutes; m != nil && meetingMinutesOK(*m, minMeetingLimitMinutes, maxMeetingLimitMinutes) {
		return *m
	}
	return defaultMeetingLimitMinutes
}

func meetingQuietAutoEndOf(v Settings) bool {
	return v.MeetingQuietAutoEnd != nil && *v.MeetingQuietAutoEnd
}

// meetingMinutesOK: m is 0 (off) or within [lo, hi].
func meetingMinutesOK(m, lo, hi int) bool { return m == 0 || m >= lo && m <= hi }

// checkMeetingGuard refuses a PUT whose reminder minutes are out of bounds.
func checkMeetingGuard(in Settings) error {
	if m := in.MeetingQuietMinutes; m != nil && !meetingMinutesOK(*m, minMeetingQuietMinutes, maxMeetingQuietMinutes) {
		return i18n.Err("assistant-meeting.bad_quiet_minutes", i18n.Args{"min": minMeetingQuietMinutes, "max": maxMeetingQuietMinutes})
	}
	if m := in.MeetingLimitMinutes; m != nil && !meetingMinutesOK(*m, minMeetingLimitMinutes, maxMeetingLimitMinutes) {
		return i18n.Err("assistant-meeting.bad_limit_minutes", i18n.Args{"min": minMeetingLimitMinutes, "max": maxMeetingLimitMinutes})
	}
	return nil
}

// putMeetingGuard writes what the PUT says of the reminders into v.
func putMeetingGuard(v *Settings, in Settings) {
	if in.MeetingQuietMinutes != nil {
		v.MeetingQuietMinutes = in.MeetingQuietMinutes
	}
	if in.MeetingLimitMinutes != nil {
		v.MeetingLimitMinutes = in.MeetingLimitMinutes
	}
	if in.MeetingQuietAutoEnd != nil {
		v.MeetingQuietAutoEnd = in.MeetingQuietAutoEnd
	}
}
