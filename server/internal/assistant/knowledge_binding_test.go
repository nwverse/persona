package assistant

import (
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/proto"
)

// A direction record often has no project of its own while its conversation is bound to one.
func TestConversationMemoryUsesConversationProject(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	start := time.Now().UTC().Add(-time.Hour)
	editDirections(t, s, func(m map[string]*directionowner.Direction) {
		m["lead1"] = &directionowner.Direction{MachineID: "server", By: directionowner.ByUser, At: start, Name: "Platform"}
	})
	s.convSpaces.mu.Lock()
	s.convSpaces.learnLocked("lead1", "")
	s.convSpaces.mu.Unlock()
	h := knowledgeHost{s: s}
	check := func(project string, want time.Time) {
		t.Helper()
		machine, since, ok := h.MemoryBinding(t.Context(), "lead1", project)
		if ok != !want.IsZero() || ok && (machine != "server" || !since.Equal(want)) {
			t.Fatalf("send %q: %q %v %v, want %v", project, machine, since, ok, want)
		}
		if h.MemoryReadable(t.Context(), "lead1", project) != ok {
			t.Fatalf("recall %q differs from send", project)
		}
	}
	bind := func(project string, at time.Time) {
		t.Helper()
		if _, err := s.convProjects.Set(t.Context(), s.store(), "server", "lead1", project, "user", at); err != nil {
			t.Fatal(err)
		}
	}
	first, second, third := start.Add(10*time.Minute), start.Add(20*time.Minute), start.Add(30*time.Minute)
	bind("work", first)
	check("work", first)
	check("other", time.Time{})
	bind("other", second)
	check("work", time.Time{})
	check("other", second)
	bind("work", third) // the period under the other project stays out
	check("work", third)
	bind("", third)
	check("work", time.Time{})
	check("", time.Time{})
}
