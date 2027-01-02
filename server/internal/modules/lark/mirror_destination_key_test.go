package lark

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The native mirror dedup uuid includes the group/topic destination, so the same turn sent to the DM and to two
// topics produces distinct keys; a DM key (no thread IDs) keeps the historical digest bytes.
func TestMirrorKeyDistinguishesDestination(t *testing.T) {
	f := newFakeHub()
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", OwnerChatID: "oc_owner",
			Chats:    []string{"oc_g", "oc_g2"},
			Features: FeishuFeatures{Main: true, Sync: true, Pushes: true}}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return map[string]any{"message_id": "om_post"}, nil
	})
	s := newTestService(t, f)

	turn := assistantwire.LarkMirrorTurn{Asked: "q", Answer: "a", Turn: "t1"}
	ref := assistantwire.SessionRef{MachineID: "mac", SessionID: "s1"}
	dm := assistantwire.LarkMirror{SessionRef: ref, Main: true}
	s.layer.Mirror(t.Context(), dm, i18n.En, turn)

	topicA := assistantwire.LarkMirror{SessionRef: ref, ThreadChatID: "oc_g", ThreadID: "om_g"}
	s.layer.Mirror(t.Context(), topicA, i18n.En, turn)
	topicB := assistantwire.LarkMirror{SessionRef: ref, ThreadChatID: "oc_g2", ThreadID: "om_g2"}
	s.layer.Mirror(t.Context(), topicB, i18n.En, turn)

	posts := f.appParams(AppFeishu, FeishuPost)
	if len(posts) != 3 {
		t.Fatalf("posted %d cards, want 3: %+v", len(posts), posts)
	}
	var uuids [3]string
	for i, p := range posts {
		uuid, _ := p["uuid"].(string)
		if uuid == "" {
			t.Fatalf("post %d has no uuid: %+v", i, p)
		}
		uuids[i] = uuid
	}
	if uuids[0] == uuids[1] || uuids[1] == uuids[2] || uuids[0] == uuids[2] {
		t.Fatalf("DM/topic destinations share dedup keys: %v", uuids)
	}
}
