package meetingbot

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// What a meeting's uploads say about who was there (#28751): a meeting room is neither an attendee nor a participant,
// even when a join event named it before the platform's list said it is a room; someone only called or ringing is an
// attendee (as invited) but not a participant; whoever joined, by the platform's list or a join event, is both; the
// bot is neither. A session that resumes a capture keeps its participants.
func TestMeetingUploadParticipants(t *testing.T) {
	svc := NewService(&fakeHost{t: t, runCtx: t.Context()})
	sess := newSession(svc, nil, newFakeCapturePort(false), "123", "70001", "Weekly sync")
	sess.botOpenID = "ou_bot"
	sess.ingestPage(larkmeetingwire.EventsPage{Participants: []larkmeetingwire.ParticipantEvent{
		{Action: larkmeetingwire.ParticipantJoined, UserName: "Room 4F-12", OpenID: "ou_room", EventID: "e1"},
		{Action: larkmeetingwire.ParticipantJoined, UserName: "Dana", OpenID: "ou_dana", EventID: "e2"},
	}})
	sess.applyMeetingInfo(larkmeetingwire.MeetingInfo{Participants: []larkmeetingwire.MeetingParticipant{
		{UserName: "Ada", OpenID: "ou_ada", UserType: 1, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 100},
		{UserName: "Bo", OpenID: "ou_bo", UserType: 1, Status: larkmeetingwire.ParticipantStatusLeft, JoinTime: 120},
		{UserName: "Cy", OpenID: "ou_cy", UserType: 1, Status: larkmeetingwire.ParticipantStatusRinging},
		{UserName: "Room 4F-12", OpenID: "ou_room", UserType: larkmeetingwire.ParticipantUserRoom, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 90},
		{UserName: "Room 2B", OpenID: "ou_room2", UserType: larkmeetingwire.ParticipantUserRoom, Status: larkmeetingwire.ParticipantStatusCalling},
		{UserName: "Persona", OpenID: "ou_bot", UserType: 1, Status: larkmeetingwire.ParticipantStatusInMeeting, JoinTime: 80},
	}})
	sess.mu.Lock()
	u := sess.buildUploadLocked(time.Now(), true)
	sess.mu.Unlock()
	if u.Calendar == nil || !slices.Equal(u.Calendar.Attendees, []string{"Dana", "Ada", "Bo", "Cy"}) {
		t.Errorf("calendar %+v", u.Calendar)
	}
	if u.Capture == nil || !slices.Equal(u.Capture.Participants, []string{"Dana", "Ada", "Bo"}) {
		t.Errorf("participants %+v", u.Capture)
	}

	resumed := newSession(svc, nil, newFakeCapturePort(false), "123", "70001", "Weekly sync")
	resumed.mu.Lock()
	resumed.seedFromActiveLocked(recordingwire.ActiveCapture{ID: "r1", Revision: u.Revision, StartedAt: u.StartedAt,
		Calendar: u.Calendar, Capture: *u.Capture}, "ou_bot", "", "")
	again := resumed.buildUploadLocked(time.Now(), false)
	resumed.mu.Unlock()
	if !slices.Equal(again.Capture.Participants, []string{"Dana", "Ada", "Bo"}) {
		t.Errorf("resumed participants %q", again.Capture.Participants)
	}
}
