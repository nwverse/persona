package assistant

import (
	"context"
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// parseRenderedCard decodes a botcard.Card JSON payload into its Feishu CardKit 2.0 wire structure.
type renderedCard struct {
	Schema string `json:"schema"`
	Header *struct {
		Title struct {
			Content string `json:"content"`
		} `json:"title"`
		Template    string `json:"template"`
		TextTagList []struct {
			Tag  string `json:"tag"`
			Text struct {
				Content string `json:"content"`
			} `json:"text"`
			Color string `json:"color"`
		} `json:"text_tag_list"`
	} `json:"header"`
	Body struct {
		Elements []map[string]any `json:"elements"`
	} `json:"body"`
}

var cardFontTagRe = regexp.MustCompile(`</?font[^>]*>`)

func visibleCardMarkdownRunes(raw string) int {
	plain := cardFontTagRe.ReplaceAllString(raw, "")
	plain = html.UnescapeString(plain)
	return utf8.RuneCountInString(plain)
}

// assertNoMidWordCut verifies that any ellipsis in text follows a clean word, CJK, or punctuation boundary
// rather than slicing through the middle of an ASCII word, version, or URL token.
func assertNoMidWordCut(t *testing.T, label, text, source string) {
	t.Helper()
	plain := html.UnescapeString(cardFontTagRe.ReplaceAllString(text, ""))
	for _, line := range strings.Split(plain, "\n") {
		idx := strings.Index(line, "…")
		if idx < 0 {
			continue
		}
		prefix := line[:idx]
		if prefix == "" {
			continue
		}
		// Extract the last ASCII/Latin token right before "…".
		runes := []rune(prefix)
		end := len(runes)
		start := end
		for start > 0 && isTokenRune(runes[start-1]) {
			start--
		}
		if start == end {
			continue // ended on CJK, space, or punctuation
		}
		tok := string(runes[start:end])
		// Every trailing ASCII token before "…" must exist as a complete token in source (not a truncated prefix).
		if !containsWholeToken(source, tok) {
			t.Errorf("%s appears mid-word truncated at %q in line %q", label, tok+"…", line)
		}
	}
}

func containsWholeToken(source, tok string) bool {
	if tok == "" {
		return true
	}
	sr := []rune(source)
	tr := []rune(tok)
	for i := 0; i+len(tr) <= len(sr); i++ {
		match := true
		for j := range tr {
			if unicode.ToLower(sr[i+j]) != unicode.ToLower(tr[j]) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		leftOK := i == 0 || !isTokenRune(sr[i-1])
		rightOK := i+len(tr) == len(sr) || !isTokenRune(sr[i+len(tr)])
		if leftOK && rightOK {
			return true
		}
	}
	return false
}

// TestDecisionCardM2WorstCaseFirstScreenAndCollapsible tests a synthetic worst-case decision card
// across en, zh-Hans, and ja: 3 verbose options, long verification metrics, raw evidence URL,
// and a 7-topic historical brief.Request.Text.
func TestDecisionCardM2WorstCaseFirstScreenAndCollapsible(t *testing.T) {
	needsLarkLayer(t)
	const (
		mrURL          = "https://code.example.com/team/service-alpha/-/merge_requests/102"
		historicalDump = "Review pending items: 1. Callback gateway MR for team-a 2. Region-B phased rollout plan 3. Cluster-C stability audit 4. Security baseline checks 5. Weekly benchmark table 6. Migration track B 7. Workstation sync cleanup details"
		metricsDetail  = "Stage-1 full backfill (MR !56 merged -> build 1.0.0.29 deployed to cluster-b only, cluster-a untouched) succeeded (20/20 unique trace_id). Four-way readback confirmed 1,516/1,516 rows (zero duplicates, zero tmp_* leftovers, service-alpha 956 / service-beta 560). Reference: https://code.example.com/team/service-alpha/-/merge_requests/56"
	)

	cases := []struct {
		lang            i18n.Lang
		taskTitle       string
		headline        string
		options         []map[string]string
		recommend       string
		cost            string
		wantTitlePrefix string
		wantBadPrefix   string
		wantTag         string
		wantBadTag      string
		wantTakeBtn     string
	}{
		{
			lang:      i18n.ZhHans,
			taskTitle: "Region-B 独立线分阶段落地（阶段一补跑与阶段二定时日跑收口）",
			headline:  "阶段一补跑已达标，是否同步开启 Region-B 每日定时日跑并提交 365 天只读权限申请？",
			recommend: "全开并送审 !102",
			cost:      "暂不拍板不影响已落库数据，仅推迟明日 13:17 自动日跑与 MR !102 终审。",
			options: []map[string]string{
				{"label": "全开并送审 !102", "leads_to": "开启 cluster-b 每日 13:17 定时日跑、提交只读权限申请并发送 MR !102 终审请求（详细回读数据与审计追踪全部保存在下方折叠区）。"},
				{"label": "仅开日跑", "leads_to": "开启 cluster-b 每日 13:17 定时日跑并发送 MR !102 终审，跳过只读权限申请。"},
				{"label": "均暂缓", "leads_to": "仅发送 MR !102 终审，cluster-b 保持暂停且暂不提交权限申请。"},
			},
			wantTitlePrefix: "拍板：",
			wantBadPrefix:   "结论：",
			wantTag:         "待拍板",
			wantBadTag:      "结论",
			wantTakeBtn:     "按推荐来",
		},
		{
			lang:      i18n.En,
			taskTitle: "Region-B phased rollout (stage-1 backfill and stage-2 daily schedule)",
			headline:  "Stage-1 backfill passed. Enable Region-B daily schedule and submit the 365-day read-only access request?",
			recommend: "Enable all + review !102",
			cost:      "Waiting keeps existing rows intact and only delays tomorrow's 13:17 daily run and MR !102 review.",
			options: []map[string]string{
				{"label": "Enable all + review !102", "leads_to": "Resume cluster-b daily 13:17 schedule, submit read-only access request, and send MR !102 for final review across service-alpha."},
				{"label": "Daily schedule only", "leads_to": "Resume cluster-b daily schedule and send MR !102 for review, skipping the read-only access request."},
				{"label": "Hold both", "leads_to": "Send MR !102 for review only while keeping cluster-b paused and skipping the access request."},
			},
			wantTitlePrefix: "Decide: ",
			wantBadPrefix:   "Conclusion: ",
			wantTag:         "To decide",
			wantBadTag:      "Conclusion",
			wantTakeBtn:     "Take the recommendation",
		},
		{
			lang:      i18n.Ja,
			taskTitle: "Region-B 段階的ロールアウト（フェーズ1補完と日次スケジュール）",
			headline:  "フェーズ1検証が完了しました。Region-B の日次実行と 365 日読み取り専用権限申請をまとめて進めますか？",
			recommend: "すべて有効化",
			cost:      "保留しても既存データに影響はなく、明日の 13:17 実行と MR !102 レビューのみ遅延します。",
			options: []map[string]string{
				{"label": "すべて有効化", "leads_to": "cluster-b の日次実行を再開し、読み取り専用権限を申請して MR !102 をレビュー送信します。"},
				{"label": "日次実行のみ", "leads_to": "cluster-b の日次実行を再開し MR !102 を送信、権限申請は見送ります。"},
				{"label": "両方保留", "leads_to": "MR !102 のレビュー送信のみ行い、日次実行と権限申請は保留します。"},
			},
			wantTitlePrefix: "判断：",
			wantBadPrefix:   "結論：",
			wantTag:         "判断待ち",
			wantBadTag:      "結論",
			wantTakeBtn:     "おすすめで進める",
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			s, f, todo, posts, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = string(tc.lang)
			f.mu.Unlock()
			ctx := context.Background()
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].Title = tc.taskTitle
			s.todos.mu.Unlock()

			// Inject the 7-topic historical brief.Request.Text and active Stands to verify neither
			// dumps inline onto the first screen.
			askedAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
			s.tbriefs.mu.Lock()
			if tb := s.tbriefs.briefs[s.tbriefs.links[todo.ID].Brief]; tb != nil {
				tb.rec.StartedBy = briefByOwner
				tb.rec.Request = &BriefRequest{Text: historicalDump, At: askedAt}
			}
			s.tbriefs.mu.Unlock()
			s.putWork(ctx, dbWorkBlocked("box", "s1", "MR !102 ready, cluster-b suspended pending owner confirmation"))

			waitsForReview(t, s, f, todo.ID, "Ready for owner decision.")
			before := len(posts())
			reviewTask(t, s, todo.ID, map[string]any{
				"verdict":         "needs_user",
				"why_owner":       whyVisible,
				"headline":        tc.headline,
				"evidence_detail": metricsDetail,
				"recommend":       tc.recommend,
				"options":         tc.options,
				"cost_of_waiting": tc.cost,
				"link":            mrURL,
			})

			after := posts()[before:]
			if len(after) != 1 {
				t.Fatalf("posted %d cards, want 1", len(after))
			}
			var card renderedCard
			if err := json.Unmarshal([]byte(after[0]), &card); err != nil {
				t.Fatalf("unmarshal CardKit JSON: %v\n%s", err, after[0])
			}
			if card.Schema != "2.0" || card.Header == nil {
				t.Fatalf("unexpected card header/schema: %+v", card)
			}
			// 1. Distinct Decision Header & Tag (not Conclusion).
			if card.Header.Template != "orange" {
				t.Errorf("header template = %q, want orange", card.Header.Template)
			}
			if !strings.Contains(card.Header.Title.Content, tc.wantTitlePrefix) || strings.Contains(card.Header.Title.Content, tc.wantBadPrefix) {
				t.Errorf("header title = %q, want prefix %q without %q", card.Header.Title.Content, tc.wantTitlePrefix, tc.wantBadPrefix)
			}
			if len(card.Header.TextTagList) != 1 || card.Header.TextTagList[0].Text.Content != tc.wantTag || card.Header.TextTagList[0].Text.Content == tc.wantBadTag {
				t.Errorf("header tags = %+v, want single exact unclipped tag %q", card.Header.TextTagList, tc.wantTag)
			}
			if strings.Contains(card.Header.TextTagList[0].Text.Content, "…") {
				t.Errorf("header tag truncated: %q", card.Header.TextTagList[0].Text.Content)
			}

			// 2. Inspect element layout: visible body <= 200 runes before buttons, buttons reachable,
			// collapsible_panel collapsed by default holding metrics + raw URL + historical request.
			btnIdx, panelIdx := -1, -1
			visibleRunes := 0
			var visibleTexts []string
			var panelContent string
			var buttonLabels []string
			hasOverflow := false

			for i, el := range card.Body.Elements {
				tag, _ := el["tag"].(string)
				switch tag {
				case "markdown":
					content, _ := el["content"].(string)
					if btnIdx < 0 {
						visibleRunes += visibleCardMarkdownRunes(content)
						visibleTexts = append(visibleTexts, content)
					}
				case "column_set":
					if btnIdx < 0 {
						btnIdx = i
					}
					cols, _ := el["columns"].([]any)
					for _, rawCol := range cols {
						col, _ := rawCol.(map[string]any)
						els, _ := col["elements"].([]any)
						for _, rawBtn := range els {
							b, _ := rawBtn.(map[string]any)
							switch b["tag"] {
							case "button":
								txt, _ := b["text"].(map[string]any)
								buttonLabels = append(buttonLabels, txt["content"].(string))
							case "overflow":
								hasOverflow = true
							}
						}
					}
				case "collapsible_panel":
					panelIdx = i
					if expanded, ok := el["expanded"].(bool); !ok || expanded {
						t.Errorf("collapsible_panel must default to expanded=false, got %v", el["expanded"])
					}
					panelEls, _ := el["elements"].([]any)
					for _, pe := range panelEls {
						pm, _ := pe.(map[string]any)
						if c, ok := pm["content"].(string); ok {
							panelContent += c + "\n"
						}
					}
				}
			}

			if btnIdx < 0 {
				t.Fatalf("decision card missing action buttons row:\n%s", after[0])
			}
			if panelIdx < 0 {
				t.Fatalf("decision card missing collapsible_panel:\n%s", after[0])
			}
			if visibleRunes > decisionCardFirstScreenMaxRunes {
				t.Errorf("visible first-screen runes before buttons = %d, want <= %d\nvisible blocks:\n%s",
					visibleRunes, decisionCardFirstScreenMaxRunes, strings.Join(visibleTexts, "\n---\n"))
			}

			// Verify zero mid-word cuts across title, visible body, and buttons.
			allSource := tc.taskTitle + " " + tc.headline + " " + tc.cost + " " + metricsDetail
			for _, o := range tc.options {
				allSource += " " + o["label"] + " " + o["leads_to"]
			}
			assertNoMidWordCut(t, "header title", card.Header.Title.Content, tc.taskTitle)
			for _, vt := range visibleTexts {
				assertNoMidWordCut(t, "visible body", vt, allSource)
			}
			for _, bl := range buttonLabels {
				assertNoMidWordCut(t, "button label", bl, allSource)
			}

			// Verify historical multi-topic dump, raw URL, and metrics are NEVER inline on first screen,
			// and ALL live safely inside collapsible_panel without mid-word cuts!
			firstScreenJoined := strings.Join(visibleTexts, "\n")
			for _, forbidden := range []string{"Callback gateway MR", "Migration track B", "1,516/1,516", "1.0.0.29", mrURL} {
				if strings.Contains(firstScreenJoined, forbidden) {
					t.Errorf("first screen leaked %q:\n%s", forbidden, firstScreenJoined)
				}
			}
			for _, inPanel := range []string{"1,516/1,516", "1.0.0.29", "Callback gateway MR", "Migration track B", mrURL} {
				if !strings.Contains(panelContent, inPanel) {
					t.Errorf("collapsible_panel missing %q:\n%s", inPanel, panelContent)
				}
			}
			if strings.Contains(panelContent, "Works…") {
				t.Errorf("collapsible_panel request quote suffered mid-word truncation:\n%s", panelContent)
			}

			// Verify primary recommended button, secondary option buttons, and overflow menu are all present.
			if len(buttonLabels) != 3 || buttonLabels[0] != tc.wantTakeBtn || !hasOverflow {
				t.Errorf("buttons=%v overflow=%v, want 3 buttons starting with %q plus overflow menu", buttonLabels, hasOverflow, tc.wantTakeBtn)
			}
		})
	}
}

// TestDecisionSchemaHeadlineAndEvidenceDetailSplit verifies both the new headline+evidence_detail
// input contract, legacy reason-only backward compatibility, Web API preservation, and on-the-fly
// rendering of pre-M2 persisted asks.
func TestDecisionSchemaHeadlineAndEvidenceDetailSplit(t *testing.T) {
	needsLarkLayer(t)

	t.Run("new headline and evidence_detail without legacy reason", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Checks passed; waiting for owner confirmation.")
		const (
			head   = "Enable Region-B automated daily schedule?"
			detail = "Stage-1 verification: build 1.0.0.29 processed 1,516 rows with 0 duplicates on cluster-b."
		)
		before := len(posts())
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyPriority,
			"headline":        head,
			"evidence_detail": detail,
			"recommend":       "Enable schedule",
			"options": []map[string]string{
				{"label": "Enable schedule", "leads_to": "Starts daily 13:17 run on cluster-b."},
				{"label": "Keep paused", "leads_to": "Leaves cluster-b suspended until manual trigger."},
			},
			"cost_of_waiting": "Delays tomorrow's scheduled run by 24h.",
		})
		a := askOf(s, todo.ID)
		if a == nil || a.Headline != head || a.EvidenceDetail != detail || a.Reason != head {
			t.Fatalf("ask = %+v, want headline=%q detail=%q reason=%q", a, head, detail, head)
		}
		// Web / API listedAsk.question preserves both headline and evidence_detail (no Web degradation).
		ask := listedAsk(t, s, todo.ID)
		if ask == nil || ask["question"] != head+"\n\n"+detail {
			t.Fatalf("listed ask.question = %v, want headline + evidence_detail", ask["question"])
		}
		// Feishu card keeps evidence_detail inside collapsible_panel only.
		after := posts()[before:]
		if len(after) != 1 || !strings.Contains(after[0], `"tag":"collapsible_panel"`) || !strings.Contains(after[0], detail) {
			t.Fatalf("expected collapsible_panel with detail:\n%v", after)
		}
	})

	t.Run("legacy long reason splits cleanly without mid-word cut and preserves full question", func(t *testing.T) {
		s, f, todo, posts, _ := conclusionService(t, false)
		waitsForReview(t, s, f, todo.ID, "Long legacy rationale.")
		legacyReason := "Stage-1 backfill verified 1,516 rows on build 1.0.0.29 at 13:17 with zero duplicates across service-alpha. Should we enable the daily cluster-b sync schedule and submit the 365-day read-only access request via https://code.example.com/team/service-alpha/-/merge_requests/102 now?"
		before := len(posts())
		reviewTask(t, s, todo.ID, map[string]any{
			"verdict":         "needs_user",
			"why_owner":       whyVisible,
			"reason":          legacyReason,
			"recommend":       "Approve both",
			"cost_of_waiting": "Delays tomorrow's sync.",
			"options": []map[string]string{
				{"label": "Approve both", "leads_to": "Enables schedule and submits read-only access."},
				{"label": "Schedule only", "leads_to": "Enables schedule and skips access request."},
			},
		})
		a := askOf(s, todo.ID)
		if a == nil {
			t.Fatal("missing ask")
		}
		if n := utf8.RuneCountInString(a.Headline); n == 0 || n > decisionHeadlineMaxRunes {
			t.Fatalf("headline len=%d, want 1..%d (%q)", n, decisionHeadlineMaxRunes, a.Headline)
		}
		// Sentence boundary split keeps first complete sentence cleanly with no ellipsis.
		wantHead := "Stage-1 backfill verified 1,516 rows on build 1.0.0.29 at 13:17 with zero duplicates across service-alpha."
		if a.Headline != wantHead {
			t.Fatalf("headline = %q, want clean sentence split %q", a.Headline, wantHead)
		}
		if !strings.Contains(a.EvidenceDetail, "https://code.example.com/team/service-alpha/-/merge_requests/102") {
			t.Fatalf("overflow missing from EvidenceDetail: %q", a.EvidenceDetail)
		}
		// Full legacy reason preserved on API for Web/Android/Apple.
		if ask := listedAsk(t, s, todo.ID); ask == nil || ask["question"] != legacyReason {
			t.Fatalf("listed ask.question = %v, want full legacy reason", ask["question"])
		}
		after := posts()[before:]
		if len(after) != 1 || !strings.Contains(after[0], `"tag":"collapsible_panel"`) {
			t.Fatalf("legacy long reason did not produce collapsible_panel:\n%v", after)
		}
	})

	t.Run("pre-M2 persisted ask without Headline splits on the fly", func(t *testing.T) {
		s, _, todo, _, _ := conclusionService(t, false)
		legacyAsk := acceptAsk{
			Conclusion: true,
			Outcome:    outcomeDecide,
			Reason:     "Release pipeline finished verification on cluster-b build 1.0.0.29 with 1,516 rows confirmed. Approve promoting service-alpha-controller to scheduled daily execution and submitting read-only access?",
			Recommend:  "Approve",
			WhyOwner:   whyVisible,
			Options: []DecisionOption{
				{Label: "Approve", LeadsTo: "Enables daily schedule."},
				{Label: "Hold", LeadsTo: "Keeps schedule paused."},
			},
			CostOfWaiting: "Delays next cycle.",
			AskedAt:       time.Now().UTC(),
		}
		js := s.conclusionCard(context.Background(), todo, legacyAsk).JSON()
		var card renderedCard
		if err := json.Unmarshal([]byte(js), &card); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(js, `"tag":"collapsible_panel"`) || !strings.Contains(js, `"expanded":false`) {
			t.Fatalf("persisted pre-M2 ask missing collapsed panel:\n%s", js)
		}
		if !strings.Contains(js, "service-alpha-controller") {
			t.Fatalf("persisted pre-M2 ask lost detail text:\n%s", js)
		}
	})
}

// TestSplitDecisionTextBoundaries covers sentence, clause, word, URL, version, and number boundaries.
func TestSplitDecisionTextBoundaries(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		maxRunes int
		wantHead string
		wantRest string
	}{
		{
			name:     "short text unchanged",
			input:    "Enable Region-B daily schedule?",
			maxRunes: 120,
			wantHead: "Enable Region-B daily schedule?",
			wantRest: "",
		},
		{
			name:     "paragraph break split",
			input:    "Enable Region-B daily schedule?\n\nStage-1 backfill passed: 1,516 rows verified on build 1.0.0.29 with zero duplicates across service-alpha and service-beta.",
			maxRunes: 120,
			wantHead: "Enable Region-B daily schedule?",
			wantRest: "Stage-1 backfill passed: 1,516 rows verified on build 1.0.0.29 with zero duplicates across service-alpha and service-beta.",
		},
		{
			name:     "does not break inside version, thousands, or time",
			input:    "Build 1.0.0.29 verified 1,516 rows at 13:17. Next step is enabling cluster-b scheduled runs and auditing service-alpha metrics across every shard.",
			maxRunes: 120,
			wantHead: "Build 1.0.0.29 verified 1,516 rows at 13:17.",
			wantRest: "Next step is enabling cluster-b scheduled runs and auditing service-alpha metrics across every shard.",
		},
		{
			name:     "does not cut mid-word on English run-on",
			input:    "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for service-alpha-controller now",
			maxRunes: 120,
			wantHead: "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for…",
			wantRest: "Approve enabling the Region-B automated daily schedule and submitting the 365-day read-only access request for service-alpha-controller now",
		},
		{
			name:     "does not cut inside URL token",
			input:    "Confirm final approval and inspect the full diff at https://code.example.com/team/service-alpha/-/merge_requests/102 before rollout",
			maxRunes: 80,
			wantHead: "Confirm final approval and inspect the full diff at…",
			wantRest: "Confirm final approval and inspect the full diff at https://code.example.com/team/service-alpha/-/merge_requests/102 before rollout",
		},
		{
			name:     "CJK sentence boundary split",
			input:    "阶段一补跑已全部通过。具体明细：构建 1.0.0.29 在 cluster-b 回读 1,516/1,516 行零重复，零 tmp_* 残留，现待拍板是否开启每日定时日跑并提交只读权限申请。",
			maxRunes: 60,
			wantHead: "阶段一补跑已全部通过。",
			wantRest: "具体明细：构建 1.0.0.29 在 cluster-b 回读 1,516/1,516 行零重复，零 tmp_* 残留，现待拍板是否开启每日定时日跑并提交只读权限申请。",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			head, rest := splitDecisionText(tc.input, tc.maxRunes)
			if utf8.RuneCountInString(head) > tc.maxRunes {
				t.Errorf("head len=%d exceeds maxRunes=%d (%q)", utf8.RuneCountInString(head), tc.maxRunes, head)
			}
			if head != tc.wantHead {
				t.Errorf("head = %q, want %q", head, tc.wantHead)
			}
			if rest != tc.wantRest {
				t.Errorf("rest = %q, want %q", rest, tc.wantRest)
			}
			assertNoMidWordCut(t, tc.name, head, tc.input)
		})
	}

	t.Run("appendDecisionDetail preserves paragraphs when capped", func(t *testing.T) {
		p1 := "First verification paragraph: build 1.0.0.29 passed all checks on cluster-b."
		p2 := strings.Repeat("Detailed verification metrics and checklist line. ", 60)
		got := appendDecisionDetail(p1, p2)
		if utf8.RuneCountInString(got) > decisionEvidenceMaxRunes {
			t.Errorf("capped detail runes = %d, want <= %d", utf8.RuneCountInString(got), decisionEvidenceMaxRunes)
		}
		if !strings.HasPrefix(got, p1+"\n\n") {
			t.Errorf("expected paragraph break preserved after first paragraph, got prefix %q", clip(got, 120))
		}
		assertNoMidWordCut(t, "capped detail", got, p1+"\n\n"+p2)
	})
}

// TestNonDecisionConclusionCardsUnchanged ensures done and cannot conclusion cards keep their
// Conclusion title prefix, Conclusion tag, and flat layout without collapsible regressions.
func TestNonDecisionConclusionCardsUnchanged(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct {
		lang      i18n.Lang
		outcome   string
		wantTitle string
		wantTag   string
		wantColor string
	}{
		{i18n.ZhHans, outcomeDone, "结论：", "结论", "green"},
		{i18n.ZhHans, outcomeCannot, "结论：", "结论", "red"},
		{i18n.En, outcomeDone, "Conclusion: ", "Conclusion", "green"},
		{i18n.En, outcomeCannot, "Conclusion: ", "Conclusion", "red"},
		{i18n.Ja, outcomeDone, "結論：", "結論", "green"},
		{i18n.Ja, outcomeCannot, "結論：", "結論", "red"},
	} {
		t.Run(string(tc.lang)+"/"+tc.outcome, func(t *testing.T) {
			s, f, todo, _, _ := conclusionService(t, false)
			f.mu.Lock()
			f.hello.Locale = string(tc.lang)
			f.mu.Unlock()
			ask := acceptAsk{
				Conclusion: true,
				Outcome:    tc.outcome,
				Reason:     "Verified end-to-end.",
				Link:       "https://code.example.com/team/service-alpha/-/merge_requests/102",
				AskedAt:    time.Now().UTC(),
			}
			js := s.conclusionCard(context.Background(), todo, ask).JSON()
			var card renderedCard
			if err := json.Unmarshal([]byte(js), &card); err != nil {
				t.Fatal(err)
			}
			if card.Header == nil || card.Header.Template != tc.wantColor {
				t.Fatalf("header = %+v, want color %q", card.Header, tc.wantColor)
			}
			if !strings.Contains(card.Header.Title.Content, tc.wantTitle) {
				t.Errorf("title = %q, want %q", card.Header.Title.Content, tc.wantTitle)
			}
			if len(card.Header.TextTagList) != 1 || card.Header.TextTagList[0].Text.Content != tc.wantTag {
				t.Errorf("tags = %+v, want %q", card.Header.TextTagList, tc.wantTag)
			}
			if strings.Contains(js, "collapsible_panel") {
				t.Errorf("non-decision conclusion card should not add collapsible_panel:\n%s", js)
			}
		})
	}
}

// TestDecisionCardEndedStateHidesButtonsKeepsCollapsible ensures answered decisions turn grey,
// remove action buttons, keep their collapsed detail panel, and show the resolution note.
func TestDecisionCardEndedStateHidesButtonsKeepsCollapsible(t *testing.T) {
	needsLarkLayer(t)
	s, _, todo, _, _ := conclusionService(t, false)
	now := time.Now().UTC()
	ask := acceptAsk{
		Conclusion:     true,
		Outcome:        outcomeDecide,
		Headline:       "Enable Region-B daily schedule?",
		Reason:         "Enable Region-B daily schedule?",
		EvidenceDetail: "Stage-1 backfill passed: 1,516 rows verified.",
		Recommend:      "Enable",
		WhyOwner:       whyPriority,
		Options: []DecisionOption{
			{Label: "Enable", LeadsTo: "Starts daily run."},
			{Label: "Hold", LeadsTo: "Keeps paused."},
		},
		CostOfWaiting: "Delays next run.",
		Link:          "https://code.example.com/team/service-alpha/-/merge_requests/102",
		AskedAt:       now.Add(-time.Minute),
		AcceptedAt:    now,
		Chosen:        "Enable",
		OptionTaken:   true,
	}
	js := s.conclusionCard(context.Background(), todo, ask).JSON()
	var card renderedCard
	if err := json.Unmarshal([]byte(js), &card); err != nil {
		t.Fatal(err)
	}
	if card.Header == nil || card.Header.Template != "grey" || card.Header.TextTagList[0].Color != "neutral" {
		t.Fatalf("ended decision header = %+v, want grey header + neutral tag", card.Header)
	}
	if strings.Contains(js, `"tag":"button"`) || strings.Contains(js, `"tag":"overflow"`) {
		t.Errorf("ended decision card should not render action buttons:\n%s", js)
	}
	if !strings.Contains(js, `"tag":"collapsible_panel"`) || !strings.Contains(js, `"expanded":false`) {
		t.Errorf("ended decision card should retain collapsed detail panel:\n%s", js)
	}
}

// TestDecisionTightOptionAndCostBudgets verifies 80-rune caps on leads_to and cost_of_waiting:
// concise <=80-rune values pass through verbatim, while longer inputs split safely on word/sentence
// boundaries without mid-word truncation and route their full text into EvidenceDetail/collapsible_panel.
func TestDecisionTightOptionAndCostBudgets(t *testing.T) {
	needsLarkLayer(t)
	s, f, todo, posts, _ := conclusionService(t, false)
	waitsForReview(t, s, f, todo.ID, "Ready for option budget check.")
	const (
		shortLeads = "Enables daily schedule on cluster-b."
		longLeads  = "Enables daily automated schedule on cluster-b at 13:17, notifies reviewers on service-alpha, and queues follow-up verification."
		longCost   = "Holding this decision delays tomorrow's 13:17 cluster-b scheduled rollout and pushes downstream verification back by 24 hours."
	)
	before := len(posts())
	reviewTask(t, s, todo.ID, map[string]any{
		"verdict":         "needs_user",
		"why_owner":       whyPriority,
		"headline":        "Approve Region-B daily schedule?",
		"recommend":       "Enable all",
		"cost_of_waiting": longCost,
		"options": []map[string]string{
			{"label": "Enable all", "leads_to": longLeads},
			{"label": "Minimal", "leads_to": shortLeads},
		},
	})
	a := askOf(s, todo.ID)
	if a == nil || len(a.Options) != 2 {
		t.Fatalf("unexpected ask: %+v", a)
	}
	if a.Options[1].LeadsTo != shortLeads {
		t.Errorf("short leads_to altered: got %q, want %q", a.Options[1].LeadsTo, shortLeads)
	}
	if n := utf8.RuneCountInString(a.Options[0].LeadsTo); n == 0 || n > decisionOptionLeadsToMaxRunes {
		t.Errorf("long leads_to len=%d, want 1..%d (%q)", n, decisionOptionLeadsToMaxRunes, a.Options[0].LeadsTo)
	}
	if n := utf8.RuneCountInString(a.CostOfWaiting); n == 0 || n > decisionCostOfWaitingMaxRunes {
		t.Errorf("long cost_of_waiting len=%d, want 1..%d (%q)", n, decisionCostOfWaitingMaxRunes, a.CostOfWaiting)
	}
	assertNoMidWordCut(t, "long leads_to", a.Options[0].LeadsTo, longLeads)
	assertNoMidWordCut(t, "long cost_of_waiting", a.CostOfWaiting, longCost)
	for _, want := range []string{longLeads, longCost} {
		if !strings.Contains(a.EvidenceDetail, want) {
			t.Errorf("EvidenceDetail missing overflow %q:\n%s", want, a.EvidenceDetail)
		}
	}
	after := posts()[before:]
	if len(after) != 1 || !strings.Contains(after[0], `"tag":"collapsible_panel"`) || !strings.Contains(after[0], longLeads) || !strings.Contains(after[0], longCost) {
		t.Fatalf("card collapsible_panel missing full overflow:\n%v", after)
	}
}

func dbWorkBlocked(machine, session, did string) db.SessionWork {
	return db.SessionWork{
		MachineID: machine,
		SessionID: session,
		Work: proto.WorkState{
			Line:     "Waiting on owner decision",
			Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Did: []string{did}},
		},
	}
}
