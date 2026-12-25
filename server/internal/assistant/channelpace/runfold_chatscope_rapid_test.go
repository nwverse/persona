package channelpace_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

// TestRapidChatScopeFoldOracle generates larkx-shaped message pairs and checks the fold gate against the
// destination invariants of #40964: same structured top-level chat folds, while a different chat, topic,
// external thread or a bare message never folds even when the session ids are forced equal.
func TestRapidChatScopeFoldOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		v := foldScopeView()
		chatID := rapid.StringMatching(`oc_[a-z0-9]{2,8}`).Draw(rt, "chatID")
		otherChat := rapid.StringMatching(`oc_[a-z0-9]{2,8}`).Draw(rt, "otherChatID")
		if otherChat == chatID {
			otherChat += "x"
		}
		id1 := rapid.StringMatching(`om_[0-9]{1,12}`).Draw(rt, "id1")
		id2 := rapid.StringMatching(`om_[0-9]{1,12}`).Draw(rt, "id2")
		topic1 := rapid.StringMatching(`omt_[0-9]{1,10}`).Draw(rt, "topic1")
		topic2 := topic1 + "-other"

		type pair struct {
			first  channel.Message
			second channel.Message
			same   bool
		}
		// Each case states the semantic expectation independently of PluginRunExt.
		cases := []pair{
			{larkxTopLevelMessage(id1, chatID, channel.ChatKindGroup), larkxTopLevelMessage(id2, chatID, channel.ChatKindGroup), true},
			{larkxTopLevelMessage(id1, chatID, channel.ChatKindDirect), larkxTopLevelMessage(id2, chatID, channel.ChatKindDirect), true},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindGroup},
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindGroup}, true,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindGroup, Thread: chatID + ":" + id1},
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindGroup}, true,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindDirect},
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindDirect, Thread: chatID + ":" + id2}, true,
			},
			{
				larkxTopLevelMessage(id1, chatID, channel.ChatKindGroup),
				larkxTopLevelMessage(id2, otherChat, channel.ChatKindGroup), false,
			},
			{
				larkxTopLevelMessage(id1, chatID, channel.ChatKindGroup),
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindTopic, TopicID: topic1, Thread: chatID + ":" + topic1}, false,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindTopic, TopicID: topic1, Thread: chatID + ":" + topic1},
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindTopic, TopicID: topic2, Thread: chatID + ":" + topic2}, false,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindGroup, Thread: "cmd:first"},
				channel.Message{ID: id2, ChatID: chatID, ChatKind: channel.ChatKindGroup, Thread: "cmd:second"}, false,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindGroup, Thread: "cmd:shared"},
				larkxTopLevelMessage(id2, chatID, channel.ChatKindGroup), false,
			},
			{
				larkxTopLevelMessage(id1, chatID, channel.ChatKindGroup),
				channel.Message{ID: id2, Text: "bare"}, false,
			},
			{
				channel.Message{ID: id1, Thread: chatID + ":" + id1},
				larkxTopLevelMessage(id2, chatID, channel.ChatKindGroup), false,
			},
			{
				channel.Message{ID: id1, ChatID: chatID, ChatKind: channel.ChatKindGroup, Thread: chatID + ":" + id1},
				channel.Message{ID: id2, ChatID: chatID}, false,
			},
		}
		idx := rapid.IntRange(0, len(cases)-1).Draw(rt, "case")
		c := cases[idx]
		r1 := chatScopeRun(t, v, c.first, "same-session")
		r2 := chatScopeRun(t, v, c.second, "same-session")

		shared := r1.SharesReplyDestination(r2)
		foldable := channelpace.Foldable(r2, r1, nil)
		if shared != c.same {
			rt.Fatalf("case %d: shared destination=%v, want %v; ext1=%v ext2=%v", idx, shared, c.same, r1.Ext, r2.Ext)
		}
		if foldable != c.same {
			rt.Fatalf("case %d: Foldable=%v, want %v; ext1=%v ext2=%v", idx, foldable, c.same, r1.Ext, r2.Ext)
		}

		// The general gate invariant: a fold only ever happens when destinations match and every run
		// identity dimension matches.
		if foldable {
			if r1.Channel != r2.Channel || r1.MachineID != r2.MachineID || r1.SessionID != r2.SessionID {
				rt.Fatal("folded runs differ in run identity")
			}
			if !r1.SharesReplyDestination(r2) {
				rt.Fatal("folded runs do not share a reply destination")
			}
		}

		// Session mismatch alone must block folding for every generated pair.
		r2.SessionID = "other-session"
		if channelpace.Foldable(r2, r1, nil) {
			rt.Fatal("runs in different sessions folded")
		}
	})
}

// TestRapidStructuredModesFoldSameChat pins the mode matrix with random chat and message ids: structured modes
// bind top-level messages of one chat to one conversation, while the legacy empty mode keeps per-message
// conversations and therefore never folds.
func TestRapidStructuredModesFoldSameChat(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		v := foldScopeView()
		chatID := rapid.StringMatching(`oc_[a-z0-9]{2,8}`).Draw(rt, "chatID")
		id1 := rapid.StringMatching(`om_[0-9]{1,12}`).Draw(rt, "id1")
		id2 := rapid.StringMatching(`om_[0-9]{1,12}`).Draw(rt, "id2")
		kind := channel.ChatKindGroup
		if rapid.Bool().Draw(rt, "direct") {
			kind = channel.ChatKindDirect
		}
		m1 := larkxTopLevelMessage(id1, chatID, kind)
		m2 := larkxTopLevelMessage(id2, chatID, kind)

		modes := []channel.ThreadMode{
			channel.ThreadModePerGroupAndTopic,
			channel.ThreadModePerChatAndTopic,
			channel.ThreadModeChannelDefault,
			"", // legacy per-request threads
		}
		mode := modes[rapid.IntRange(0, len(modes)-1).Draw(rt, "mode")]
		route := channelroute.For(v, mode)
		k1, k2 := route.Keys(m1), route.Keys(m2)
		s1, s2 := k1.Primary(), k2.Primary()
		if s1 == "" {
			s1 = "m1"
		}
		if s2 == "" {
			s2 = "m1"
		}
		r1 := chatScopeRun(t, v, m1, s1)
		r2 := chatScopeRun(t, v, m2, s2)

		wantFold := mode != "" && s1 == s2
		got := channelpace.Foldable(r2, r1, nil)
		if got != wantFold {
			rt.Fatalf("mode=%q sessions=%q/%q Foldable=%v want %v ext=%v/%v",
				mode, s1, s2, got, wantFold, r1.Ext, r2.Ext)
		}
	})
}
