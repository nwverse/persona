package triage

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

var tiersCfg = Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60, Tiers: true, EngagedDays: 30}

func docChat(id string, signals []string, content string, relevance int) Chat {
	return docChatBy(id, signals, content, relevance, norm.Me)
}

func docChatBy(id string, signals []string, content string, relevance int, bodySpeaker string) Chat {
	m := kbsrc.Meta{ID: id, Title: "Garden Handbook", Signals: signals, Content: content, Relevance: relevance}
	ls := []norm.Line{{N: 1, Body: "Garden Handbook"}}
	if content != "" {
		ls = append(ls, norm.Line{N: 2, Speaker: bodySpeaker, Body: docBodyLabel + content})
	}
	return Chat{Entity: "docs", Meta: m, Lines: ls}
}

func TestAuthoredDocTierAndScore(t *testing.T) {
	shortBody := "Notes on compost layering and bed rotation."
	longBody := strings.Repeat("Mulch keeps the soil cool. ", 60)
	if len(longBody) < AuthoredLongDocBytes {
		t.Fatal("longBody fixture must exceed AuthoredLongDocBytes")
	}

	cases := []struct {
		name       string
		chat       Chat
		cfg        Config
		wantAction string
		wantTier   string
		wantScore  float64
	}{
		{
			name:       "authored with short own body gets TierOwn and short base",
			chat:       docChat("d-short", []string{"authored"}, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierOwn,
			wantScore:  AuthoredDocScore,
		},
		{
			name:       "authored with long own body gets TierOwn and long base",
			chat:       docChat("d-long", []string{"authored"}, longBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierOwn,
			wantScore:  AuthoredLongDocScore,
		},
		{
			name:       "authored among other signals (case-insensitive) gets TierOwn",
			chat:       docChat("d-mixed", []string{"viewed", "Authored"}, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierOwn,
			wantScore:  AuthoredDocScore,
		},
		{
			name: "authored body present only in rendered lines gets TierOwn",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "d-lines-only", Signals: []string{"authored"}},
				Lines: []norm.Line{
					{N: 1, Body: "Garden Handbook"},
					{N: 2, Speaker: norm.Me, Body: docBodyLabel + "Seed starting calendar for the shaded beds."},
				},
			},
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierOwn,
			wantScore:  AuthoredDocScore,
		},
		{
			name:       "authored without body keeps trunk tier and score",
			chat:       docChat("d-empty", []string{"authored"}, "", 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  58,
		},
		{
			name:       "authored with placeholder body keeps trunk tier and score",
			chat:       docChat("d-placeholder", []string{"authored"}, "n/a", 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  58,
		},
		{
			name: "authored body only in hub summary keeps trunk tier and score",
			chat: Chat{
				Entity: "docs",
				Meta:   kbsrc.Meta{ID: "d-summary-only", Title: "Garden Handbook", Signals: []string{"authored"}, Content: shortBody},
				Lines:  []norm.Line{{N: 1, Body: "Garden Handbook"}, {N: 2, Body: shortBody}},
			},
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name:       "authored with only quoted/unattributed body keeps trunk tier and score",
			chat:       docChatBy("d-quoted", []string{"authored"}, shortBody, 0, ""),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name:       "authored with only ghostwritten body keeps trunk tier and score",
			chat:       docChatBy("d-ghost", []string{"authored"}, shortBody, 0, voice.Ghost),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name: "authored whose body lines are all removed by private filter keeps trunk tier and score",
			chat: docChat("d-private", []string{"authored"}, shortBody, 0),
			cfg: func() Config {
				c := tiersCfg
				c.Private = []string{"compost"}
				return c
			}(),
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name:       "mentions-only doc keeps trunk tier and score",
			chat:       docChat("d-mentions", []string{"mentions"}, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name:       "comment_mentions doc keeps trunk tier and score",
			chat:       docChat("d-comment", []string{"comment_mentions"}, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  65,
		},
		{
			name:       "viewed-only doc with content keeps trunk tier and score",
			chat:       docChat("d-viewed", []string{"viewed"}, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  55,
		},
		{
			name:       "viewed-only doc without content stays DigestOnly",
			chat:       docChat("d-viewed-empty", []string{"viewed"}, "", 0),
			cfg:        tiersCfg,
			wantAction: DigestOnly,
			wantTier:   TierEngaged,
			wantScore:  15,
		},
		{
			name:       "no signals keeps trunk tier and score",
			chat:       docChat("d-nosig", nil, shortBody, 0),
			cfg:        tiersCfg,
			wantAction: Include,
			wantTier:   TierEngaged,
			wantScore:  55,
		},
		{
			name:       "tiers off still assigns authored base score with empty tier",
			chat:       docChat("d-notiers", []string{"authored"}, shortBody, 0),
			cfg:        cfg,
			wantAction: Include,
			wantTier:   "",
			wantScore:  AuthoredDocScore,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.chat, tc.cfg)
			if d.Rule != DDoc || d.Action != tc.wantAction || d.Tier != tc.wantTier || d.Score != tc.wantScore {
				t.Errorf("got rule=%s action=%s tier=%q score=%v, want DDoc/%s/%q/%v",
					d.Rule, d.Action, d.Tier, d.Score, tc.wantAction, tc.wantTier, tc.wantScore)
			}
		})
	}
}

func TestAuthoredDocLongBaseCountsOwnLinesOnly(t *testing.T) {
	c := docChat("d-own-only", []string{"authored"}, "A short own note about hedges.", 0)
	c.Lines = append(c.Lines, norm.Line{N: 3, Body: docBodyLabel + strings.Repeat("Quoted handbook passage. ", 80)})
	if d := Decide(c, tiersCfg); d.Score != AuthoredDocScore || d.Tier != TierOwn {
		t.Errorf("got tier=%q score=%v, want %q / %d", d.Tier, d.Score, TierOwn, AuthoredDocScore)
	}
}

func TestAuthoredDocRanksAheadOfMentionedAndViewedDocs(t *testing.T) {
	body := strings.Repeat("Notes on trellis spacing. ", 50)
	authoredLow := Decide(docChat("authored", []string{"authored"}, body, 0), tiersCfg)
	authoredHigh := Decide(docChat("authored-high", []string{"authored"}, body, 40), tiersCfg)
	mentioned := Decide(docChat("mentioned", []string{"mentions"}, body, 20), tiersCfg)
	viewed := Decide(docChat("viewed", []string{"viewed"}, body, 20), tiersCfg)
	if mentioned.Score != 65+6 || viewed.Score != 55+6 {
		t.Errorf("other doc scores drifted: mentioned=%v viewed=%v", mentioned.Score, viewed.Score)
	}
	ds := []Decision{viewed, mentioned, authoredLow, authoredHigh}
	Order(ds)
	if ds[len(ds)-1].Chat != viewed.Chat || ds[0].Score < ds[1].Score {
		t.Fatalf("Order is not by score: %v", ds)
	}
	for _, d := range ds[:2] {
		if d.Score != authoredLow.Score && d.Score != authoredHigh.Score {
			t.Errorf("authored doc missing from top two: %+v", ds)
		}
	}
	if authoredLow.Score <= mentioned.Score {
		t.Errorf("authored %v must outrank mentioned %v", authoredLow.Score, mentioned.Score)
	}
}
