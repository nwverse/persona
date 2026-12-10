package kb

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting the connected app lists once per join (#28748): the recording's row stands for every entry of that
// meeting, its other joins leave the meetings list; a recurring meeting's other occurrences, another meeting in the
// window, the same title from another app and entries outside the recording's window stay; an entry a recording
// carries as its own imported meeting is never left out.
func TestMeetingJoins(t *testing.T) {
	e := goldenEngine(t, nil)
	at := func(h, m int) time.Time { return time.Date(2026, 11, 20, h, m, 0, 0, goldenZone) }
	joins := func() []string { return slices.Sorted(maps.Keys(e.meetingJoins(e.Store.Items(KindMeeting)))) }
	listed := func(tag string) []string {
		var ids []string
		for _, en := range e.List(KindMeeting, tag) {
			ids = append(ids, en.ID)
		}
		slices.Sort(ids)
		return ids
	}
	// One meeting joined at 10:00, joined again at 10:04 and from a second device at 10:30; around it, the same title a
	// week before, before the recording's window and after its end, another meeting and the same title in another app.
	for _, it := range []*Item{
		{Kind: KindMeeting, Source: "lark", ID: "join-1", Title: "Design review", At: at(10, 0), Tagging: Tagging{Tags: []string{"design"}}},
		{Kind: KindMeeting, Source: "lark", ID: "join-2", Title: " Design review ", At: at(10, 4), Tagging: Tagging{Tags: []string{"design"}}},
		{Kind: KindMeeting, Source: "lark", ID: "join-3", Title: "Design review", At: at(10, 30)},
		{Kind: KindMeeting, Source: "lark", ID: "last-week", Title: "Design review", At: at(10, 0).AddDate(0, 0, -7)},
		{Kind: KindMeeting, Source: "lark", ID: "earlier", Title: "Design review", At: at(9, 40)},
		{Kind: KindMeeting, Source: "lark", ID: "later", Title: "Design review", At: at(10, 46)},
		{Kind: KindMeeting, Source: "lark", ID: "other-meeting", Title: "Budget sync", At: at(10, 10)},
		{Kind: KindMeeting, Source: "another-app", ID: "other-app", Title: "Design review", At: at(10, 5)},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.meetingJoins(e.Store.Items(KindMeeting)); got != nil || len(listed("")) != 8 {
		t.Fatalf("no recording carries a meeting: joins %v, listed %v", got, listed(""))
	}
	carry := func(id string, start, end time.Time, meeting string) {
		t.Helper()
		w := extMinutesWrite(id, start, "# Design review\n\n- Kept the cap")
		w.EndedAt = end
		w.Meeting = &recordingwire.RecordingWriteMeeting{Kind: recordingwire.CalendarMeetings, ID: recordingwire.ItemID(meeting)}
		if _, err := e.PutExtensionRecording(w, "minutes-ext", end); err != nil {
			t.Fatal(err)
		}
		if r, _ := e.Store.Recording(id); r.ImportedMeeting == nil || string(r.ImportedMeeting.ID) != meeting {
			t.Fatalf("%s carries %+v", id, r.ImportedMeeting)
		}
	}
	// Recorded from 10:01 to 10:45 (its window from 9:46): the two other joins fold into its row.
	carry("55555555-5555-4555-8555-555555555555", at(10, 1), at(10, 45), "join-1")
	if got := joins(); !slices.Equal(got, []string{"join-2", "join-3"}) {
		t.Fatalf("joins %v, want join-2 and join-3", got)
	}
	if got := listed(""); !slices.Equal(got, []string{"earlier", "join-1", "last-week", "later", "other-app", "other-meeting"}) {
		t.Fatalf("the meetings list %v", got)
	}
	if got := listed("design"); !slices.Equal(got, []string{"join-1"}) {
		t.Fatalf("tagged design %v, want the one the recording carries", got)
	}
	// A second recording of the same meeting that carries the second join keeps it: each recording its own row.
	carry("66666666-6666-4666-8666-666666666666", at(10, 5), at(10, 40), "join-2")
	if got := joins(); !slices.Equal(got, []string{"join-3"}) {
		t.Fatalf("joins with join-2 carried %v, want join-3", got)
	}
	if got := listed(""); !slices.Equal(got, []string{"earlier", "join-1", "join-2", "last-week", "later", "other-app", "other-meeting"}) {
		t.Fatalf("the meetings list with join-2 carried %v", got)
	}
}
