package assistantwire

import (
	"testing"

	"pgregory.net/rapid"
)

// MirrorGroupAllowed is the live authorization gate for group/topic mirrors and retries. The property test covers
// ready state, owner-DM exclusion, chat membership, legacy empty TopicSpace and matching/mismatching space bindings.
func TestMirrorGroupAllowedRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chats := []string{"oc_a", "oc_b", "oc_owner"}
		chat := rapid.SampledFrom(chats).Draw(t, "chat")
		ownerChat := rapid.SampledFrom([]string{"", "oc_owner"}).Draw(t, "owner_chat")
		ready := rapid.Bool().Draw(t, "ready")
		main := rapid.Bool().Draw(t, "main")
		threadID := rapid.SampledFrom([]string{"", "omt_1"}).Draw(t, "thread")
		topicSpace := rapid.SampledFrom([]string{"", "research", "other"}).Draw(t, "topic_space")
		statusSpace := rapid.SampledFrom([]string{"", "research", "other"}).Draw(t, "status_space")

		st := FeishuStatus{
			Ready:       ready,
			OwnerChatID: FeishuChatID(ownerChat),
			Chats:       []string{"oc_a", "oc_b"},
			TopicSpaces: map[string]string{},
		}
		if statusSpace != "" {
			st.TopicSpaces[chat] = statusSpace
		}
		to := LarkMirror{
			Main:         main,
			ThreadChatID: FeishuChatID(chat),
			ThreadID:     FeishuThreadID(threadID),
			TopicSpace:   topicSpace,
		}

		known := threadID != "" || st.OwnerChatID != "" || st.HomeChat == chat ||
			st.TopicTodoModes[chat].Valid() || st.TopicSpaces[chat] != ""
		want := !main && ready && known && chat != "" &&
			chat != ownerChat && containsString(st.Chats, chat) &&
			(topicSpace == "" || st.TopicSpaces[chat] == topicSpace)

		if got := MirrorGroupAllowed(st, to); got != want {
			t.Fatalf("MirrorGroupAllowed = %v, want %v (ready=%v main=%v chat=%q owner=%q thread=%q topicSpace=%q statusSpace=%q chats=%v)",
				got, want, ready, main, chat, ownerChat, threadID, topicSpace, statusSpace, st.Chats)
		}
	})
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
