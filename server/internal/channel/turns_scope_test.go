package channel

import (
	"strings"
	"testing"
)

// TestPluginRunExtTopLevelChatScope pins the structured-chat reply scope for top-level messages on a
// thread-capable channel (#40964). A per-message legacy thread key ("<chat_id>:<message_id>") is only a
// compatibility copy of the message identity; it must not split two top-level messages in the same chat
// into different reply destinations.
func TestPluginRunExtTopLevelChatScope(t *testing.T) {
	v := View{Kind: KindIM, Capabilities: Capabilities{Threads: true}}
	for _, tc := range []struct {
		name string
		m    Message
		want string
	}{
		{"group with per-message fallback thread", Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "oc_g:om_1"}, "chat"},
		{"group without legacy thread", Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindGroup}, "chat"},
		{"direct with per-message fallback thread", Message{ID: "om_1", ChatID: "oc_dm", ChatKind: ChatKindDirect, Thread: "oc_dm:om_1"}, "chat"},
		{"direct without legacy thread", Message{ID: "om_1", ChatID: "oc_dm", ChatKind: ChatKindDirect}, "chat"},
		{"whitespace around identifiers", Message{ID: "om_1", ChatID: " oc_g ", ChatKind: ChatKindGroup, Thread: "oc_g:om_1 "}, "chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ext := tc.m.PluginRunExt(v)
			if got := ext["reply_scope"]; got != tc.want {
				t.Fatalf("reply_scope = %q, want %q; ext=%v", got, tc.want, ext)
			}
		})
	}
}

// TestPluginRunExtKeepsDestinationIsolation pins every case that must stay split from the shared chat scope.
func TestPluginRunExtKeepsDestinationIsolation(t *testing.T) {
	v := View{Kind: KindIM, Capabilities: Capabilities{Threads: true}}
	for _, tc := range []struct {
		name string
		m    Message
		want string
	}{
		{"distinct command thread", Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "cmd:shared:group:first"}, "thread:cmd:shared:group:first"},
		{"topic with legacy root thread keeps thread scope", Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindTopic, TopicID: "omt_1", Thread: "oc_g:omt_1"}, "thread:oc_g:omt_1"},
		{"topic without legacy thread", Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindTopic, TopicID: "omt_1"}, "topic"},
		{"bare message without chat id", Message{ID: "om_1", Text: "hi"}, "message:om_1"},
		{"unclassified chat id keeps message scope", Message{ID: "om_1", ChatID: "oc_g"}, "message:om_1"},
		{"fallback thread without chat id stays a thread key", Message{ID: "om_1", Thread: "oc_g:om_1"}, "thread:oc_g:om_1"},
		{"direct topic stays message scope", Message{ID: "om_1", ChatID: "oc_dm", ChatKind: ChatKindDirect, TopicID: "omt_1"}, "message:om_1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ext := tc.m.PluginRunExt(v)
			if got := ext["reply_scope"]; got != tc.want {
				t.Fatalf("reply_scope = %q, want %q; ext=%v", got, tc.want, ext)
			}
		})
	}
}

// TestStructuredTopLevelMessagesShareDestination checks the full destination comparison, including the
// structured coordinates that must still differ across chats, topics and threads.
func TestStructuredTopLevelMessagesShareDestination(t *testing.T) {
	v := View{Kind: KindIM, Capabilities: Capabilities{Threads: true}}
	run := func(m Message) *Run { return &Run{Ext: m.PluginRunExt(v)} }

	sameChat := func(id string) Message {
		return Message{ID: id, ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "oc_g:" + id}
	}
	if !run(sameChat("om_1")).SharesReplyDestination(run(sameChat("om_2"))) {
		t.Fatal("two top-level messages in one group must share the reply destination")
	}

	direct := func(id string) Message {
		return Message{ID: id, ChatID: "oc_dm", ChatKind: ChatKindDirect, Thread: "oc_dm:" + id}
	}
	if !run(direct("om_1")).SharesReplyDestination(run(direct("om_2"))) {
		t.Fatal("two top-level messages in one direct chat must share the reply destination")
	}

	for _, tc := range []struct {
		name   string
		first  Message
		second Message
	}{
		{"different chats", Message{ID: "a", ChatID: "oc_g1", ChatKind: ChatKindGroup, Thread: "oc_g1:a"},
			Message{ID: "b", ChatID: "oc_g2", ChatKind: ChatKindGroup, Thread: "oc_g2:b"}},
		{"top level vs topic", Message{ID: "a", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "oc_g:a"},
			Message{ID: "b", ChatID: "oc_g", ChatKind: ChatKindTopic, TopicID: "omt_1", Thread: "oc_g:omt_1"}},
		{"different topics", Message{ID: "a", ChatID: "oc_g", ChatKind: ChatKindTopic, TopicID: "omt_1", Thread: "oc_g:omt_1"},
			Message{ID: "b", ChatID: "oc_g", ChatKind: ChatKindTopic, TopicID: "omt_2", Thread: "oc_g:omt_2"}},
		{"distinct custom threads", Message{ID: "a", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "cmd:first"},
			Message{ID: "b", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "cmd:second"}},
		{"structured chat vs bare message", Message{ID: "a", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "oc_g:a"},
			Message{ID: "b", Text: "bare"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if run(tc.first).SharesReplyDestination(run(tc.second)) {
				t.Fatalf("destinations must differ: %+v vs %+v", run(tc.first).Ext, run(tc.second).Ext)
			}
		})
	}
}

// TestPluginRunExtWithoutThreadsCapability leaves routing metadata untouched for legacy channels.
func TestPluginRunExtWithoutThreadsCapability(t *testing.T) {
	v := View{Kind: KindIM}
	ext := (Message{ID: "om_1", ChatID: "oc_g", ChatKind: ChatKindGroup, Thread: "oc_g:om_1"}).PluginRunExt(v)
	if _, ok := ext["reply_scope"]; ok {
		t.Fatalf("reply_scope must not be set without Threads capability: %v", ext)
	}
	if !strings.HasPrefix(ext["chat_id"], "oc_g") {
		t.Fatalf("structured chat_id still travels: %v", ext)
	}
}
