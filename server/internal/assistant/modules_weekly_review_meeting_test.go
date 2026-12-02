package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestWeeklyReviewMeetingPort: the meeting is one of the owner's personal to-dos, due at the time picked; booking it
// again moves that to-do; cancelling deletes it; the quiet hours are Settings › To-dos'.
func TestWeeklyReviewMeetingPort(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	port := weeklyReviewPort{s: s}

	if _, _, ok := port.QuietHours(ctx); ok {
		t.Fatal("quiet hours while none are set")
	}
	setSettings(t, s, func(v *Settings) { v.TodosV2QuietHours = "22:00-07:30" })
	if start, end, ok := port.QuietHours(ctx); !ok || start != 22*60 || end != 7*60+30 {
		t.Fatalf("quiet hours %d %d %v", start, end, ok)
	}

	at := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	id, err := port.BookMeeting(ctx, "", "Weekly review meeting · week 49", "Persona walks you through your week.", at)
	if err != nil || id == "" {
		t.Fatalf("book: %q %v", id, err)
	}
	todo, ok := s.todoNow(string(id))
	if !ok || todo.DueAt == nil || !todo.DueAt.Equal(at) || todo.Title != "Weekly review meeting · week 49" || todo.DoneAt != nil {
		t.Fatalf("to-do %+v", todo)
	}
	read, _ := port.Todos(ctx)
	if i := indexOfWeeklyReviewTodo(read, id); i < 0 || !read[i].Due.Equal(at) {
		t.Fatalf("the review reads %+v", read)
	}

	later := at.Add(26 * time.Hour)
	if again, err := port.BookMeeting(ctx, id, "ignored", "ignored", later); err != nil || again != id {
		t.Fatalf("again: %q %v", again, err)
	}
	if todo, _ := s.todoNow(string(id)); !todo.DueAt.Equal(later) || todo.Title != "Weekly review meeting · week 49" {
		t.Fatalf("moved %+v", todo)
	}

	if err := port.CancelMeeting(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.todoNow(string(id)); ok {
		t.Fatal("the meeting's to-do stayed")
	}
	if err := port.CancelMeeting(ctx, id); err != nil {
		t.Fatalf("cancel twice: %v", err)
	}
	// A to-do that is gone or done is not moved: a new one is made.
	fresh, err := port.BookMeeting(ctx, id, "Weekly review meeting · week 49", "", later)
	if err != nil || fresh == id {
		t.Fatalf("after cancel: %q %v", fresh, err)
	}
}

func indexOfWeeklyReviewTodo(todos []modapi.WeeklyReviewTodo, id wireids.TodoID) int {
	for i, t := range todos {
		if t.ID == id {
			return i
		}
	}
	return -1
}

// TestWeeklyReviewPush: the review's push is the assistant's own, with the page a tap opens: quiet (P2) unless it
// alerts (P1), and keyed by the module's key, so two kinds of news about the same review are not one. Anything but an
// app path, or a push without a key, is refused before it reaches the hub.
func TestWeeklyReviewPush(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	port := weeklyReviewPort{s: newTestService(t, f)}
	ready := modapi.WeeklyReviewPush{Title: "Week 49 review is ready", Body: "Pick a time.", Link: "https://example.com/x", Key: "ready:2026-W49"}
	if err := port.Push(ctx, ready); err == nil {
		t.Fatal("a URL was pushed as a link")
	}
	ready.Link = "/reviews/2026-W49"
	if err := port.Push(ctx, modapi.WeeklyReviewPush{Title: ready.Title, Link: ready.Link}); err == nil {
		t.Fatal("a push without a key was sent")
	}
	if err := port.Push(ctx, ready); err != nil {
		t.Fatal(err)
	}
	missed := modapi.WeeklyReviewPush{Title: "Missed your review meeting", Link: ready.Link, Key: "missed:2026-W49", Alert: true}
	if err := port.Push(ctx, missed); err != nil {
		t.Fatal(err)
	}
	pushed := f.pushed()
	if len(pushed) != 2 || pushed[0].Link != "/reviews/2026-W49" || pushed[0].Title != "Week 49 review is ready" ||
		pushed[0].Kind != NotifyPush || pushed[0].Level != assistantwire.LevelP2 || pushed[1].Level != assistantwire.LevelP1 ||
		pushed[0].RelatedKey == pushed[1].RelatedKey {
		t.Fatalf("pushed %+v", pushed)
	}
}
