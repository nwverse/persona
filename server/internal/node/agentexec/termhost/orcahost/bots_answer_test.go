package orcahost

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// The message names the item and the question it answers, in the item's language, and carries the answer as given.
func TestOrcaItemWords(t *testing.T) {
	item := func(title, text string, questions ...string) proto.OrcaBotItem {
		q := &proto.OrcaItemQuestion{EventID: "e4", Text: text}
		for _, line := range questions {
			q.Decisions = append(q.Decisions, proto.OrcaItemDecision{Question: line})
		}
		return proto.OrcaBotItem{ItemID: "item-1", Number: 12, Title: title, Question: q}
	}
	latency := "Find latency wins"
	for _, tc := range []struct {
		name, answer, want string
		it                 proto.OrcaBotItem
	}{
		{"one decision, several labels", "Front end, Not now", "Item 12 “Find latency wins”:\nWhich first? → Front end, Not now",
			item(latency, "Context.\n\nWhich first?", "**Which first?**\nMore words.")},
		{"several decisions", "Which first? → Front end\nShip it today? → No", "Item 12 “Find latency wins”:\nWhich first? → Front end\nShip it today? → No",
			item(latency, "1. Which first?\n\n2. Ship it today?", "Which first?", "Ship it today?")},
		{"words for several decisions", "Ask me tomorrow", "Item 12 “Find latency wins”:\nAsk me tomorrow",
			item(latency, "1. Which first?\n\n2. Ship it today?", "Which first?", "Ship it today?")},
		{"no decisions", "The staging one.", "Item 12 “Find latency wins”:\nWhich database should I use? → The staging one.",
			item(latency, "## Which database should I use?\n\nI found two.")},
		{"Chinese", "前端", "事项 12「找出可以优化的延迟」：\n先做哪一个？ → 前端", item("找出可以优化的延迟", "先做哪一个？", "先做哪一个？")},
		{"Japanese", "フロントエンド", "項目 12「遅延を減らせる箇所を探す」：\nどれから始めますか？ → フロントエンド",
			item("遅延を減らせる箇所を探す", "どれから始めますか？", "どれから始めますか？")},
	} {
		if got := orcaItemWords(orcaItemLang(tc.it, tc.answer), tc.it, tc.answer); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	long := orcaItemWords(i18n.En, item(latency, strings.Repeat("word ", 400)), "Yes")
	if len(long) > orcaItemQuestionMax+100 || !strings.HasSuffix(long, " → Yes") {
		t.Errorf("a paragraph for a question makes %d bytes: %q", len(long), long)
	}
}

// answerBridge is a bridge on the fake bots with nothing listed, and one question waiting for its answer to go out.
func answerBridge(t *testing.T, o *orcaisotest.Bots) (*Bridge, *orcaItemAsk, proto.OrcaBotItem) {
	t.Helper()
	b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, startLocal{}, t.Logf)
	a := &orcaItemAsk{bot: orcaisotest.BotID}
	b.bots.asks = map[string]*orcaItemAsk{"q": a}
	return b, a, proto.OrcaBotItem{ItemID: orcaisotest.BotItemUID, Number: 1, Title: "Find latency wins",
		Question: &proto.OrcaItemQuestion{EventID: "e4", Text: orcaisotest.BotQuestion}}
}

// The operation id is the same all day; an answer sent just before midnight (UTC) and again just after it is one
// message, though the bridge remembers nothing of the first.
func TestOrcaItemMessageIsOneOperationAcrossMidnight(t *testing.T) {
	o := orcaisotest.NewBots(t)
	midnight := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	m := orcaItemMessage{card: "orcaitem_1", chat: orcaisotest.BotHome, words: "Item 1 “Find latency wins”:\nYes"}
	for _, now := range []time.Time{midnight.Add(-9 * time.Hour), midnight.Add(-time.Second), midnight.Add(time.Second), midnight.Add(9 * time.Hour)} {
		o.Set(func(o *orcaisotest.Bots) { o.Now = func() time.Time { return now.Add(5 * time.Millisecond) } })
		b, _, _ := answerBridge(t, o) // a bridge just started
		if err := b.postItemMessage(t.Context(), m, now); err != nil {
			t.Fatalf("at %s: %v", now, err)
		}
	}
	if got := o.Took(); len(got) != 1 {
		t.Fatalf("messages %+v, want one", got)
	}
	m.card = "orcaitem_2" // another card's answer in the same words is a message of its own
	b, _, _ := answerBridge(t, o)
	if err := b.postItemMessage(t.Context(), m, midnight.Add(9*time.Hour)); err != nil || len(o.Took()) != 2 {
		t.Fatalf("%v, messages %+v, want two", err, o.Took())
	}
}

// What the owner is told when the answer did not arrive, and what is kept of it.
func TestOrcaItemAnswerNotDelivered(t *testing.T) {
	o := orcaisotest.NewBots(t)
	o.Set(func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	b, a, it := answerBridge(t, o)
	b.answerItem(t.Context(), "q", a, it, "orcaitem_1", "Yes") // teaches the bridge that this Orca takes no comment
	if !a.done || a.failed != "" || len(o.Took()) != 1 {
		t.Fatalf("delivered: %+v, messages %+v", a, o.Took())
	}

	// The same card's answer in other words, as an earlier life of the bridge would have sent it: Orca knows the
	// operation, so nothing is sent and the owner is told it is not clear.
	b.bots.asks["q"], a = &orcaItemAsk{bot: orcaisotest.BotID}, nil
	a = b.bots.asks["q"]
	b.answerItem(t.Context(), "q", a, it, "orcaitem_1", "No")
	if a.done || a.attempt != 1 || !strings.HasPrefix(a.failed, "It’s not clear whether the bot got your last answer.") || len(o.Took()) != 1 {
		t.Fatalf("a taken operation: %+v, messages %+v", a, o.Took())
	}

	o.Fake.Stop()
	b.bots.asks["q"] = &orcaItemAsk{bot: orcaisotest.BotID}
	a = b.bots.asks["q"]
	b.answerItem(t.Context(), "q", a, it, "orcaitem_3", "Yes")
	if a.done || a.attempt != 1 || a.failed != "The bot didn’t get your last answer, because Orca wasn’t running on that computer." {
		t.Fatalf("Orca stopped: %+v", a)
	}
	b.settleItemCards(nil, nil) // the bots cannot be read: what is known of the question stays for when they can
	if b.bots.asks["q"] != a {
		t.Fatal("the undelivered answer's question was forgotten while Orca is stopped")
	}
	b.settleItemCards(map[string]bool{}, map[string]bool{orcaisotest.BotID: true}) // back, and no longer waiting
	if len(b.bots.asks) != 0 {
		t.Fatalf("asks %v, want none", b.bots.asks)
	}
}
