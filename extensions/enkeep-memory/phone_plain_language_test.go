package main

// Synthetic fixtures only. This test scans visible phone text, never action IDs or
// encoded page state. The banned list lives here on purpose: production code must not
// run a word filter over the user's own memories.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPhonePagesUsePlainLanguage(t *testing.T) {
	a := v4App(t)
	ids := seed(a)
	a.c.St.Lock()
	a.c.St.S.Proposals = append(a.c.St.S.Proposals, &store.Proposal{
		ID: "K-0001", Kind: "person_card", Title: "Synthetic blocked suggestion",
		Status: "blocked", Needs: "hub internal capability", Risk: "medium",
	})
	a.c.St.S.Entries["e-invalid-plain"] = &entry.Entry{
		ID: "e-invalid-plain", Facet: entry.World, Status: entry.Retired, ValidTo: "2026-12-20",
		Text: "Synthetic superseded memory", Person: "github-internal-person",
		Flags:  []string{"superseded_by:" + ids["world"]},
		Impact: entry.Impact{Moment: "task_start", Action: "expose an internal field"},
	}
	a.c.St.Unlock()

	pages := []page{
		{Tab: tabStart}, {Tab: tabFacets}, {Tab: tabPeople}, {Tab: tabReview},
		{Tab: tabSwitches}, {Tab: tabCheck}, {Tab: tabReports}, {Tab: tabOlder},
		{Tab: tabStart, Open: "manage"}, {Tab: tabStart, Open: "portrait"}, {Tab: tabStart, Open: "ledger"},
		{Tab: tabStart, Open: tabRulebooks},
		{Tab: tabPeople, Open: "card:person:lark-u2"},
		{Tab: tabFacets, Facet: string(entry.World)},
		{Tab: tabFacets, Facet: string(entry.World), Show: "invalid"},
		{Tab: tabFacets, Facet: string(entry.World), Show: "wrong"},
		{Tab: tabFacets, Open: "e:" + ids["judge"]},
		{Tab: tabFacets, Open: "e:e-invalid-plain"},
		{Tab: tabReview, Open: "K-0001"},
	}
	tokens := []string{
		"hub", "claude", "人物 id", "github-", "task_start", "agent_read", "use_object",
		"kb_lookup", "owner_aliases", "ui_only", "pending_user_confirm", "vmrss", "vmhwm",
		"heapalloc", "heapinuse", "gomemlimit", "gogc", "state.json", "events.jsonl",
		"conversation_deleted", "bad_request", "digest_only", "no_items", "s3",
		"①", "②", "③", "④", "⑤", "⑥",
		"稳定", "正在攒", "休眠", "废弃", "防误读边界", "硬红线", "通用召回", "自动写回",
		"飞书 agent", "推断的侧写", "折叠摘要", "总账映射", "日跑", "周跑", "live delta",
		"focus roster", "k16", "v4 之前", "u7", "u8", "f1",
		"助手会用", "助手每次对话都会看到", "助手查到相关内容时会用", "不保存结果",
		"the assistant sees this in every conversation", "the assistant uses this when it looks up related things",
		"used by the assistant", "without writing to the knowledge base or saving results",
	}
	for _, p := range pages {
		for _, locale := range []string{"zh-Hans", "en"} {
			_, raw := render(t, a, p, locale)
			assertPlainLanguage(t, raw, tokens, p, locale)
		}
	}
	for _, tc := range []struct{ locale, want string }{
		{"zh-Hans", "不写知识库，不改已有的记忆，会留一份试跑报告"},
		{"en", "no changes to existing memories, and a trial report is saved"},
	} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: tc.locale, UIVersion: 6}}
		v, err := a.health(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		assertPlainLanguage(t, string(raw), tokens, page{Open: "health"}, tc.locale)
		if !strings.Contains(string(raw), tc.want) {
			t.Errorf("health trial footer (%s) misses %q", tc.locale, tc.want)
		}
	}
}

func TestAssistantExitSubtitleDescribesWrittenContent(t *testing.T) {
	e := &entry.Entry{ID: "e-exit-copy", Facet: entry.World, Text: "Synthetic exit copy", Count: 1}
	if got := entrySub(tr{}, e, []string{"A"}); !strings.Contains(got, "已放进助手资料") {
		t.Fatalf("Chinese exit subtitle = %q", got)
	}
	if got := entrySub(tr{en: true}, e, []string{"A"}); !strings.Contains(got, "written for the assistant") {
		t.Fatalf("English exit subtitle = %q", got)
	}
}

var internalProposalID = regexp.MustCompile(`(?i)\bK-\d{3,}\b`)
var internalLedgerID = regexp.MustCompile(`(?i)\blg-[a-z0-9_-]+`)

func assertPlainLanguage(t *testing.T, raw string, tokens []string, p page, locale string) {
	t.Helper()
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for _, text := range visibleJSONStrings(doc) {
		lower := strings.ToLower(text)
		for _, token := range tokens {
			hit := strings.Contains(lower, token)
			if token == "hub" {
				hit = regexp.MustCompile(`(?i)\bhub\b`).MatchString(text)
			}
			if hit {
				t.Errorf("page %+v (%s) exposes %q in visible text %q", p, locale, token, short(text, 180))
			}
		}
		if internalProposalID.MatchString(text) || internalLedgerID.MatchString(text) {
			t.Errorf("page %+v (%s) exposes an internal record ID in %q", p, locale, short(text, 180))
		}
	}
}

func visibleJSONStrings(v any) []string {
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch n := x.(type) {
		case map[string]any:
			for k, val := range n {
				switch k {
				case "title", "subtitle", "text", "footer", "label", "placeholder", "detail":
					if s, ok := val.(string); ok {
						out = append(out, s)
					}
				case "rows":
					out = append(out, allJSONStrings(val)...)
				}
				walk(val)
			}
		case []any:
			for _, val := range n {
				walk(val)
			}
		}
	}
	walk(v)
	return out
}

func allJSONStrings(v any) []string {
	var out []string
	switch n := v.(type) {
	case string:
		out = append(out, n)
	case []any:
		for _, x := range n {
			out = append(out, allJSONStrings(x)...)
		}
	case map[string]any:
		for _, x := range n {
			out = append(out, allJSONStrings(x)...)
		}
	}
	return out
}
