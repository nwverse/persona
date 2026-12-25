package channelpace_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

func larkxTopLevelMessage(id, chatID string, kind channel.ChatKind) channel.Message {
	return channel.Message{
		ID:       id,
		ChatID:   chatID,
		ChatKind: kind,
		Thread:   chatID + ":" + id,
		Text:     "follow-up " + id,
	}
}

func foldScopeView() channel.View {
	return channel.View{ID: "larkx", Kind: channel.KindIM, Capabilities: channel.Capabilities{Threads: true}}
}

// routeSession mirrors the conversation channelroute picks for a message; an empty primary is the channel target.
func routeSession(t *testing.T, v channel.View, mode channel.ThreadMode, m channel.Message) string {
	t.Helper()
	if key := channelroute.For(v, mode).Keys(m).Primary(); key != "" {
		return key
	}
	return "m1"
}

func chatScopeRun(t *testing.T, v channel.View, m channel.Message, session string) *channel.Run {
	t.Helper()
	return &channel.Run{
		ID:        "run-" + m.ID,
		Channel:   "larkx",
		MachineID: "server",
		SessionID: session,
		ReplyTo:   m.ID,
		Ext:       m.PluginRunExt(v),
	}
}

// TestFoldRunsTopLevelFollowupSameConversation covers the three structured modes named in #40964: two top-level
// messages that route to one conversation fold into one run and one combined answer.
func TestFoldRunsTopLevelFollowupSameConversation(t *testing.T) {
	v := foldScopeView()
	for _, tc := range []struct {
		name string
		mode channel.ThreadMode
		chat string
		kind channel.ChatKind
	}{
		{"per_group_and_topic group", channel.ThreadModePerGroupAndTopic, "oc_g", channel.ChatKindGroup},
		{"per_group_and_topic direct goes to target", channel.ThreadModePerGroupAndTopic, "oc_dm", channel.ChatKindDirect},
		{"per_chat_and_topic group", channel.ThreadModePerChatAndTopic, "oc_g", channel.ChatKindGroup},
		{"per_chat_and_topic direct", channel.ThreadModePerChatAndTopic, "oc_dm", channel.ChatKindDirect},
		{"channel_default group", channel.ThreadModeChannelDefault, "oc_g", channel.ChatKindGroup},
		{"channel_default direct", channel.ThreadModeChannelDefault, "oc_dm", channel.ChatKindDirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m1 := larkxTopLevelMessage("om_1", tc.chat, tc.kind)
			m2 := larkxTopLevelMessage("om_2", tc.chat, tc.kind)
			s1 := routeSession(t, v, tc.mode, m1)
			s2 := routeSession(t, v, tc.mode, m2)
			if s1 != s2 {
				t.Fatalf("mode %s routes the two messages to different sessions %q vs %q", tc.mode, s1, s2)
			}
			r1 := chatScopeRun(t, v, m1, s1)
			r2 := chatScopeRun(t, v, m2, s2)

			keep, folded := channelpace.FoldRuns(r2, []*channel.Run{r1}, nil)
			if len(folded) != 1 || folded[0] != r1 {
				t.Fatalf("want r1 folded into r2, folded=%v keep=%v", folded, keep)
			}
			if len(keep) != 1 || keep[0] != r2 {
				t.Fatalf("want only the incoming run retained, keep=%v", keep)
			}
			if len(r2.Folded) != 1 || r2.Folded[0].ReplyTo != "om_1" {
				t.Fatalf("folded message list = %+v, want om_1", r2.Folded)
			}
		})
	}
}

// TestFoldRunsDestinationIsolationForcesSameSession proves the reply_scope gate itself separates chats, topics
// and distinct threads even when routing would otherwise place both runs in one session.
func TestFoldRunsDestinationIsolationForcesSameSession(t *testing.T) {
	v := foldScopeView()
	for _, tc := range []struct {
		name   string
		first  channel.Message
		second channel.Message
	}{
		{"different chats",
			larkxTopLevelMessage("a", "oc_g1", channel.ChatKindGroup),
			larkxTopLevelMessage("b", "oc_g2", channel.ChatKindGroup)},
		{"top level vs topic",
			larkxTopLevelMessage("a", "oc_g", channel.ChatKindGroup),
			channel.Message{ID: "b", ChatID: "oc_g", ChatKind: channel.ChatKindTopic, TopicID: "omt_1", Thread: "oc_g:omt_1"}},
		{"different topics",
			channel.Message{ID: "a", ChatID: "oc_g", ChatKind: channel.ChatKindTopic, TopicID: "omt_1", Thread: "oc_g:omt_1"},
			channel.Message{ID: "b", ChatID: "oc_g", ChatKind: channel.ChatKindTopic, TopicID: "omt_2", Thread: "oc_g:omt_2"}},
		{"distinct custom threads",
			channel.Message{ID: "a", ChatID: "oc_g", ChatKind: channel.ChatKindGroup, Thread: "cmd:first"},
			channel.Message{ID: "b", ChatID: "oc_g", ChatKind: channel.ChatKindGroup, Thread: "cmd:second"}},
		{"custom thread vs per-message fallback",
			channel.Message{ID: "a", ChatID: "oc_g", ChatKind: channel.ChatKindGroup, Thread: "cmd:shared"},
			larkxTopLevelMessage("b", "oc_g", channel.ChatKindGroup)},
		{"structured chat vs bare message",
			larkxTopLevelMessage("a", "oc_g", channel.ChatKindGroup),
			channel.Message{ID: "b", Text: "bare"}},
		{"fallback thread without chat id vs structured chat",
			channel.Message{ID: "a", Thread: "oc_g:a"},
			larkxTopLevelMessage("b", "oc_g", channel.ChatKindGroup)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r1 := chatScopeRun(t, v, tc.first, "s1")
			r2 := chatScopeRun(t, v, tc.second, "s1")
			if channelpace.Foldable(r2, r1, nil) {
				t.Fatalf("runs must not fold: %v vs %v", r1.Ext, r2.Ext)
			}
			keep, folded := channelpace.FoldRuns(r2, []*channel.Run{r1}, nil)
			if len(folded) != 0 || len(keep) != 2 {
				t.Fatalf("want both runs retained, folded=%v keep=%d", folded, len(keep))
			}
		})
	}
}

// TestFoldRunsLegacyPerRequestThreadsUseDifferentSessions pins the legacy mode: the opaque per-message thread
// key binds each message to its own conversation, so the session equality gate keeps folding off.
func TestFoldRunsLegacyPerRequestThreadsUseDifferentSessions(t *testing.T) {
	v := foldScopeView()
	m1 := larkxTopLevelMessage("om_1", "oc_g", channel.ChatKindGroup)
	m2 := larkxTopLevelMessage("om_2", "oc_g", channel.ChatKindGroup)
	s1 := routeSession(t, v, "", m1)
	s2 := routeSession(t, v, "", m2)
	if s1 == s2 || s1 != "oc_g:om_1" || s2 != "oc_g:om_2" {
		t.Fatalf("legacy keys must stay distinct sessions: %q vs %q", s1, s2)
	}
	r1 := chatScopeRun(t, v, m1, s1)
	r2 := chatScopeRun(t, v, m2, s2)
	if channelpace.Foldable(r2, r1, nil) {
		t.Fatalf("different sessions must not fold despite the compatibility thread key: %v", r1.Ext)
	}
}
