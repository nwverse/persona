package triage

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
)

var tiersCfg = Config{ActivityDays: 3, MentionWindow: 2, AIMinRelevance: 60, Tiers: true, EngagedDays: 30}

func docChat(id string, signals []string, content string, relevance int) Chat {
	m := kbsrc.Meta{ID: id, Title: "Garden Handbook", Signals: signals, Content: content, Relevance: relevance}
	ls := []string{"Garden Handbook"}
	if content != "" {
		ls = append(ls, docBodyLabel+content)
	}
	return Chat{Entity: "docs", Meta: m, Lines: lines(ls...)}
}

// E2: a document the user wrote and that has a body is the user's own writing; every other document stays engaged.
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
	c := Chat{Entity: "docs", Meta: kbsrc.Meta{ID: "doc-2", Signals: []string{"authored"}}, Lines: lines("Garden Handbook", docBodyLabel+"Seed starting calendar for the shaded beds.")}
	if d := Decide(c, tiersCfg); d.Tier != TierOwn {
		t.Errorf("tier = %q, want %q", d.Tier, TierOwn)
	}
}

// E3: an authored document with a body has a fixed base score that does not wait on the hub's relevance guess.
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

// E3: the score does not move with the hub's relevance guess enough to put the user's own writing behind a document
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
	if ds[len(ds)-1].Chat != viewed.Chat && ds[0].Score < ds[1].Score {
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
