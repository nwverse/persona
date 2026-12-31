package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// The first publish after a start, before anything read the assistant's profile, keeps a pinned conversation its
// node no longer lists. The decoration keeps offline conversations only by a profile already read (it waits on no
// store), so the publish reads the profile before it decorates (#41936).
func TestFirstPublishKeepsAnOfflinePinnedConversation(t *testing.T) {
	st := new(g.Store)
	g.Put(t, st, settings.ProfileKey, map[string]any{"machine_id": "mac", "main": "conv-main",
		"pinned_conversations": []map[string]string{{"conversation_id": "pinned", "machine_id": "mac"}}})
	n := g.Inventory("mac", "chat")
	hub := &fleetCaptureHub{Node: n, notify: make(chan struct{}, 16)}
	s := assistant.New(assistant.Options{Store: func() assistant.Store { return st }, Hub: hub, Devices: n.Fleet()})
	t.Cleanup(s.Close)

	pushNodeSessions(t, s, n)
	hub.waitCount(t, 1)
	hub.mu.Lock()
	first := hub.lists[0]
	hub.mu.Unlock()
	for _, row := range first.Sessions {
		if row.SessionID == "pinned" && row.Status == proto.StatusOffline {
			return
		}
	}
	t.Fatalf("the first publish left out the pinned conversation its node no longer lists: %+v", first.Sessions)
}
