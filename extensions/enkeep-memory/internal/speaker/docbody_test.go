package speaker

import (
	"strings"
	"testing"
)

type bodySeg struct {
	text string
	want BodyLineKind
}

func joinSegs(segs []bodySeg) (string, []BodyLineKind) {
	var parts []string
	var want []BodyLineKind
	for _, s := range segs {
		parts = append(parts, s.text)
		for _, raw := range strings.Split(s.text, "\n") {
			if strings.TrimSpace(raw) != "" {
				want = append(want, s.want)
			}
		}
	}
	return strings.Join(parts, "\n"), want
}

func kindName(k BodyLineKind) string {
	switch k {
	case BodyOther:
		return "other"
	case BodyOwn:
		return "own"
	case BodyGhost:
		return "ghost"
	default:
		return "unknown"
	}
}

// TestClassifyBodyLinesTable is the single synthetic-document table covering region attribution (quotes, forwards,
// unmarked replies, chat excerpts, code fences, YAML front matter) and ghostwriting detection (both positive and
// negative cases across all review rounds).
func TestClassifyBodyLinesTable(t *testing.T) {
	cases := []struct {
		name string
		segs []bodySeg
	}{
		// --- Plain author prose and structure (positive: must stay own) ---
		{
			name: "plain prose with blank lines and padding",
			segs: []bodySeg{
				{"\n\n  First paragraph about beds.  \r\n\r\n   \nSecond paragraph about paths.\n", BodyOwn},
			},
		},
		{
			name: "long user-authored document with heading and numbered list stays own",
			segs: []bodySeg{
				{"# Spring Garden Checklist\n1. Inspect soil beds and verify drainage.\n2. Check compost moisture across all trays.\n3. Label seed trays with planting dates.\n4. Log greenhouse temperature every morning.\n5. Rotate shade cloth before midday heat.\n6. Test drip line pressure along the south row.", BodyOwn},
			},
		},
		{
			name: "lone horizontal rules are not yaml front matter",
			segs: []bodySeg{
				{"---\nOwn text under a rule.\n\nMore own text.\n---\nTail.", BodyOwn},
			},
		},
		{
			name: "single label, repeated label, and separated labels stay own",
			segs: []bodySeg{
				{"Note: water the beds early.\nPlain line follows.\n\nTask: dig the bed\nTask: sow the seeds\n\nGoal: a fuller bed\n\nRisk: late frost", BodyOwn},
			},
		},
		{
			name: "bullet and numbered list items stay own",
			segs: []bodySeg{
				{"- First tip\n- Second tip\n1. Third tip", BodyOwn},
			},
		},
		{
			name: "standup time without date or brackets stays own",
			segs: []bodySeg{
				{"Standup 10:00\nDiscuss spring planting schedule.", BodyOwn},
			},
		},
		{
			name: "plain chinese forward prefix without separator stays own",
			segs: []bodySeg{
				{"转发：请看一下我整理的灌溉计划。", BodyOwn},
			},
		},

		// --- Quotes, code fences, and YAML front matter ---
		{
			name: "markdown quote block and lazy continuation end on blank line",
			segs: []bodySeg{
				{"Intro line.", BodyOwn},
				{"> Quoted sentence from a handbook.\n> Another quoted sentence.\nlazy continuation without marker", BodyOther},
				{"\nMy own reply.", BodyOwn},
			},
		},
		{
			name: "heading or list item ends a quote lazy continuation",
			segs: []bodySeg{
				{"> Quoted line", BodyOther},
				{"# Own heading", BodyOwn},
				{"> Quoted again", BodyOther},
				{"- own list item", BodyOwn},
			},
		},
		{
			name: "indented and fullwidth quote markers",
			segs: []bodySeg{
				{"   > indented quote\nline that follows", BodyOther},
				{"\n＞ quoted with a fullwidth marker", BodyOther},
				{"\nOwn line after.", BodyOwn},
			},
		},
		{
			name: "backtick and tilde code fences with info strings and blank lines",
			segs: []bodySeg{
				{"Intro line.", BodyOwn},
				{"```\nSam: pasted line\n\nlog output here\n```", BodyOther},
				{"Middle own line.", BodyOwn},
				{"~~~go\nfmt.Println(1)\n~~~", BodyOther},
				{"Outro line.", BodyOwn},
			},
		},
		{
			name: "quote marker inside fence does not flip quote state",
			segs: []bodySeg{
				{"```\n> inside the fence\n```", BodyOther},
				{"Own line right after.", BodyOwn},
			},
		},
		{
			name: "longer fence is not closed by shorter fence",
			segs: []bodySeg{
				{"````\n```\nstill code\n````", BodyOther},
				{"Own line after.", BodyOwn},
			},
		},
		{
			name: "unclosed fence runs to end of body",
			segs: []bodySeg{
				{"Own intro.", BodyOwn},
				{"```\ncode line one\ncode line two", BodyOther},
			},
		},
		{
			name: "yaml front matter excluded before own body",
			segs: []bodySeg{
				{"---\ntitle: Sample plan\ntags:\n  - beds\n---", BodyOther},
				{"The body starts here.", BodyOwn},
			},
		},

		// --- Forwarded messages, reply lead-ins, and chat excerpts ---
		{
			name: "english forwarded and original message separators exclude to end",
			segs: []bodySeg{
				{"My intro.", BodyOwn},
				{"---------- Forwarded message ----------\nFrom a neighbour.\nSubject of the note.\n\nStill forwarded.", BodyOther},
			},
		},
		{
			name: "original message separator excludes to end",
			segs: []bodySeg{
				{"Short answer.", BodyOwn},
				{"-----Original Message-----\nQuestion text.", BodyOther},
			},
		},
		{
			name: "dashed chinese original mail separator with headers and body excludes to end",
			segs: []bodySeg{
				{"我的批注：请参考下面原文。", BodyOwn},
				{"------------------ 原始邮件 ------------------\n发件人：Sam Example\n主题：方案建议\n\n我觉得应该立刻调整灌溉方案。", BodyOther},
			},
		},
		{
			name: "dashed chinese forwarded mail separator excludes to end",
			segs: []bodySeg{
				{"Intro note.", BodyOwn},
				{"--- 转发的邮件 ---\nForwarded line.\n\nMore forwarded text.", BodyOther},
			},
		},
		{
			name: "reply lead-in with marked quote only excludes the quote block",
			segs: []bodySeg{
				{"Thanks, agreed.", BodyOwn},
				{"On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n> Is the bed ready?", BodyOther},
				{"\nYes, it is.", BodyOwn},
			},
		},
		{
			name: "unmarked reply under lead-in runs to end when no heading follows",
			segs: []bodySeg{
				{"Thanks, agreed.", BodyOwn},
				{"On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\nIs the bed ready?\nIt was dug on Monday.\n\nSecond paragraph of the reply.", BodyOther},
			},
		},
		{
			name: "reply lead-in followed directly by list runs until next markdown heading",
			segs: []bodySeg{
				{"Thanks.", BodyOwn},
				{"On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n- First item from Sam\n- Second item from Sam\n\nStill Sam's reply.", BodyOther},
				{"# My Notes\nMy own takeaway.", BodyOwn},
			},
		},
		{
			name: "heading right after reply lead-in stays own",
			segs: []bodySeg{
				{"On Tue, Mar 3, 2026 at 10:00, Sam Example wrote:", BodyOther},
				{"\n# My own heading\nOwn paragraph.", BodyOwn},
			},
		},
		{
			name: "chinese reply lead-ins with and without leading prefix",
			segs: []bodySeg{
				{"Agreed.", BodyOwn},
				{"在 2026年3月3日 10:00, Sam Example 写道：\nIs the bed ready?", BodyOther},
				{"# Second Review\nMy own note.", BodyOwn},
				{"2026年3月3日 10:00，Kim Sample 写道：\n不同意这个方案。", BodyOther},
			},
		},
		{
			name: "stamped chat excerpt and continuations run until blank line",
			segs: []bodySeg{
				{"Pasted from the garden group:", BodyOwn},
				{"10:02 Sam Example: the beds are ready\n10:03 Kim Sample: I will water them\nContinuation of Kim's message.", BodyOther},
				{"\nMy takeaway is to water daily.", BodyOwn},
			},
		},
		{
			name: "dated chat line and multi-line continuations end on blank line or heading",
			segs: []bodySeg{
				{"Group excerpt:", BodyOwn},
				{"2026-03-03 10:02 Sam Example: first line of message\nsecond line without a timestamp\nthird line of the same message", BodyOther},
				{"\nMy own takeaway.", BodyOwn},
				{"[2026/03/03 10:05:12] Kim Sample: another line\nwrapped detail", BodyOther},
				{"# Next Steps\nMy own action.", BodyOwn},
			},
		},
		{
			name: "name with dated or bracketed timestamp header runs until blank line",
			segs: []bodySeg{
				{"Copied chat:", BodyOwn},
				{"Sam Example 2026-03-03 10:02\nFirst line from Sam.\nSecond line from Sam.", BodyOther},
				{"\nMy own follow-up.", BodyOwn},
				{"[10:02] Sam Example: ready\nMore from Sam.", BodyOther},
				{"\nOwn takeaway.", BodyOwn},
			},
		},
		{
			name: "adjacent pasted dialogue of two distinct names",
			segs: []bodySeg{
				{"Sam: shall we plant?\nKim: yes, tomorrow", BodyOther},
				{"We agreed to plant tomorrow.", BodyOwn},
			},
		},

		// --- Ghostwriting: whole-document positive cases ---
		{
			name: "multi-line drafted body with trailing agent footer marks whole doc ghost",
			segs: []bodySeg{
				{"# Garden Plan\nFirst drafted paragraph explaining the layout.\nSecond drafted paragraph explaining watering.\n\nThird drafted paragraph with milestones.\nFourth drafted paragraph with budget notes.\nFifth drafted paragraph wrapping up.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", BodyGhost},
			},
		},
		{
			name: "multi-line drafted body with co-authored-by trailer marks whole doc ghost",
			segs: []bodySeg{
				{"Drafted summary line one.\nDrafted summary line two.\nDrafted summary line three.\n\nCo-Authored-By: Claude <noreply@anthropic.com>", BodyGhost},
			},
		},
		{
			name: "chinese hand-over opening with structured list marks whole doc ghost",
			segs: []bodySeg{
				{"以下是帮你整理好的方案草稿：\n1. 核心原则一\n2. 核心原则二\n3. 核心原则三", BodyGhost},
			},
		},
		{
			name: "chinese direct forward hand-over marks whole doc ghost",
			segs: []bodySeg{
				{"下面这份可以直接转给团队：\n\n- 先完成接口对齐。\n- 下周三开始灰度。", BodyGhost},
			},
		},
		{
			name: "english hand-over with you-can-forward marks whole doc ghost",
			segs: []bodySeg{
				{"Here is the draft summary you can forward to the team:\n\nPoint one about the shed.\nPoint two about the trellis.", BodyGhost},
			},
		},
		{
			name: "english drafted-for-you opening marks whole doc ghost",
			segs: []bodySeg{
				{"I drafted this outline for you:\n\nSection one covers watering.\nSection two covers pruning.", BodyGhost},
			},
		},

		// --- Ghostwriting: false-positive guards (human openings & middle prose) ---
		{
			name: "human english opening here-is-a-summary stays own",
			segs: []bodySeg{
				{"Here is a summary of our Q4 architecture decisions.\n\nWe will keep the storage layer simple and run weekly checks.", BodyOwn},
			},
		},
		{
			name: "human english opening below-is-the-outline stays own",
			segs: []bodySeg{
				{"Below is the outline for the v2 migration.\n\n1. Freeze the old schema.\n2. Cut over after two clean dry runs.", BodyOwn},
			},
		},
		{
			name: "human chinese opening self-organized stays own",
			segs: []bodySeg{
				{"以下是我整理的本周架构评审结论：\n\n1. 先保稳定性，不急着加新特性。\n2. 灰度窗口保持两周。", BodyOwn},
			},
		},
		{
			name: "human chinese opening below-plan-for-review stays own",
			segs: []bodySeg{
				{"下面这份方案供下周评审讨论：\n\n我们先聚焦核心路径，把旧流程的冗余步骤砍掉。", BodyOwn},
			},
		},
		{
			name: "prose mentioning ai-generated drafts stays own",
			segs: []bodySeg{
				{"Opening notes on our garden handbook.\n\nWe reviewed AI-generated drafts during the trial and decided to write every section manually.\n\nClosing notes on spring planting.", BodyOwn},
			},
		},
		{
			name: "technical guide instructions like you-can-copy stay own",
			segs: []bodySeg{
				{"Setup guide for the greenhouse sensor:\nYou can copy the sample config into the local directory and adjust the interval.", BodyOwn},
			},
		},
		{
			name: "middle ghostwriting trace in long doc excludes only its paragraph",
			segs: []bodySeg{
				{"Opening line 1 of my own notes.\nOpening line 2 of my own notes.\nOpening line 3 of my own notes.\nOpening line 4 of my own notes.\nOpening line 5 of my own notes.", BodyOwn},
				{"\nSample paragraph pasted from a test run.\nDrafted by Claude for comparison.", BodyGhost},
				{"\nClosing line 1 of my own decision.\nClosing line 2 of my own decision.\nClosing line 3 of my own decision.\nClosing line 4 of my own decision.\nClosing line 5 of my own decision.", BodyOwn},
			},
		},

		// --- Order of evaluation: region exclusion BEFORE ghostwriting & candidate-line window ---
		{
			name: "agent footer inside forwarded mail does not taint user prose before separator",
			segs: []bodySeg{
				{"My review note line one.\nMy review note line two.\nMy review note line three.", BodyOwn},
				{"----- 原始邮件 -----\n发件人：Sam Example\n\nHere is the forwarded PR summary.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", BodyOther},
			},
		},
		{
			name: "agent signature inside quote block does not taint surrounding user prose",
			segs: []bodySeg{
				{"My opening thoughts on the release.", BodyOwn},
				{"> Quoted summary from another person.\n> Co-Authored-By: Claude <noreply@anthropic.com>", BodyOther},
				{"\nMy closing decision to ship on Friday.", BodyOwn},
			},
		},
		{
			name: "agent signature inside code fence does not taint user prose",
			segs: []bodySeg{
				{"How we detect trailers in tests:", BodyOwn},
				{"```text\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n```", BodyOther},
				{"This keeps our own notes attributed properly.", BodyOwn},
			},
		},
		{
			name: "agent signature inside dated chat excerpt does not taint user prose",
			segs: []bodySeg{
				{"My conclusion after reading the thread:", BodyOwn},
				{"2026-03-03 10:02 Sam Example: pasted bot note\nDrafted by Claude for comparison.", BodyOther},
				{"\nI prefer keeping the manual checklist.", BodyOwn},
			},
		},
		{
			name: "five-line yaml front matter does not push hand-over opening past candidate window",
			segs: []bodySeg{
				{"---\ntitle: Weekly Update\nauthor: Sample\ndate: 2026-03-10\n---", BodyOther},
				{"以下是帮你整理的周报草稿，可以直接发给团队：\n\n第一段代写正文。\n第二段代写正文。", BodyGhost},
			},
		},
		{
			name: "five-line yaml front matter does not push chinese signature opening past candidate window",
			segs: []bodySeg{
				{"---\ntitle: Release Notes\nauthor: Sample\ndate: 2026-03-10\n---", BodyOther},
				{"由 Claude 起草：\n\n第一段代写说明。\n第二段代写说明。", BodyGhost},
			},
		},
		{
			name: "trailing six-line code fence does not push closing signature past candidate window",
			segs: []bodySeg{
				{"Drafted paragraph 1.\nDrafted paragraph 2.\nDrafted paragraph 3.\nDrafted paragraph 4.\nDrafted paragraph 5.\nDrafted paragraph 6.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", BodyGhost},
				{"```go\nfunc a() {}\nfunc b() {}\nfunc c() {}\nfunc d() {}\n```", BodyOther},
			},
		},
		{
			name: "front matter plus drafted body plus forwarded section classifies each region accurately",
			segs: []bodySeg{
				{"---\ntitle: Mixed Draft\nauthor: Sample\ndate: 2026-03-10\n---", BodyOther},
				{"I prepared this summary for you:\n\nDrafted point one.\nDrafted point two.", BodyGhost},
				{"---------- Forwarded message ----------\nOriginal mail from Sam Example.", BodyOther},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, want := joinSegs(tc.segs)
			got := ClassifyBodyLines(body)
			if len(got) != len(want) {
				t.Fatalf("len(got) = %d, want %d\nbody:\n%s", len(got), len(want), body)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("line %d: got %s, want %s\nbody:\n%s", i, kindName(got[i]), kindName(want[i]), body)
				}
			}
		})
	}
}

func TestClassifyBodyLinesEmpty(t *testing.T) {
	if got := ClassifyBodyLines("  \n\n "); len(got) != 0 {
		t.Errorf("got %v for a blank body", got)
	}
}
