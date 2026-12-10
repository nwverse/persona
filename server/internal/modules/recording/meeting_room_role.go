package recording

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// roomRole tells recording id's ready room that its role changed since it was last told (#28665): the role its first
// message named holds in its conversation until then, so a room switched to participant during the meeting went on
// saying its answers show on screen only. The message (meeting/room_role) names the role as the header does, with
// message source meeting, sent once under the room part's revision (each switch raises it), so a role switched back
// and forth is told each time and a send whose answer was lost is not told twice. An ask goes first (the caller's gate,
// and the room's one-ask slot held while it sends); it waits while the room's turn runs (the busy check, on the
// room's row as rd has it, or read now when nil). When to look again; false when there is nothing to tell, or its
// sends keep failing (photoSendTries), so the batch may go: it is tried again at every look.
func (s *Recordings) roomRole(ctx context.Context, e *kb.Engine, id string, r recordingwire.Recording, now time.Time, rd *roomRead) (time.Time, bool) {
	room := r.Conv.Room
	role := r.AttendanceRole()
	if room.Told == role || role == recordingwire.AttendanceOff {
		return time.Time{}, false
	}
	target, verdict := s.attendeeCheckRead(ctx, recordingwire.SessionRef{MachineID: room.MachineID, SessionID: room.SessionID}, now, id, rd)
	switch verdict {
	case "":
	case attendeeBusy:
		return now.Add(feedBusyPoll), true
	default:
		return now.Add(feedRetry), true // its computer away: told once back
	}
	release, _, ok := s.room.take(id)
	if !ok {
		return now.Add(feedBusyPoll), true // an ask is on its way into the room
	}
	defer release()
	title := feedMeetingName(r, s.location(ctx))
	src := &proto.MessageSource{Kind: proto.SourceMeeting, Title: title}
	text := prompts.RenderMeetingRoomRole(prompts.MeetingRoomRole{Title: title, Role: role})
	msgID := fmt.Sprintf("role-%s-%d", id, r.Conv.Revs[recordingwire.PartRoom])
	sent, n := s.roomSendPhoto(ctx, target.ref, msgID, text, src, nil)
	switch {
	case sent:
		s.roomSet(e, id, func(rm *recordingwire.MeetingRoom) { rm.Told = role })
		return now.Add(feedBusyPoll), true // the batch after its turn
	case n < photoSendTries:
		return now.Add(feedRetry), true
	}
	return now.Add(feedRetry), false // given up on for now: the batch may go, the role is tried again first next time
}
