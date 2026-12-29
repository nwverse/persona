package record

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A chat the user writes in is waited for until the cooldown is over; another chat is waited for only as its kind is set to.
func TestAChatIsWaitedForWhileTheUserWritesInIt(t *testing.T) {
	now, minute, off := time.Now(), 60, 0
	it := &InboxItem{Source: "chat", Kind: "dm", Connector: &assistantwire.InboxConnector{Thread: "dm:one"}}
	other := &InboxItem{Source: "chat", Kind: "dm", Connector: &assistantwire.InboxConnector{Thread: "dm:two"}}
	cfg := assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &minute}
	var chats inboxautoagent.ActiveChatTracker
	chats.Record(it.ChatKey(), now.Add(-20*time.Second), now)
	if got := it.ChatWait(&chats, cfg, now); got != 40*time.Second || !it.ChatQuiet(&chats, cfg, now) {
		t.Fatalf("waits %v, quiet %v, want 40s and quiet", got, it.ChatQuiet(&chats, cfg, now))
	}
	for name, quiet := range map[string]bool{
		"another chat":         other.ChatQuiet(&chats, cfg, now),
		"after the cooldown":   it.ChatQuiet(&chats, cfg, now.Add(time.Minute)),
		"the cooldown off":     it.ChatQuiet(&chats, assistantwire.InboxAgentConfig{ActiveChatCooldownSeconds: &off}, now),
		"nothing known":        it.ChatQuiet(nil, cfg, now),
		"no chat but a mail's": (&InboxItem{Source: "chat", Kind: "dm", Mail: &InboxMail{}}).ChatQuiet(&chats, cfg, now),
	} {
		if quiet {
			t.Errorf("%s: still waited for", name)
		}
	}
	if !other.ChatQuiet(&chats, assistantwire.InboxAgentConfig{DMDebounceSeconds: 5}, now) {
		t.Error("a direct chat is not waited for as the settings say")
	}
}

// An item names its account only when it is not the one the hub asks with, and follows a change of that one.
func TestAnItemNamesOnlyAnotherAccount(t *testing.T) {
	for _, tc := range []struct{ own, asked, want int }{{1, 1, 0}, {2, 1, 2}, {2, 2, 0}, {0, 1, 0}, {0, 2, 1}} {
		it := &InboxItem{Lark: &assistantwire.InboxLark{AccountID: tc.own, OLAccount: 7}}
		if it.AskedWith(tc.asked); it.Lark.OLAccount != tc.want {
			t.Errorf("of account %d, asked with %d: names %d, want %d", tc.own, tc.asked, it.Lark.OLAccount, tc.want)
		}
	}
	it := &InboxItem{}
	if it.AskedWith(2); it.Lark != nil || it.LarkAccount() != 0 {
		t.Error("an item of another source has an account")
	}
}
