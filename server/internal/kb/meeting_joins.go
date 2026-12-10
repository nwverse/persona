package kb

import (
	"strings"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting a connected app lists once per join (#28748). Feishu's meeting history keeps an entry each time someone
// joins: leaving and joining again, or joining from a second device, gives one meeting two `meetings` items, with ids
// and start times of their own. A recording carries one imported meeting, the one starting closest to it
// (writers.matchCalendar), and the Meetings list shows that one as the recording's row (#8872); the meeting's other
// entries would stay rows of their own beside it. The items carry no meeting number, so they cannot be told apart
// when they are imported without merging two meetings in a row that share a title. A recording can: it was running
// all along, so every entry of that title from that app starting within it is one of its joins.

// meetingJoins are the imported meetings among meetings (the stored `meetings` items) that List leaves out because a
// recording's row already stands for them: other entries of the meeting a recording carries as its imported meeting,
// from the same app (Source), with the same title, starting in the window the recording was matched in
// (recordingwire.InMatchWindow). A recurring meeting's other occurrences share the title, not the window, and stay; an
// entry a recording carries as its own imported meeting is never one, so every recording keeps the row it stands for.
// Read from what is stored each time, so entries imported before this, or after the recording was matched, fold too.
// Keyed by stored ID (SafeID); nil when there are none.
func (e *Engine) meetingJoins(meetings []*Item) map[string]bool {
	var recs []*Recording
	carried := map[string]bool{}
	for _, r := range e.Store.Recordings() {
		if m := r.ImportedMeeting; m != nil && m.Kind == recordingwire.MeetingRefMeetings {
			recs = append(recs, r)
			carried[SafeID(string(m.ID))] = true
		}
	}
	if len(recs) == 0 {
		return nil
	}
	type meeting struct{ source, title string }
	byID := map[string]*Item{}
	same := map[meeting][]*Item{}
	for _, it := range meetings {
		byID[SafeID(it.ID)] = it
		k := meeting{it.Source, strings.TrimSpace(it.Title)}
		same[k] = append(same[k], it)
	}
	var joins map[string]bool
	for _, r := range recs {
		m, ok := byID[SafeID(string(r.ImportedMeeting.ID))]
		if !ok || strings.TrimSpace(m.Title) == "" {
			continue
		}
		for _, it := range same[meeting{m.Source, strings.TrimSpace(m.Title)}] {
			id := SafeID(it.ID)
			if carried[id] || it.At.IsZero() || !recordingwire.InMatchWindow(r, it.At) {
				continue
			}
			if joins == nil {
				joins = map[string]bool{}
			}
			joins[id] = true
		}
	}
	return joins
}
