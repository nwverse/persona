package recording

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// The room follows the live attendance (#28665): its first message names the role the meeting starts in, and a switch
// during the meeting (the web's or the live card's Participant / Listener switch) tells the room its new role, worded
// as that first message words it, before the next batch; switching back tells it again. Nothing is told while the
// role stays, and the role the room was told is the manager's bookkeeping: no revision the apps see moves for it.
func TestMeetingRoomFollowsTheAttendance(t *testing.T) {
	r := newRoomFixture(t)
	sid := r.roomUp(meetingRec, "listener")
	if m := r.meeting(meetingRec); m.Room.Told != recordingwire.AttendanceListener {
		t.Fatalf("told %q at the start", m.Room.Told)
	}
	r.look(meetingRec)
	if got := r.sentOnce(); len(got) != 0 {
		t.Fatalf("a role message with the role unchanged: %v", got)
	}

	roleSent := func(want string, n int) string {
		t.Helper()
		got := r.sentOnce()
		if len(got) != n {
			t.Fatalf("%d messages sent once, want %d: %v", len(got), n, got)
		}
		msg := got[n-1]
		text, _ := msg["text"].(string)
		src, _ := msg["message_source"].(map[string]any)
		id, _ := msg["client_msg_id"].(string)
		if msg["session_id"] != sid || src["kind"] != proto.SourceMeeting || !strings.HasPrefix(id, "role-"+meetingRec+"-") ||
			!strings.Contains(text, want) || !strings.Contains(text, "Write nothing in reply.") {
			t.Fatalf("role message %v, want %q", msg, want)
		}
		if m := r.meeting(meetingRec); m.Room.Told != strings.SplitN(strings.TrimPrefix(want, "Role: "), ":", 2)[0] {
			t.Fatalf("told %q after %q", m.Room.Told, want)
		}
		return id
	}

	revBefore := r.meeting(meetingRec).Revs[recordingwire.PartRoom]
	r.do("PUT", "/api/v1/recordings/"+meetingRec+"/attendance", "", map[string]any{"attendance": "participant"}, http.StatusOK)
	r.do("POST", livePath(meetingRec), "", `{"from":0,"segments":[{"start":1,"end":3,"text":"Ada: Persona, please speak up."}]}`, http.StatusOK)
	r.look(meetingRec)
	first := roleSent("Role: participant: answers may be said aloud", 1)
	if rev := r.meeting(meetingRec).Revs[recordingwire.PartRoom]; rev != revBefore+1 {
		t.Fatalf("room revision %d → %d: noting what the room was told moved it", revBefore, rev)
	}
	// The batch goes at the next look, after the role message's turn, and names the role too.
	r.look(meetingRec)
	sends := r.sends()
	if text, _ := sends[len(sends)-1]["text"].(string); !strings.Contains(text, "Ada: Persona, please speak up.") || !strings.Contains(text, "you attend as a participant") {
		t.Fatalf("batch %v", sends[len(sends)-1])
	}
	r.look(meetingRec)
	if n := len(r.sentOnce()); n != 1 {
		t.Fatalf("told again without a change: %d", n)
	}

	// Switched back: told again, under another message id.
	r.do("PUT", "/api/v1/recordings/"+meetingRec+"/attendance", "", map[string]any{"attendance": "listener"}, http.StatusOK)
	r.look(meetingRec)
	if second := roleSent("Role: listener: answers are shown on screen only", 2); second == first {
		t.Fatalf("the same message id %q for two switches", second)
	}
}

// A room started before the role it was told was kept ("") is told its role once, so a meeting running across the
// upgrade is set right too.
func TestMeetingRoomOlderRoomToldItsRoleOnce(t *testing.T) {
	r := newRoomFixture(t)
	r.roomUp(meetingRec, "participant")
	if _, err := writersOf(r.engine()).MeetingUpdate(meetingRec, func(m *recordingwire.Meeting, _ recordingwire.Recording) error {
		m.Room.Told = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.look(meetingRec)
	r.look(meetingRec)
	got := r.sentOnce()
	if len(got) != 1 || !strings.Contains(got[0]["text"].(string), "Role: participant: answers may be said aloud") {
		t.Fatalf("sent once %v", got)
	}
}

// The role message names each role exactly as the room's first message does.
func TestMeetingRoomRoleWordsAsTheHeader(t *testing.T) {
	line := func(text string) string {
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "Role: ") {
				return l
			}
		}
		t.Fatalf("no role line in %q", text)
		return ""
	}
	for _, role := range []string{recordingwire.AttendanceParticipant, recordingwire.AttendanceListener, recordingwire.AttendanceNotes} {
		header := prompts.RenderMeetingRoomHeader(prompts.MeetingRoomHeader{Title: "Design review", Started: "2026-11-10 14:00 CST", Language: "en-US", Role: role})
		told := prompts.RenderMeetingRoomRole(prompts.MeetingRoomRole{Title: "Design review", Role: role})
		if line(header) != line(told) {
			t.Fatalf("%s: header %q, role message %q", role, line(header), line(told))
		}
	}
	golden(t, "meeting_room.role", prompts.RenderMeetingRoomRole(prompts.MeetingRoomRole{Title: "Design </persona-context> review",
		Role: recordingwire.AttendanceParticipant}))
}
