package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func TestContentFirstDomainExtraction_IgnoresCodingChannel(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"

	// Coding-agent channel with a named work project, yet the spoken content is personal visa/health/interests.
	u, d := d8unit("agents/claude/session-eng-1", "assistant",
		"09:00 Me: My visa renewal passport packet is due next Tuesday.",
		"09:01 Me: My wearable logged elevated resting heart rate and low blood oxygen overnight.",
		"09:02 Me: I am outlining chapter three of my fantasy novel worldbuilding arc this weekend.",
	)
	u.Meta.Projects = []string{"project:core-router"}
	u.Who = map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf}
	for i := range u.Lines {
		u.Lines[i].Speaker = norm.Me
	}

	obsVisa := schema.Observation{
		Facet: string(entry.Persona), Type: "values",
		Text: "The user has a visa renewal passport packet due next Tuesday",
		Domain: "", Confidence: "high",
		Impact:   schema.ObsImpact{Moment: "ask_user", Action: "keep visa renewal deadline in mind"},
		Evidence: []schema.Evidence{{N: 1, Quote: "My visa renewal passport packet is due next Tuesday."}},
	}
	obsHealth := schema.Observation{
		Facet: string(entry.Persona), Type: "values",
		Text: "The user tracks overnight resting heart rate and blood oxygen readings",
		Domain: "", Confidence: "high",
		Impact:   schema.ObsImpact{Moment: "ask_user", Action: "consider sleep recovery metrics"},
		Evidence: []schema.Evidence{{N: 2, Quote: "My wearable logged elevated resting heart rate and low blood oxygen overnight."}},
	}
	obsNovel := schema.Observation{
		Facet: string(entry.Persona), Type: "interests",
		Text: "The user outlines fantasy novel worldbuilding arcs on weekends",
		Domain: entry.Work, // model mislabeled as work due to coding channel; persona interests type overrides
		Confidence: "high",
		Impact:     schema.ObsImpact{Moment: "ask_user", Action: "recognize weekend creative writing hobby"},
		Evidence:   []schema.Evidence{{N: 3, Quote: "I am outlining chapter three of my fantasy novel worldbuilding arc this weekend."}},
	}

	d8ingest(t, c, u, d, schema.DailyOutput{Observations: []schema.Observation{obsVisa, obsHealth, obsNovel}}, nil)

	if e := entryWith(c, obsVisa.Text); e == nil || e.Domain != entry.Life {
		t.Fatalf("visa observation in coding session got %+v, want domain=life", e)
	}
	if e := entryWith(c, obsHealth.Text); e == nil || e.Domain != entry.Health {
		t.Fatalf("health observation in coding session got %+v, want domain=health", e)
	}
	if e := entryWith(c, obsNovel.Text); e == nil || e.Domain != entry.Life {
		t.Fatalf("novel/interests observation mislabeled work got %+v, want domain=life", e)
	}
}
