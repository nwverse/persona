package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestDaily25DomainClassification_ModelTrustedAndWorkContentStaysWork(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"

	// 1. Four synthetic work-domain content cases MUST stay domain="work" when the model
	// labels them work (never hijacked to life by finance/fiction regexes):
	//   - cloud billing
	//   - API balance
	//   - deploy script
	//   - RBAC / permission role
	t.Run("work_content_stays_work", func(t *testing.T) {
		u, d := d8unit("chats/persona-work-content", "assistant",
			"09:00 Me: Alert the team when the cloud billing invoice crosses 500 dollars on project-x.",
			"09:01 Me: Check the inference API balance every morning before starting batch jobs.",
			"09:02 Me: Run the staging deploy script only after the build passes smoke checks.",
			"09:03 Me: Assign the read-only RBAC permission role to external audit tokens in project-x.",
			"09:04 Assistant: Recorded all four engineering rules.",
		)
		u.Meta.Projects = []string{"px"}
		u.Who = map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf, 4: entry.WhoSelf}
		for i := 0; i < 4; i++ {
			u.Lines[i].Speaker = norm.Me
		}
		u.Lines[4].Speaker = voice.AI

		out := schema.DailyOutput{
			Facts: []schema.Item{
				{
					Claim:        "Alert the team when the cloud billing invoice crosses 500 dollars on project-x",
					About:        "projects/px",
					Kind:         "decision",
					Moment:       "dispatch",
					Impact:       "raise a team billing alert when project-x cloud billing exceeds 500 dollars",
					ImpactObject: "project-x",
					Domain:       entry.Work,
					Evidence:     []schema.Evidence{{N: 1, Quote: "Alert the team when the cloud billing invoice crosses 500 dollars on project-x."}},
					Confidence:   "high",
				},
				{
					Claim:        "Check the inference API balance every morning before starting batch jobs",
					About:        "projects/px",
					Kind:         "decision",
					Moment:       "task_start",
					Impact:       "verify inference API balance before kicking off morning batch runs",
					ImpactObject: "project-x",
					Domain:       entry.Work,
					Evidence:     []schema.Evidence{{N: 2, Quote: "Check the inference API balance every morning before starting batch jobs."}},
					Confidence:   "high",
				},
			},
			Observations: []schema.Observation{
				{
					Facet:      string(entry.Tools),
					Text:       "Run the staging deploy script only after the build passes smoke checks",
					Object:     "staging deploy script",
					Pitfall:    "Running deploy script before smoke checks breaks staging",
					Fix:        "Wait for smoke checks before invoking the deploy script",
					Domain:     entry.Work,
					Confidence: "high",
					Impact:     schema.ObsImpact{Moment: "use_object", Action: "verify build smoke checks before executing the staging deploy script", Object: "staging deploy script"},
					Evidence:   []schema.Evidence{{N: 3, Quote: "Run the staging deploy script only after the build passes smoke checks."}},
				},
				{
					Facet:      string(entry.People),
					Person:     "Kappa Samplo",
					Part:       "fact",
					Text:       "Assign the read-only RBAC permission role to external audit tokens in project-x",
					Domain:     entry.Work,
					Confidence: "high",
					Impact:     schema.ObsImpact{Moment: "kb_lookup", Action: "apply read-only RBAC permission role when provisioning external audit tokens", Object: "Kappa Samplo"},
					Evidence:   []schema.Evidence{{N: 4, Quote: "Assign the read-only RBAC permission role to external audit tokens in project-x."}},
				},
			},
		}

		d8ingest(t, c, u, d, out, nil)

		wantWork := []string{
			"Alert the team when the cloud billing invoice crosses 500 dollars on project-x",
			"Check the inference API balance every morning before starting batch jobs",
			"Run the staging deploy script only after the build passes smoke checks",
			"Assign the read-only RBAC permission role to external audit tokens in project-x",
		}
		for _, text := range wantWork {
			e := entryWith(c, text)
			if e == nil {
				t.Fatalf("expected work entry %q to be kept; rejections=%+v", text, c.St.S.Rejections)
			}
			if e.Domain != entry.Work {
				t.Fatalf("entry %q got domain=%q, want %q", text, e.Domain, entry.Work)
			}
		}
	})

	// 2. Work-method observation co-occurring on the exact same quote with a life/health
	// observation MUST NOT flip from work to life/health, and the sibling keeps its domain.
	t.Run("same_quote_work_method_does_not_flip_with_life_or_health", func(t *testing.T) {
		u, d := d8unit("chats/persona-mixed-quote", "assistant",
			"10:00 Me: Summarize action items in three bullets, and remind me about Sunday family brunch.",
			"10:01 Assistant: Noted.",
		)
		u.Who = map[int]string{1: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = voice.AI

		const quote = "Summarize action items in three bullets, and remind me about Sunday family brunch."
		workMethod := schema.Observation{
			Facet:      string(entry.Interaction),
			Type:       "style",
			Text:       "Summarize action items in three bullets",
			Situation:  "When summarizing action items",
			Choice:     "Use three concise bullets",
			Domain:     entry.Work,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "every_turn", Action: "format action-item recaps as a three-bullet checklist"},
			Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
		}
		lifeItem := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "family",
			Text:       "The user has Sunday family brunch",
			Domain:     entry.Life,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "ask_user", Action: "avoid scheduling conflicts with Sunday family brunch"},
			Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
		}

		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{lifeItem, workMethod},
		}, nil)

		eWork := entryWith(c, workMethod.Text)
		if eWork == nil || eWork.Domain != entry.Work {
			t.Fatalf("work-method entry flipped or dropped: got=%+v rejections=%+v", eWork, c.St.S.Rejections)
		}
		eLife := entryWith(c, lifeItem.Text)
		if eLife == nil || eLife.Domain != entry.Life {
			t.Fatalf("explicit life entry flipped or dropped: got=%+v rejections=%+v", eLife, c.St.S.Rejections)
		}
	})

	// 3. Explicit health domain and persona+type:health MUST resolve to entry.Health (not life).
	t.Run("explicit_health_and_persona_health_type", func(t *testing.T) {
		u, d := d8unit("chats/persona-health-check", "assistant",
			"11:00 Me: Keep track of my evening stretching routine to prevent lower back stiffness.",
			"11:01 Me: My seasonal allergy checkup is scheduled for next Friday.",
			"11:02 Assistant: Got it.",
		)
		u.Who = map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = norm.Me
		u.Lines[2].Speaker = voice.AI

		// persona + type="health" with omitted domain -> health (never life).
		personaHealthOmitted := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "health",
			Text:       "The user keeps an evening stretching routine to prevent lower back stiffness",
			Domain:     "",
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "ask_user", Action: "avoid scheduling late evening calls over stretching time"},
			Evidence:   []schema.Evidence{{N: 1, Quote: "Keep track of my evening stretching routine to prevent lower back stiffness."}},
		}
		// persona + type="health" with explicit health -> stays health.
		personaHealthExplicit := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "health",
			Text:       "The user has a seasonal allergy checkup scheduled for next Friday",
			Domain:     entry.Health,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "ask_user", Action: "keep next Friday clear for the seasonal allergy checkup"},
			Evidence:   []schema.Evidence{{N: 2, Quote: "My seasonal allergy checkup is scheduled for next Friday."}},
		}
		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{personaHealthOmitted, personaHealthExplicit},
		}, nil)

		for _, txt := range []string{personaHealthOmitted.Text, personaHealthExplicit.Text} {
			e := entryWith(c, txt)
			if e == nil {
				t.Fatalf("expected health entry %q to be kept; rejections=%+v", txt, c.St.S.Rejections)
			}
			if e.Domain != entry.Health {
				t.Fatalf("entry %q got domain=%q, want %q", txt, e.Domain, entry.Health)
			}
		}

		// Direct inferObservationDomain check for persona+type:health (regression check for B6).
		if got := inferObservationDomain(u, entry.Persona, entry.SessionDirectHuman, schema.Observation{
			Facet: string(entry.Persona), Type: "health", Text: "prefers evening walks",
		}); got != entry.Health {
			t.Fatalf("inferObservationDomain(persona, type=health) = %q, want %q", got, entry.Health)
		}
	})

	// 4. Omitted domain fallback still uses payload/space regexes when model omits domain,
	// while explicit work domain on a non-work-method entry in a personal chat is trusted.
	t.Run("omitted_domain_uses_regex_fallback_explicit_model_label_trusted", func(t *testing.T) {
		u, d := d8unit("chats/persona-fallback", "dm",
			"12:00 Me: Resting heart rate stayed around 56 bpm overnight.",
			"12:01 Me: The staging cluster billing threshold is 500 dollars per month.",
			"12:02 Me: Sunday family dinner is held at home every week.",
		)
		u.Who = map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = norm.Me
		u.Lines[2].Speaker = norm.Me

		omittedHealth := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "status",
			Text:       "Resting heart rate stayed around 56 bpm overnight",
			Domain:     "", // omitted -> payload/sensitive health fallback -> health
			Sensitive:  entry.SensHealth,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "ask_user", Action: "consult overnight resting heart rate only in private health scenes"},
			Evidence:   []schema.Evidence{{N: 1, Quote: "Resting heart rate stayed around 56 bpm overnight."}},
		}
		omittedLife := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "lifestyle",
			Text:       "Sunday family dinner is held at home every week",
			Domain:     "", // omitted -> life persona type / regex fallback -> life
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "ask_user", Action: "keep Sunday evenings open for family dinner"},
			Evidence:   []schema.Evidence{{N: 3, Quote: "Sunday family dinner is held at home every week."}},
		}
		explicitWorkBilling := schema.Observation{
			Facet:      string(entry.Persona),
			Type:       "role",
			Text:       "The staging cluster billing threshold is 500 dollars per month",
			Domain:     entry.Work, // explicit model work label MUST NOT be overwritten by finance regex
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "dispatch", Action: "flag staging billing anomalies above 500 dollars", Object: "staging"},
			Evidence:   []schema.Evidence{{N: 2, Quote: "The staging cluster billing threshold is 500 dollars per month."}},
		}

		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{omittedHealth, omittedLife, explicitWorkBilling},
		}, nil)

		eH := entryWith(c, omittedHealth.Text)
		if eH == nil || eH.Domain != entry.Health {
			t.Fatalf("omitted health fallback got %+v, want domain=health (rejections=%+v)", eH, c.St.S.Rejections)
		}
		eL := entryWith(c, omittedLife.Text)
		if eL == nil || eL.Domain != entry.Life {
			t.Fatalf("omitted life fallback got %+v, want domain=life (rejections=%+v)", eL, c.St.S.Rejections)
		}
		eW := entryWith(c, explicitWorkBilling.Text)
		if eW == nil || eW.Domain != entry.Work {
			t.Fatalf("explicit work billing label was overwritten: got %+v, want domain=work (rejections=%+v)", eW, c.St.S.Rejections)
		}
	})
}
