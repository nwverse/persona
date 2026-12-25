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
		ghostSubs []string
		wantTier  string
		wantScore float64
	}{
		{
			name:    "authored doc attributes own lines and leaves quotes, chat and hub summary unattributed",
			signals: []string{"authored"},
			summary: "Hub summary: a herb bed plan.",
			content: "My plan for the herb bed starts with basil.\n\n> The handbook says to sow herbs in spring.\n> Keep the soil moist.\n\nThe second paragraph is my own conclusion.\n10:02 Sam Example: sow in april",
			ownSubs: []string{"herb bed starts with basil", "second paragraph is my own"},
			otherSubs: []string{
				"Hub summary",
				"handbook says to sow",
				"Keep the soil moist",
				"Sam Example: sow in april",
			},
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
			name:      "human openings like Here is a summary and self-organized Chinese keep own attribution",
			signals:   []string{"authored"},
			content:   "Here is a summary of our Q4 architecture decisions.\n\n以下是我整理的本周架构评审结论：\nWe will keep the storage layer simple.",
			ownSubs:   []string{"Here is a summary", "以下是我整理的", "keep the storage layer simple"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:      "multi-line drafted doc with trailing agent footer marks whole doc ghost and keeps engaged tier",
			signals:   []string{"authored"},
			content:   "Drafted overview of the trellis spacing.\nDrafted watering schedule for summer.\n\nDrafted closing checklist.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)",
			ghostSubs: []string{"Drafted overview", "Drafted watering", "Drafted closing", "Generated with"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "five-line yaml front matter followed by Chinese hand-over marks candidate body ghost and keeps engaged tier",
			signals:   []string{"authored"},
			content:   "---\ntitle: Weekly Update\nauthor: Sample\ndate: 2026-03-10\n---\n以下是帮你整理的周报草稿，可以直接发给团队：\n\n第一段代写正文。\n第二段代写正文。",
			otherSubs: []string{"title: Weekly Update"},
			ghostSubs: []string{"以下是帮你整理", "第一段代写正文", "第二段代写正文"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "forwarded mail carrying agent footer preserves user prose before separator",
			signals:   []string{"authored"},
			content:   "My own review note before forwarding.\n----- 原始邮件 -----\nForwarded summary line.\n🤖 Generated with [Claude Code](https://claude.com/claude-code)",
			ownSubs:   []string{"My own review note"},
			otherSubs: []string{"原始邮件", "Forwarded summary line", "Generated with"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:    "middle ghostwriting trace in long doc excludes only middle paragraph",
			signals: []string{"authored"},
			content: strings.Join([]string{
				"Opening line 1 of my guide.",
				"Opening line 2 of my guide.",
				"Opening line 3 of my guide.",
				"Opening line 4 of my guide.",
				"Opening line 5 of my guide.",
				"",
				"Sample block pasted mid-doc.",
				"Drafted by Claude for comparison.",
				"",
				"Closing line 1 of my guide.",
				"Closing line 2 of my guide.",
				"Closing line 3 of my guide.",
				"Closing line 4 of my guide.",
				"Closing line 5 of my guide.",
			}, "\n"),
			ownSubs:   []string{"Opening line 1", "Closing line 5"},
			ghostSubs: []string{"Sample block pasted", "Drafted by Claude"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
		{
			name:      "whole-body quote leaves authored doc at engaged tier",
			signals:   []string{"authored"},
			content:   "> Quoted handbook paragraph one.\n> Quoted handbook paragraph two.",
			otherSubs: []string{"Quoted handbook paragraph one", "Quoted handbook paragraph two"},
			wantTier:  triage.TierEngaged,
			wantScore: 65,
		},
		{
			name:      "fenced paste and unmarked reply list are unattributed while own intro stays self",
			signals:   []string{"authored"},
			content:   "Intro line about the trellis.\n```\nfenced paste line\n```\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n- First reply bullet.\nUnmarked reply text.",
			ownSubs:   []string{"Intro line about the trellis"},
			otherSubs: []string{"fenced paste line", "wrote:", "First reply bullet", "Unmarked reply text"},
			wantTier:  triage.TierOwn,
			wantScore: triage.AuthoredDocScore,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := authoredDocUnit(t, tc.signals, tc.summary, tc.content)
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
			for _, sub := range tc.ghostSubs {
				l := lineMatching(t, u, sub)
				if l.Speaker != voice.Ghost || u.Who[l.N] != "" || voice.Role(l, "") != voice.RoleAgentDraft {
					t.Errorf("ghost %q: speaker=%q who=%q role=%q", sub, l.Speaker, u.Who[l.N], voice.Role(l, ""))
				}
			}
			d := decideDocUnit(u)
			if d.Tier != tc.wantTier || d.Score != tc.wantScore {
				t.Errorf("triage: tier=%q score=%v, want %q / %v", d.Tier, d.Score, tc.wantTier, tc.wantScore)
			}
		})
	}
}
