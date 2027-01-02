package larkhost

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TopicBindingForSession selects the group-topic key bound to exactly this persona conversation. Entries older than
// keep (a zero At is undated legacy state) are expired. A root message alias (om_…) and the real topic key (omt_…) of
// one binding share a chat and resolve to the canonical topic key. One conversation bound to several group chats or
// several distinct topics is ambiguous and fails closed instead of silently choosing a destination.
func TopicBindingForSession(sessions map[string]*assistantwire.ChatThread, machine, session string, now time.Time, keep time.Duration) (chatID, threadID string, ok bool) {
	if machine == "" || session == "" {
		return "", "", false
	}
	type binding struct{ chat, thread string }
	byChat := map[string][]binding{}
	for key, t := range sessions {
		if t == nil || t.Target.Kind != assistantwire.ChatPersona || t.Target.MachineID != machine || t.Target.SessionID != session {
			continue
		}
		if !t.At.IsZero() && now.Sub(t.At) > keep {
			continue
		}
		chat, thread, found := strings.Cut(key, "/")
		if !found || chat == "" || thread == "" || strings.Contains(thread, "/") ||
			strings.HasPrefix(chat, "v2:") ||
			chat != strings.TrimSpace(chat) || thread != strings.TrimSpace(thread) {
			continue
		}
		byChat[chat] = append(byChat[chat], binding{chat: chat, thread: thread})
	}
	if len(byChat) != 1 {
		return "", "", false // no binding, or the conversation is bound to more than one group chat
	}
	var keys []binding
	for _, list := range byChat {
		keys = list
	}
	var canonical, roots []binding
	for _, b := range keys {
		if strings.HasPrefix(b.thread, "om_") {
			roots = append(roots, b)
		} else {
			canonical = append(canonical, b)
		}
	}
	switch {
	case len(canonical) == 1 && len(roots) <= 1:
		return canonical[0].chat, canonical[0].thread, true // one real topic, at most its single root alias
	case len(canonical) == 1:
		return "", "", false // several root messages alongside a canonical topic: ambiguous extra topics
	case len(canonical) > 1:
		return "", "", false // several distinct topics in the same chat
	case len(roots) == 1:
		return roots[0].chat, roots[0].thread, true // legacy state with only a root-message key
	default:
		return "", "", false // several root aliases without a canonical topic: ambiguous
	}
}

// MirrorGroupAllowed says whether a group/topic mirror may be posted or retried against the live Feishu status. The
// hub lists the paired DM alongside groups; an explicit group target never selects the DM. A space-topic mirror also
// requires the group to still be bound to the captured space, so a rebind/unbind during the retry window stops delivery.
func MirrorGroupAllowed(st assistantwire.FeishuStatus, to assistantwire.LarkMirror) bool {
	chat := string(to.ThreadChatID)
	known := to.ThreadID != "" || st.OwnerChatID != "" || st.HomeChat == chat ||
		st.TopicTodoModes[chat].Valid() || st.TopicSpaces[chat] != ""
	if !to.Main && st.Ready && known && chat != "" &&
		to.ThreadChatID != st.OwnerChatID && slices.Contains(st.Chats, chat) {
		return to.TopicSpace == "" || strings.TrimSpace(st.TopicSpaces[chat]) == to.TopicSpace
	}
	return false
}
