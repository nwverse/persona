package triage

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

var tiersCfg = Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60, Tiers: true, EngagedDays: 30}

// docChat is a document as the curator renders it: the title line, then one labeled line per body line, which carry
// the user's speaker when the user wrote the body (the curator sets it for the lines no quote covers).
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

// A document the user wrote and that has a body is the user's own writing; every other document stays engaged.
func TestAuthoredDocWithBodyIsTierOwn(t *testing.T) {
	cases := []struct {
		name    string
		signals []string
		content string
		tier    string
	}{
		{"authored with a body", []string{"authored"}, "Notes on compost layering and bed rotation.", TierOwn},
		{"authored among other signals", []string{"viewed", "Authored"}, "Notes on compost layering.", TierOwn},
		{"authored without a body", []string{"authored"}, "", TierEngaged},
		{"authored with a placeholder body", []string{"authored"}, "n/a", TierEngaged},
		{"mentions only", []string{"mentions"}, "Notes on compost layering.", TierEngaged},
		{"comment mentions", []string{"comment_mentions"}, "Notes on compost layering.", TierEngaged},
		{"viewed only", []string{"viewed"}, "Notes on compost layering.", TierEngaged},
		{"no signals", nil, "Notes on compost layering.", TierEngaged},
	}
	for _, tc := range cases {
		d := Decide(docChat("doc-1", tc.signals, tc.content, 10), tiersCfg)
		if d.Rule != DDoc || d.Action != Include && d.Action != DigestOnly {
			t.Errorf("%s: got rule %s action %s", tc.name, d.Rule, d.Action)
		}
		if d.Tier != tc.tier {
			t.Errorf("%s: tier = %q, want %q", tc.name, d.Tier, tc.tier)
		}
	}
}

// The body can also be only in the rendered lines (a hub without the content field in meta).
func TestAuthoredDocBodyOnlyInLinesIsTierOwn(t *testing.T) {
	c := Chat{Entity: "docs", Meta: kbsrc.Meta{ID: "doc-2", Signals: []string{"authored"}}, Lines: []norm.Line{
		{N: 1, Body: "Garden Handbook"}, {N: 2, Speaker: norm.Me, Body: docBodyLabel + "Seed starting calendar for the shaded beds."}}}
	if d := Decide(c, tiersCfg); d.Tier != TierOwn {
		t.Errorf("tier = %q, want %q", d.Tier, TierOwn)
	}
}

// Tier and score follow the body lines the pass will take as the user's, not the content field alone: a body the hub's
// summary already carries, lines no quote-free reading gave the user's speaker, an agent's draft and a body the
// private filter removed all leave the document where the other authored documents are.
func TestAuthoredDocWithoutOwnBodyLinesIsNotRaised(t *testing.T) {
	body := "Notes on compost layering and bed rotation."
	cases := []struct {
		name string
		chat Chat
		cfg  Config
	}{
		{"body only in the hub summary: no body line is rendered", Chat{Entity: "docs", Meta: kbsrc.Meta{ID: "d1", Title: "Garden Handbook", Signals: []string{"authored"}, Content: body},
			Lines: []norm.Line{{N: 1, Body: "Garden Handbook"}, {N: 2, Body: body}}}, tiersCfg},
		{"body lines the curator left unattributed (quoted)", docChatBy("d2", []string{"authored"}, body, 0, ""), tiersCfg},
		{"body lines of an agent's draft", docChatBy("d3", []string{"authored"}, body, 0, voice.Ghost), tiersCfg},
		{"every body line removed by the private filter", docChat("d4", []string{"authored"}, body, 0), func() Config { c := tiersCfg; c.Private = []string{"compost"}; return c }()},
	}
	for _, tc := range cases {
		d := Decide(tc.chat, tc.cfg)
		if d.Tier == TierOwn {
			t.Errorf("%s: raised to %s", tc.name, d.Tier)
		}
		if d.Score == AuthoredDocScore || d.Score == AuthoredLongDocScore {
			t.Errorf("%s: scored %v as an authored document with a body", tc.name, d.Score)
		}
	}
}

// The size that picks the higher base counts the user's own lines only: a long quoted passage does not lift a short note.
func TestAuthoredDocLongBaseCountsOwnLinesOnly(t *testing.T) {
	c := docChat("d5", []string{"authored"}, "A short own note about hedges.", 0)
	c.Lines = append(c.Lines, norm.Line{N: 3, Body: docBodyLabel + strings.Repeat("Quoted handbook passage. ", 80)})
	if d := Decide(c, tiersCfg); d.Score != AuthoredDocScore {
		t.Errorf("score = %v, want the short base %d", d.Score, AuthoredDocScore)
	}
}

// An authored document with a body has a fixed base score that does not wait on the hub's relevance guess.
func TestAuthoredDocScoreBase(t *testing.T) {
	short := Decide(docChat("doc-short", []string{"authored"}, "A short note about mulch.", 0), tiersCfg)
	if short.Score != AuthoredDocScore {
		t.Errorf("short authored doc score = %v, want %d", short.Score, AuthoredDocScore)
	}
	long := Decide(docChat("doc-long", []string{"authored"}, strings.Repeat("Mulch keeps the soil cool. ", 60), 0), tiersCfg)
	if len(strings.Repeat("Mulch keeps the soil cool. ", 60)) < AuthoredLongDocBytes {
		t.Fatal("the long fixture is not long")
	}
	if long.Score != AuthoredLongDocScore {
		t.Errorf("long authored doc score = %v, want %d", long.Score, AuthoredLongDocScore)
	}
	if AuthoredDocScore < 75 || AuthoredLongDocScore > 80 || AuthoredDocScore >= AuthoredLongDocScore {
		t.Errorf("the bases must be 75..80 and ordered: %d, %d", AuthoredDocScore, AuthoredLongDocScore)
	}
}

// The score does not move with the hub's relevance guess enough to put the user's own writing behind a document
// that only mentions the user or was only viewed; documents without the authored signal keep their old scores.
func TestAuthoredDocRanksAheadOfMentionedAndViewedDocs(t *testing.T) {
	body := strings.Repeat("Notes on trellis spacing. ", 50)
	authoredLow := Decide(docChat("authored", []string{"authored"}, body, 0), tiersCfg)
	authoredJitter := Decide(docChat("authored-high", []string{"authored"}, body, 40), tiersCfg)
	mentioned := Decide(docChat("mentioned", []string{"mentions"}, body, 20), tiersCfg)
	viewed := Decide(docChat("viewed", []string{"viewed"}, body, 20), tiersCfg)
	if mentioned.Score != 65+6 || viewed.Score != 55+6 {
		t.Errorf("scores of other documents changed: mentioned %v, viewed %v", mentioned.Score, viewed.Score)
	}
	ds := []Decision{viewed, mentioned, authoredLow, authoredJitter}
	Order(ds)
	if ds[len(ds)-1].Chat != viewed.Chat || ds[0].Score < ds[1].Score {
		t.Fatalf("Order is not by score: %v", ds)
	}
	for _, d := range ds[:2] {
		if d.Score != authoredLow.Score && d.Score != authoredJitter.Score {
			t.Errorf("an authored document is not in the first two: %+v", ds)
		}
	}
	if authoredLow.Score <= mentioned.Score {
		t.Errorf("authored %v must outrank mentioned %v even with a lower relevance", authoredLow.Score, mentioned.Score)
	}
}

// What the change does not reach: authored but empty documents, metadata-only documents, viewed-only ones.
func TestAuthoredDocWithoutBodyKeepsOldRules(t *testing.T) {
	empty := Decide(docChat("empty", []string{"authored"}, "", 0), tiersCfg)
	if empty.Rule != DDoc || empty.Action != Include || empty.Score != 58 || empty.Tier != TierEngaged {
		t.Errorf("authored without body: %+v", empty)
	}
	viewedNoBody := Decide(docChat("viewed", []string{"viewed"}, "", 50), tiersCfg)
	if viewedNoBody.Action != DigestOnly || viewedNoBody.Tier != TierEngaged {
		t.Errorf("viewed without body: %+v", viewedNoBody)
	}
	// Tiers off: no tier is given, the score still is.
	off := Decide(docChat("off", []string{"authored"}, "A note about hedges.", 0), cfg)
	if off.Tier != "" || off.Score != AuthoredDocScore {
		t.Errorf("tiers off: tier %q score %v", off.Tier, off.Score)
	}
}
