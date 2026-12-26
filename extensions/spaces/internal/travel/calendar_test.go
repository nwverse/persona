package travel

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCalendarEscapingInstantsAndStableUID(t *testing.T) {
	f := makeTrip(t, "Europe/London")
	title := strings.Repeat("☕", 30) + ", tea; rail\\bus\r\nEND:VEVENT\r\nBEGIN:VALARM"
	id := f.add(t, "plan", title, map[string]any{"date": "2026-03-08", "start_time": "13:00", "end_time": "16:30", "end_zone": "Europe/Paris",
		"place": "Waterfront, pier; 1", "note": "Do not export this note", "cost": 493})
	f.add(t, "plan", "Market", map[string]any{"date": "2026-03-09", "allow_overlap": true})
	f.add(t, "plan", "Invalid", map[string]any{"date": "2026-03-09", "start_time": "08:00"})
	f.add(t, "plan", "Unknown", map[string]any{})
	f.add(t, "pack", "Private", map[string]any{})
	trip := f.open(t)
	part, err := trip.Calendar(fixed, 0, "")
	if err != nil || part.Events != 2 || part.Skipped != 2 || part.Next != 0 {
		t.Fatalf("export %+v %v", part, err)
	}
	for _, line := range strings.Split(part.Text, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) {
			t.Errorf("invalid folded line %q", line)
		}
	}
	body := strings.ReplaceAll(part.Text, "\r\n ", "")
	for _, want := range []string{"DTSTAMP:20260101T120000Z", "DTSTART:20260308T130000Z", "DTEND:20260308T153000Z",
		"DTSTART;VALUE=DATE:20260309", "TRANSP:TRANSPARENT", `LOCATION:Waterfront\, pier\; 1`, `\, tea\; rail\\bus\nEND:VEVENT\nBEGIN:VALARM`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	for _, excluded := range []string{"\r\nBEGIN:VALARM", "Do not export", "Private", "Unknown", "Invalid"} {
		if strings.Contains(body, excluded) {
			t.Errorf("unexpected %q", excluded)
		}
	}
	if strings.Count(body, "\r\nEND:VEVENT\r\n") != 2 || !strings.HasSuffix(body, "END:VCALENDAR\r\n") {
		t.Fatal("broken framing")
	}
	f.edit(t, id, map[string]any{"start_time": "12:00"})
	changed, err := f.open(t).Calendar(fixed, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	uid := func(s string) string {
		_, rest, _ := strings.Cut(s, "UID:")
		first, _, _ := strings.Cut(rest, "\r\n")
		return first
	}
	if uid(changed.Text) == "" || uid(changed.Text) != uid(part.Text) {
		t.Fatal("event ID changed after edit")
	}
}

func TestCalendarPagesCoverAllEventsAndRejectMixedRevisions(t *testing.T) {
	f := makeTrip(t, "UTC")
	for i := range 37 {
		f.add(t, "plan", strings.Repeat("X", 180), map[string]any{"date": "2026-03-07", "place": strings.Repeat("☂", 1000+i)})
	}
	trip := f.open(t)
	first, err := trip.Calendar(fixed, 0, "")
	if err != nil || first.Next <= 0 {
		t.Fatal(first.Next, err)
	}
	if _, err := trip.Calendar(fixed, first.Next, ""); !errors.Is(err, ErrPage) {
		t.Fatal("unguarded continuation")
	}
	count := 0
	seen := map[string]bool{}
	for part := first; ; {
		if len(part.Text) > calendarBytes || !strings.HasPrefix(part.Text, "BEGIN:VCALENDAR") || !strings.HasSuffix(part.Text, "END:VCALENDAR\r\n") {
			t.Fatal("broken export boundary")
		}
		for _, line := range strings.Split(strings.ReplaceAll(part.Text, "\r\n ", ""), "\r\n") {
			if !strings.HasPrefix(line, "UID:") {
				continue
			}
			if seen[line] {
				t.Fatal("duplicate UID")
			}
			seen[line] = true
		}
		count += part.Events
		if part.Next == 0 {
			break
		}
		part, err = trip.Calendar(fixed, part.Next, first.Revision)
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 37 || len(seen) != 37 {
		t.Fatal(count, len(seen))
	}
	f.add(t, "plan", "New", map[string]any{})
	if _, err := f.open(t).Calendar(fixed, first.Next, first.Revision); !errors.Is(err, ErrStale) {
		t.Fatal("mixed snapshots", err)
	}
}
