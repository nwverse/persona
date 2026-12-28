package curate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func authoredDocUnit(t *testing.T, signals []string, summary, content string) Unit {
	t.Helper()
	kb := docKB(docSpec{
		id:      "authored-doc",
		updated: obsDay1.Add(time.Hour),
		signals: signals,
		summary: summary,
		content: content,
	})
	us, err := obsCurator(t, kb).units(context.Background(), "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("units: %d, %v", len(us), err)
	}
	return us[0]
}

func lineMatching(t *testing.T, u Unit, sub string) norm.Line {
	t.Helper()
	for _, l := range u.Lines {
		if strings.Contains(l.Body, sub) {
			return l
		}
	}
	t.Fatalf("no line matching %q in %+v", sub, u.Lines)
	return norm.Line{}
}

func decideDocUnit(u Unit) triage.Decision {
	return triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, Who: u.Who}, Defaults().triage())
}

func TestAuthoredDocEndToEndAttributionAndTriage(t *testing.T) {
	var longNumbered []string
	longNumbered = append(longNumbered, "# Seasonal Greenhouse Checklist")
	for i := 1; i <= 16; i++ {
		longNumbered = append(longNumbered, fmt.Sprintf("%d. Inspect irrigation line %d, verify soil moisture readings, and record temperature logs.", i, i))
	}

	cases := []struct {
		name      string
		signals   []string
		summary   string
		content   string
		ownSubs   []string
		otherSubs []string
		wantTier  string
		wantScore float64
	}{
		{
			name:      "authored doc attributes own lines and leaves quotes, code fences and hub summary unattributed",
			signals:   []string{"authored"},
			summary:   "Hub summary: a herb bed plan.",
			content:   "My plan for the herb bed starts with basil.\n\n> The handbook says to sow herbs in spring.\n> Keep the soil moist.\n\n```text\n🤖 Generated with [Claude Code]\n```\n\nThe second paragraph is my own conclusion.",
			ownSubs:   []string{"herb bed starts with basil", "second paragraph is my own"},
			otherSubs: []string{"Hub summary", "handbook says to sow", "Keep the soil moist", "Generated with"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:      "non-authored doc leaves all lines unattributed and stays engaged",
			signals:   []string{"mentions"},
			content:   "My plan for the herb bed starts with basil.",
			otherSubs: []string{"herb bed starts with basil"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "authored doc whose body is already inside hub summary stays engaged",
			signals:   []string{"authored"},
			summary:   "My plan for the herb bed starts with basil.",
			content:   "My plan for the herb bed starts with basil.",
			otherSubs: []string{"herb bed starts with basil"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "long authored numbered list gets TierOwn and long base score",
			signals:   []string{"authored"},
			content:   strings.Join(longNumbered, "\n"),
			ownSubs:   []string{"Seasonal Greenhouse Checklist", "Inspect irrigation line 1,", "Inspect irrigation line 16,"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredLongDocScore,
		},
		{
			name:      "authored doc with structured fields, timestamp field, and leading rule stays own",
			signals:   []string{"authored"},
			content:   "---\n# 本周重点\n- 推进飞书文档归属改造\n---\n时间：2026-03-10 10:00\n背景：整理文档归属规则。\n目标：通篇本人文档归本人。",
			ownSubs:   []string{"本周重点", "时间：2026-03-10 10:00", "背景：整理文档归属规则", "目标：通篇本人文档归本人"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:      "human openings like Here is a summary and self-organized Chinese stay own",
			signals:   []string{"authored"},
			content:   "Here is a summary of our Q4 architecture decisions.\n\n以下是我整理的本周架构评审结论：\nWe will keep the storage layer simple.",
			ownSubs:   []string{"Here is a summary", "以下是我整理的", "keep the storage layer simple"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:      "drafted doc with trailing agent footer stays wholly unattributed at engaged tier (no Ghost speaker)",
			signals:   []string{"authored"},
			content:   "Drafted overview of the trellis spacing.\nDrafted watering schedule for summer.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)",
			otherSubs: []string{"Drafted overview", "Drafted watering", "Generated with"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "doc with yaml front matter stays wholly unattributed at engaged tier",
			signals:   []string{"authored"},
			content:   "---\ntitle: Weekly Update\nauthor: Sample\n---\n以下是帮你整理的周报草稿，可以直接发给团队：\n\n第一段代写正文。",
			otherSubs: []string{"title: Weekly Update", "以下是帮你整理", "第一段代写正文"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "doc with forwarded mail stays wholly unattributed at engaged tier",
			signals:   []string{"authored"},
			content:   "My own review note before forwarding.\n----- 原始邮件 -----\nForwarded summary line.",
			otherSubs: []string{"My own review note", "原始邮件", "Forwarded summary line"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "doc with pasted same-day chat stays wholly unattributed at engaged tier",
			signals:   []string{"authored"},
			content:   "My takeaway.\n张三 14:23\n我觉得这个方案风险太大，先别上线。",
			otherSubs: []string{"My takeaway", "张三 14:23", "风险太大"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "doc with pasted at-reply stays wholly unattributed at engaged tier",
			signals:   []string{"authored"},
			content:   "My note.\n回复 @张三：不同意这个方案，建议立刻回滚。",
			otherSubs: []string{"My note", "回复 @张三"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "whole-body quote leaves authored doc at engaged tier",
			signals:   []string{"authored"},
			content:   "> Quoted handbook paragraph one.\n> Quoted handbook paragraph two.",
			otherSubs: []string{"Quoted handbook paragraph one", "Quoted handbook paragraph two"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := authoredDocUnit(t, tc.signals, tc.summary, tc.content)
			for _, l := range u.Lines {
				if l.Speaker == voice.Ghost {
					t.Errorf("doc path must not label any line as Ghost: %+v", l)
				}
			}
			for _, sub := range tc.ownSubs {
				l := lineMatching(t, u, sub)
				if l.Speaker != norm.Me || u.Who[l.N] != entry.WhoSelf || u.WhoWhy[l.N] != speaker.WhySelf || u.WhoAuthority[l.N] != entry.AuthDirectSelfStatement {
					t.Errorf("own %q: speaker=%q who=%q why=%q auth=%q", sub, l.Speaker, u.Who[l.N], u.WhoWhy[l.N], u.WhoAuthority[l.N])
				}
				if r := voice.Role(l, ""); r != voice.RoleUser {
					t.Errorf("own %q: role=%q, want user", sub, r)
				}
			}
			for _, sub := range tc.otherSubs {
				l := lineMatching(t, u, sub)
				if l.Speaker != "" || u.Who[l.N] != "" || voice.Role(l, "") == voice.RoleUser {
					t.Errorf("other %q: speaker=%q who=%q role=%q", sub, l.Speaker, u.Who[l.N], voice.Role(l, ""))
				}
			}
			d := decideDocUnit(u)
			if d.Tier != tc.wantTier || d.Score != tc.wantScore {
				t.Errorf("triage: tier=%q score=%v, want %q / %v", d.Tier, d.Score, tc.wantTier, tc.wantScore)
			}
		})
	}
}

func TestAuthoredDocSuspectReasonLoggingIsContentFree(t *testing.T) {
	kb := docKB(
		docSpec{id: "secret-doc-1", updated: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "SecretTitleAlpha\n----- 原始邮件 -----\nSecretBodyAlpha"},
		docSpec{id: "secret-doc-2", updated: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "SecretTitleBeta\n转发自 张三\nSecretBodyBeta"},
		docSpec{id: "secret-doc-3", updated: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "张三 14:23\nSecretChatGamma"},
		docSpec{id: "clean-doc-4", updated: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "Plain own notes without suspect markers."},
		docSpec{id: "mentions-doc-5", updated: obsDay1.Add(time.Hour), signals: []string{"mentions"}, content: "----- 原始邮件 -----\nNot authored, must not be counted."},
	)
	var logs []string
	c := obsCurator(t, kb)
	c.Logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	if _, err := c.units(context.Background(), "2026-03-10"); err != nil {
		t.Fatalf("units: %v", err)
	}
	joined := strings.Join(logs, "\n")
	want := "read 2026-03-10: authored doc attribution held: chat=1 forward=2"
	if !strings.Contains(joined, want) {
		t.Fatalf("logs missing %q:\n%s", want, joined)
	}
	for _, leak := range []string{"SecretTitleAlpha", "SecretBodyAlpha", "SecretTitleBeta", "SecretBodyBeta", "SecretChatGamma", "secret-doc-"} {
		if strings.Contains(joined, leak) {
			t.Errorf("suspect log leaked %q:\n%s", leak, joined)
		}
	}
}
