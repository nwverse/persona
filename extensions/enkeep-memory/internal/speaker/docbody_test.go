package speaker

import (
	"reflect"
	"strings"
	"testing"
)

type docSeg struct {
	text string
	own  bool
}

func joinDocSegs(segs []docSeg) (string, []bool) {
	var parts []string
	var want []bool
	for _, s := range segs {
		parts = append(parts, s.text)
		for _, raw := range strings.Split(s.text, "\n") {
			if strings.TrimSpace(raw) != "" {
				want = append(want, s.own)
			}
		}
	}
	return strings.Join(parts, "\n"), want
}

// TestAttributeDocBodyTable is the single synthetic-document table covering all review rounds under the
// whole-document attribution rule: each row specifies whether the document is suspect (and why) and which lines
// belong to the author when clean.
func TestAttributeDocBodyTable(t *testing.T) {
	cases := []struct {
		name        string
		wantSuspect string
		segs        []docSeg
	}{
		// --- Clean author prose and common structures ---
		{
			name:        "plain prose with blank lines and padding",
			wantSuspect: "",
			segs: []docSeg{
				{"\n\n  First paragraph about beds.  \r\n\r\n   \nSecond paragraph about paths.\n", true},
			},
		},
		{
			name:        "long user-authored document with heading and numbered list stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"# Spring Garden Checklist\n1. Inspect soil beds and verify drainage.\n2. Check compost moisture across all trays.\n3. Label seed trays with planting dates.\n4. Log greenhouse temperature every morning.\n5. Rotate shade cloth before midday heat.\n6. Test drip line pressure along the south row.", true},
			},
		},
		{
			name:        "lone horizontal rules are not front matter",
			wantSuspect: "",
			segs: []docSeg{
				{"---\nOwn text under a rule.\n\nMore own text.\n---\nTail.", true},
			},
		},
		{
			name:        "leading rule wrapping markdown heading and list is not front matter",
			wantSuspect: "",
			segs: []docSeg{
				{"---\n# 本周重点\n- 推进飞书文档归属改造\n- 复核性能压测结果\n---\n下面是详细排期。", true},
			},
		},
		{
			name:        "adjacent chinese structured field labels stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"背景：当前飞书文档没有区分本人正文与引用。\n目标：把本人正文归属到本人并升档。\n负责人：我来推进第一期实现。", true},
			},
		},
		{
			name:        "adjacent english structured field labels stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"Goal: attribute authored doc prose to the user.\nOwner: platform team.\nStatus: ready for review.", true},
			},
		},
		{
			name:        "adjacent numbered field labels stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"步骤 1：先停掉旧任务。\n步骤 2：切换新配置并观察。", true},
			},
		},
		{
			name:        "multi-section chinese weekly report with repeated section fields stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"# 本周进展\n## 1. 检索优化\n背景：当前召回延迟偏高。\n方案：改为先过滤再重排。\n结论：下周二灰度。\n\n## 2. 内存治理\n背景：峰值接近 1 GiB。\n方案：分批释放缓存。\n结论：已完成压测。", true},
			},
		},
		{
			name:        "authored meeting minutes with timestamp field and multiple topic sections stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"# 项目周会纪要\n时间：2026-03-10 10:00\n参会人：Sam Example、Kim Sample\n\n## 议题一：文档归属\n结论：改用整篇判断。\n负责人：我\n\n## 议题二：性能压测\n结论：周末补跑一轮。\n负责人：Kim Sample", true},
			},
		},
		{
			name:        "single-section doc with timestamp field and consecutive repeated note labels stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"时间：2026-03-10 10:00\n背景：整理上半年的重点规划。\n\n第一阶段先稳住核心链路。\n注意：不要改动现有接口签名。\n\n第二阶段再做自动归档。\n注意：上线前需要双跑一周。", true},
			},
		},
		{
			name:        "english multi-section proposal with repeated labels stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"## Service A\nGoal: cut p99 latency by 40%.\nRisk: cache cold start.\n\n## Service B\nGoal: drop idle memory below 512 MiB.\nRisk: slower backfill throughput.", true},
			},
		},
		{
			name:        "mid-sentence clock time in prose stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"我们约定明天 10:00 开会讨论灰度方案，下午再确认发布窗口。", true},
			},
		},
		{
			name:        "repeated single label stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"Task: dig the bed\nTask: sow the seeds", true},
			},
		},
		{
			name:        "two-line unrepeated name dialogue is indistinguishable from field labels and accepted",
			wantSuspect: "",
			segs: []docSeg{
				{"Sam: shall we plant?\nKim: yes, tomorrow\nWe agreed to plant tomorrow.", true},
			},
		},
		{
			name:        "task list and plain markdown table with repeated cells stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"- [ ] First task\n- [x] Second task\n| 模块 | 负责人 | 状态 |\n| --- | --- | --- |\n| 检索优化 | 我 | 已完成 |\n| 内存治理 | 我 | 进行中 |", true},
			},
		},
		{
			name:        "ordinary at-mention prose stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"@张三 请确认本周发布清单。\n@Sam Example please confirm the checklist by Friday.", true},
			},
		},
		{
			name:        "plain chinese forward prefix without separator stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"转发：请看一下我整理的灌溉计划。", true},
			},
		},
		{
			name:        "human english and chinese openings stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"Here is a summary of our Q4 architecture decisions.\nBelow is the outline for the v2 migration.\n以下是我整理的本周架构评审结论：\n下面这份方案供下周评审讨论：", true},
			},
		},
		{
			name:        "prose mentioning hyphenated ai-generated drafts stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"Opening notes on our garden handbook.\n\nWe reviewed AI-generated drafts during the trial and decided to write every section manually.\n\nClosing notes on spring planting.", true},
			},
		},
		{
			name:        "technical guide instructions like you-can-copy stay own",
			wantSuspect: "",
			segs: []docSeg{
				{"Setup guide for the greenhouse sensor:\nYou can copy the sample config into the local directory and adjust the interval.", true},
			},
		},

		// --- Line-by-line exclusions only: ">" quotes and code fences ---
		{
			name:        "markdown quote block and lazy continuation excluded while prose stays own",
			wantSuspect: "",
			segs: []docSeg{
				{"Intro line.", true},
				{"> Quoted sentence from a handbook.\n> Another quoted sentence.\nlazy continuation without marker", false},
				{"\nMy own reply.", true},
			},
		},
		{
			name:        "heading or list item ends a quote lazy continuation",
			wantSuspect: "",
			segs: []docSeg{
				{"> Quoted line", false},
				{"# Own heading", true},
				{"> Quoted again", false},
				{"- own list item", true},
			},
		},
		{
			name:        "indented, nested, and fullwidth quote markers excluded",
			wantSuspect: "",
			segs: []docSeg{
				{"   > indented quote\n> > nested quote\nline that follows", false},
				{"\n＞ quoted with a fullwidth marker", false},
				{"\nOwn line after.", true},
			},
		},
		{
			name:        "backtick and tilde fences excluded including blank lines and info strings",
			wantSuspect: "",
			segs: []docSeg{
				{"Intro line.", true},
				{"```\nSam: pasted line\n\nlog output here\n```", false},
				{"Middle own line.", true},
				{"~~~go\nfmt.Println(1)\n~~~", false},
				{"Outro line.", true},
			},
		},
		{
			name:        "quote marker inside fence does not flip quote state",
			wantSuspect: "",
			segs: []docSeg{
				{"```\n> inside the fence\n```", false},
				{"Own line right after.", true},
			},
		},
		{
			name:        "longer fence is not closed by shorter fence",
			wantSuspect: "",
			segs: []docSeg{
				{"````\n```\nstill code\n````", false},
				{"Own line after.", true},
			},
		},
		{
			name:        "unclosed fence runs to end of body",
			wantSuspect: "",
			segs: []docSeg{
				{"Own intro.", true},
				{"```\ncode line one\ncode line two", false},
			},
		},
		{
			name:        "suspect markers inside quote block or code fence do not taint user prose",
			wantSuspect: "",
			segs: []docSeg{
				{"My opening thoughts on the release.", true},
				{"> Quoted summary from another person.\n> Co-Authored-By: Claude <noreply@anthropic.com>", false},
				{"\n```text\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n---------- Forwarded message ----------\n```", false},
				{"My closing decision to ship on Friday.", true},
			},
		},
		{
			name:        "whole-body quote is not suspect but yields zero own lines",
			wantSuspect: "",
			segs: []docSeg{
				{"> Quoted handbook paragraph one.\n> Quoted handbook paragraph two.", false},
			},
		},

		// --- Whole-document suspect: frontmatter ---
		{
			name:        "yaml front matter marks whole doc suspect",
			wantSuspect: "frontmatter",
			segs: []docSeg{
				{"---\ntitle: Sample plan\ntags:\n  - beds\n---\nThe body starts here.", false},
			},
		},
		{
			name:        "yaml front matter followed by drafted body marks whole doc suspect",
			wantSuspect: "frontmatter",
			segs: []docSeg{
				{"---\ntitle: Weekly Update\nauthor: Sample\ndate: 2026-03-10\n---\n以下是帮你整理的周报草稿，可以直接发给团队：\n\n第一段代写正文。", false},
			},
		},

		// --- Whole-document suspect: forward ---
		{
			name:        "english forwarded message separator marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"My intro.\n---------- Forwarded message ----------\nFrom a neighbour.\n\nStill forwarded.", false},
			},
		},
		{
			name:        "original message separator marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"Short answer.\n-----Original Message-----\nQuestion text.", false},
			},
		},
		{
			name:        "dashed chinese original mail separator with agent footer marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"我的批注：请参考下面原文。\n------------------ 原始邮件 ------------------\n发件人：Sam Example\n主题：方案建议\n\n我觉得应该立刻调整灌溉方案。\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", false},
			},
		},
		{
			name:        "dashed chinese forwarded mail separator marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"Intro note.\n--- 转发的邮件 ---\nForwarded line.", false},
			},
		},
		{
			name:        "fullwidth dash chinese original mail separator marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"我的批注。\n—— 原始邮件 ——\n发件人：Sam Example\n\n我觉得应该推迟。", false},
			},
		},
		{
			name:        "chinese forwarded-from and short zhuanzi markers mark whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"转发自 张三\n\n第一段别人的观点。", false},
			},
		},
		{
			name:        "chinese short zhuanzi marker marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"转自 行业周报\n\n原文观点摘录。", false},
			},
		},
		{
			name:        "forwarded chat history brackets mark whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"请看下面记录：\n[聊天记录]\n关于发布窗口的讨论。", false},
			},
		},
		{
			name:        "merged forwarded chat history brackets mark whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"[合并转发的聊天记录]\n下周三先灰度 10%。", false},
			},
		},
		{
			name:        "bare mail header block marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"发件人：Sam Example\n收件人：Kim Sample\n主题：Q1 架构评审\n\n我觉得应该立刻推迟上线。", false},
			},
		},
		{
			name:        "bold-wrapped english From header marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"**From:** Sam Example <sam@example.com>\n\nI disagree with this plan.", false},
			},
		},
		{
			name:        "bold-wrapped chinese sender and forward separator mark whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"**发件人：** 张三\n\n建议推迟上线。", false},
			},
		},
		{
			name:        "bold-wrapped forwarded separator marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"**---------- Forwarded message ----------**\nOriginal body.", false},
			},
		},
		{
			name:        "list-wrapped and table-wrapped mail sender mark whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"- 发件人：Sam Example\n- 建议推迟发布。", false},
			},
		},
		{
			name:        "table-wrapped mail sender marks whole doc suspect",
			wantSuspect: "forward",
			segs: []docSeg{
				{"| 发件人：Sam Example | 主题：方案评审 |", false},
			},
		},

		// --- Whole-document suspect: reply ---
		{
			name:        "english reply lead-in marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Thanks, agreed.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n> Is the bed ready?\n\nYes, it is.", false},
			},
		},
		{
			name:        "unmarked reply list under lead-in marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Thanks.\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n- First item from Sam\n- Second item from Sam\n\n# My Notes\nMy own takeaway.", false},
			},
		},
		{
			name:        "bold-wrapped and table-wrapped wrote lead-ins mark whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"**On Tue, Mar 3, 2026, Sam Example wrote:**\nLet's wait until Friday.", false},
			},
		},
		{
			name:        "table-wrapped wrote lead-in marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"| On Tue, Mar 3, Sam wrote: | Let's wait. |", false},
			},
		},
		{
			name:        "chinese reply lead-in without prefix marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Agreed.\n2026年3月3日 10:00，Kim Sample 写道：\n不同意这个方案。", false},
			},
		},
		{
			name:        "pasted chinese at-reply, bold, list, and table forms mark whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"**回复 @张三：** 不同意这个方案，建议立刻回滚。", false},
			},
		},
		{
			name:        "list-wrapped chinese at-reply marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"- 回复 @张三：不同意这个方案，建议立刻回滚。", false},
			},
		},
		{
			name:        "table-wrapped chinese at-reply marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"| 回复 @张三：不同意这个方案 |", false},
			},
		},
		{
			name:        "reply or quote lead without at-sign marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"引用 李四：先把接口限流调低再观察。", false},
			},
		},
		{
			name:        "english reply-to without at-sign marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Reply to Sam Example: agreed, let's roll back first.", false},
			},
		},
		{
			name:        "multi-word english names in at-reply mark whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Sam Example @Kim Sample: let's hold off until Friday.\nKim Sample @Sam Example: agreed, I will pause the rollout.", false},
			},
		},
		{
			name:        "three-word and non-ascii names in at-reply mark whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Reply to @Mary Jane Watson: agreed, let's roll back first.", false},
			},
		},
		{
			name:        "non-ascii multi-word name in at-reply marks whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"Reply to @José García: please check the logs.", false},
			},
		},
		{
			name:        "speaker at-mention reply lines mark whole doc suspect",
			wantSuspect: "reply",
			segs: []docSeg{
				{"张三 @李四：这个接口超时太短了\n李四 @张三：我下午改到 30s", false},
			},
		},

		// --- Whole-document suspect: chat ---
		{
			name:        "stamped chat excerpt marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Pasted from the garden group:\n10:02 Sam Example: the beds are ready\n10:03 Kim Sample: I will water them\n\nMy takeaway is to water daily.", false},
			},
		},
		{
			name:        "bold-wrapped and list-wrapped chat timestamps mark whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"**10:02 Sam Example:** let's hold off on this release.", false},
			},
		},
		{
			name:        "list-wrapped stamped chat lines mark whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"- 10:02 Sam Example: the beds are ready\n- 10:03 Kim Sample: I will water them", false},
			},
		},
		{
			name:        "numbered list-wrapped bracketed chat line marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"1. [2026-03-10 10:02] 张三：先别合并", false},
			},
		},
		{
			name:        "table-wrapped bare clock cell marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"| 10:02 | 张三 | 我觉得这个方案风险太大，先别上线 |", false},
			},
		},
		{
			name:        "table-wrapped name-clock cell marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"| 张三 14:23 | 不同意这个方案，先别上线 |", false},
			},
		},
		{
			name:        "dated chat excerpt marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Group excerpt:\n2026-03-03 10:02 Sam Example: first line of message\nsecond line without a timestamp\n\nMy own takeaway.", false},
			},
		},
		{
			name:        "bracketed clock without space before speaker marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"[10:02]张三：不同意上线", false},
			},
		},
		{
			name:        "bracketed dated clock without space before speaker marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"[2026-03-10 10:02]张三：先把限流调低", false},
			},
		},
		{
			name:        "fullwidth parenthesized and lenticular bracketed clock without space mark whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"（10:02）李四：同意\n【10:03】张三：好的", false},
			},
		},
		{
			name:        "same-day chat without date or brackets marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"**张三 14:23**\n我觉得这个方案风险太大，先别上线。\n李四 14:25\n同意，等压测过了再看。", false},
			},
		},
		{
			name:        "relative-day chat header marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"张三 昨天 14:23\n我觉得先不要合并。", false},
			},
		},
		{
			name:        "inline name plus parenthesized timestamp plus colon and body marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"张三（2026-03-10 10:02）：不同意这个方案，先别上线。", false},
			},
		},
		{
			name:        "inline name plus short parenthesized clock plus colon and body marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"张三（10:02）：建议先回滚。", false},
			},
		},
		{
			name:        "inline english name plus bracketed or bare clock plus colon and body marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Sam Example [10:02]: let's revert this change.", false},
			},
		},
		{
			name:        "inline english name plus parenthesized dated clock plus colon and body marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Sam Example (2026-03-10 10:02): I disagree with this plan.", false},
			},
		},
		{
			name:        "inline english name plus bare clock plus colon and body marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Sam Example 14:23: I disagree with this plan.", false},
			},
		},
		{
			name:        "name and dated or bracketed timestamp header marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Copied chat:\nSam Example 2026-03-03 10:02\nFirst line from Sam.", false},
			},
		},
		{
			name:        "name and bracketed clock header marks whole doc suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Copied chat:\nSam Example [10:02]\nFirst line from Sam.", false},
			},
		},
		{
			name:        "schedule doc with clock ranges is accepted as chat suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"09:30 - 10:30 架构方案评审\n14:00 - 15:00 灰度发布复盘\n今天优先拍板缓存淘汰策略。", false},
			},
		},
		{
			name:        "time-prefixed url log line is accepted as chat suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"10:00 查看监控 https://status.example.com\n确认延迟恢复正常后再放量。", false},
			},
		},
		{
			name:        "agenda heading ending in timestamp is accepted as chat suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"架构评审会 2026-03-10 10:00\n结论是先保留双写一周。", false},
			},
		},
		{
			name:        "standup ending in clock time is accepted as chat suspect",
			wantSuspect: "chat",
			segs: []docSeg{
				{"Standup 10:00\nDiscuss spring planting schedule.", false},
			},
		},

		// --- Whole-document suspect: dialogue ---
		{
			name:        "multi-speaker dialogue with alternating repeat marks whole doc suspect",
			wantSuspect: "dialogue",
			segs: []docSeg{
				{"Sam: shall we plant tomorrow?\nKim: yes, morning works best.\nSam: great, I will bring seeds.", false},
			},
		},
		{
			name:        "bold-wrapped multi-speaker dialogue marks whole doc suspect",
			wantSuspect: "dialogue",
			segs: []docSeg{
				{"**张三**：明天上线？\n**李四**：风险太大。\n**张三**：那就推迟。", false},
			},
		},
		{
			name:        "list-wrapped multi-speaker dialogue marks whole doc suspect",
			wantSuspect: "dialogue",
			segs: []docSeg{
				{"- Sam: shall we plant tomorrow?\n- Kim: yes\n- Sam: great", false},
			},
		},
		{
			name:        "same-section alternating field pairs are accepted as dialogue suspect",
			wantSuspect: "dialogue",
			segs: []docSeg{
				{"负责人：Sam Example\n截止：周五\n负责人：Kim Sample\n截止：下周一", false},
			},
		},

		// --- Whole-document suspect: ghost ---
		{
			name:        "multi-line drafted body with trailing agent footer marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"# Garden Plan\nFirst drafted paragraph explaining the layout.\n\nSecond drafted paragraph wrapping up.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", false},
			},
		},
		{
			name:        "multi-line drafted body with co-authored-by trailer marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"Drafted summary line one.\nDrafted summary line two.\n\nCo-Authored-By: Claude <noreply@anthropic.com>", false},
			},
		},
		{
			name:        "chinese hand-over opening with list marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"以下是帮你整理好的方案草稿：\n1. 核心原则一\n2. 核心原则二\n3. 核心原则三", false},
			},
		},
		{
			name:        "chinese direct forward hand-over marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"下面这份可以直接转给团队：\n\n- 先完成接口对齐。\n- 下周三开始灰度。", false},
			},
		},
		{
			name:        "english hand-over with you-can-forward marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"Here is the draft summary you can forward to the team:\n\nPoint one about the shed.\nPoint two about the trellis.", false},
			},
		},
		{
			name:        "english drafted-for-you opening marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"I drafted this outline for you:\n\nSection one covers watering.\nSection two covers pruning.", false},
			},
		},
		{
			name:        "middle ghostwriting trace marks whole doc suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"Opening line 1 of my own notes.\nOpening line 2 of my own notes.\n\nDrafted by Claude for comparison.\n\nClosing line 1 of my own decision.", false},
			},
		},
		{
			name:        "trailing code fence does not mask closing agent signature",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"Drafted paragraph 1.\nDrafted paragraph 2.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n```go\nfunc a() {}\n```", false},
			},
		},
		{
			name:        "short doc discussing chinese ai generation is accepted as ghost suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"今天复盘了文档归属的边界条件。\n\n如果正文中只是提到由 AI 生成的内容，不应该把整篇文档都排除。\n\n下一步按这个口径补充回归测试。", false},
			},
		},
		{
			name:        "short doc mentioning bare chinese ai ghostwriting is accepted as ghost suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"# 归属规则备忘\n关于 AI 代写的判定，只认明确落款和转交话术。\n普通人自己写的开场白必须保留。", false},
			},
		},
		{
			name:        "short doc mentioning generated by an ai is accepted as ghost suspect",
			wantSuspect: "ghost",
			segs: []docSeg{
				{"Notes on attribution policy:\nWe should exclude text generated by an AI, while keeping manual notes.\nLet's add synthetic cases for both directions.", false},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, wantOwn := joinDocSegs(tc.segs)
			gotOwn, gotSuspect := AttributeDocBody(body)
			if gotSuspect != tc.wantSuspect {
				t.Fatalf("suspect = %q, want %q\nbody:\n%s", gotSuspect, tc.wantSuspect, body)
			}
			if tc.wantSuspect != "" {
				if len(gotOwn) != 0 {
					t.Errorf("suspect doc returned own=%v, want nil", gotOwn)
				}
				return
			}
			if !reflect.DeepEqual(gotOwn, wantOwn) {
				t.Errorf("own = %v, want %v\nbody:\n%s", gotOwn, wantOwn, body)
			}
		})
	}
}

func TestAttributeDocBodyEmpty(t *testing.T) {
	if own, suspect := AttributeDocBody("  \n\n "); len(own) != 0 || suspect != "" {
		t.Errorf("got own=%v suspect=%q for blank body", own, suspect)
	}
}
