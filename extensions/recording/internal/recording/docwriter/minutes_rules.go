package docwriter

import "time"

// The rules of the host's recordingwire/rules.go that decide when minutes are made. The extension cannot import that package, so they are repeated here, and
// server/internal/modules/all/recording_minutes_rules_test.go holds both to the same answers.
const (
	minutesHubWait     = 45 * time.Minute // MinutesHubWait
	minutesMinCalendar = 5 * 60           // MinutesMinCalendar, seconds
)

// GetsMinutes: m gets minutes without being asked about it again (recordingwire.GetsMinutes). A recording that only
// overlaps a calendar item counts as a meeting from five minutes on.
func GetsMinutes(m *Meta) bool {
	if m.Kind == KindDay {
		return false
	}
	return m.Kind == KindMeeting || m.MinutesAsked || m.Meeting != nil && m.Duration >= minutesMinCalendar
}

// MinutesHeld: the minutes of st wait for its final transcript (recordingwire.TranscriptionHolds).
func MinutesHeld(st *RecordingState, now time.Time) bool {
	t := st.Transcription
	return t.hub() && !t.done() && !t.CompleteAt.IsZero() && now.Before(t.CompleteAt.Add(minutesHubWait))
}
