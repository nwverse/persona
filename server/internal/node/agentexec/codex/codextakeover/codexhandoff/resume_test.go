package codexhandoff

import (
	"testing"
	"time"
)

func TestUnconfirmedResumeProtectsOnlyItsThread(t *testing.T) {
	id := t.Name()
	t.Cleanup(func() { ClearUnconfirmed(id) })
	MarkUnconfirmed(id, time.Now())
	attempt := UnconfirmedResume(id)
	if !attempt.Pending() || UnconfirmedResume(id+"-other").Pending() {
		t.Fatal("a pending resume must block a second writer only on its own thread")
	}
	ClearUnconfirmed(id)
	if UnconfirmedResume(id).Pending() || !attempt.Pending() {
		t.Fatal("clearing a resume changed an earlier observation or left the thread blocked")
	}
	MarkUnconfirmed(id, time.Now().Add(-3*time.Minute))
	if UnconfirmedResume(id).Pending() {
		t.Fatal("an expired resume still blocks the thread")
	}
}
