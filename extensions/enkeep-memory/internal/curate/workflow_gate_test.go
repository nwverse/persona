package curate

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

func TestWorkflowChoiceAndImpactObjectFallbacks(t *testing.T) {
	o := schema.Observation{
		Facet:    string(entry.Workflow),
		Steps:    []string{"inventory the records", "validate the identifiers"},
		TaskHint: "library catalog move",
		Impact:   schema.ObsImpact{Moment: "task_start"},
	}
	if !normalizeWorkflowObservation(&o) {
		t.Fatal("normalize rejected a valid workflow observation")
	}
	applyWorkflowFallbacks(&o)
	if o.Choice != "inventory the records -> validate the identifiers" {
		t.Fatalf("Choice fallback = %q", o.Choice)
	}
	if o.Impact.Object != "library catalog move" {
		t.Fatalf("Impact.Object fallback = %q", o.Impact.Object)
	}

	o2 := schema.Observation{
		Steps:    []string{"reproduce the failure", "inspect the earliest divergent stage"},
		TaskType: entry.TaskIncidentDebug,
		Impact:   schema.ObsImpact{Moment: "task_start"},
	}
	applyWorkflowFallbacks(&o2)
	if o2.Impact.Object != entry.TaskIncidentDebug {
		t.Fatalf("Impact.Object fallback without hint = %q", o2.Impact.Object)
	}
}

func TestNormalizeWorkflowStructureLimits(t *testing.T) {
	badKind := schema.Observation{WorkflowKind: "invented_flow"}
	if normalizeWorkflowObservation(&badKind) {
		t.Fatal("invalid workflow_kind must fail normalization")
	}
	badType := schema.Observation{TaskType: "invented_task"}
	if normalizeWorkflowObservation(&badType) {
		t.Fatal("invalid task_type must fail normalization")
	}
	oneStep := schema.Observation{Steps: []string{"only one action"}}
	if !normalizeWorkflowObservation(&oneStep) || len(oneStep.Steps) != 0 {
		t.Fatalf("one step should be treated as absent, got %v", oneStep.Steps)
	}
	tooMany := schema.Observation{
		Steps:        []string{"a", "b", "c", "d", "e", "f"},
		AntiPatterns: []string{"x", "y", "z"},
	}
	if !normalizeWorkflowObservation(&tooMany) {
		t.Fatal("normalize rejected surplus items")
	}
	if len(tooMany.Steps) != 5 || len(tooMany.AntiPatterns) != 2 {
		t.Fatalf("limits not applied: steps=%d anti=%d", len(tooMany.Steps), len(tooMany.AntiPatterns))
	}
}

func workflowObservation() schema.Observation {
	return schema.Observation{
		Facet:        string(entry.Workflow),
		Type:         "catalog_move",
		Text:         "Move the library catalog by inventorying records, validating identifiers, then switching shelves",
		Situation:    "moving a library catalog",
		TaskType:     entry.TaskReviewAndRetro,
		TaskHint:     "library catalog move",
		Steps:        []string{"inventory the records", "validate the identifiers", "switch the shelves"},
		AntiPatterns: []string{"switch before validating identifiers"},
		ExitCriteria: "every sampled record resolves on the shelves",
		Domain:       entry.Work,
		Confidence:   "high",
		Reach:        "task_kind",
		Impact: schema.ObsImpact{
			Moment: "task_start",
			Action: "check each stage before switching the library catalog",
		},
	}
}

func workflowUnit(ref, kind, day string, lines []norm.Line, who map[int]string) *Unit {
	return &Unit{
		Ref: ref, Entity: srcs.KindAgents, Day: day,
		Meta:  kbsrc.Meta{Kind: kind, Name: "synthetic workflow session"},
		Lines: lines,
		Who:   who,
	}
}

func workflowWindow(u *Unit) *verify.Window {
	all := map[int]norm.Line{}
	shown := map[int]bool{}
	for _, line := range u.Lines {
		all[line.N] = line
		shown[line.N] = true
	}
	return &verify.Window{Chat: u.Ref, Day: u.Day, Kind: u.Meta.Kind, All: all, Shown: shown}
}

func codingSessionCurator(t *testing.T, class entry.SessionClass, ref string) *Curator {
	t.Helper()
	c, _ := newCurator(t, nil, "shadow")
	if c.St.S.SeenSessions == nil {
		c.St.S.SeenSessions = map[string]*store.SeenSession{}
	}
	id := strings.TrimPrefix(ref, srcs.KindAgents+"/")
	c.St.S.SeenSessions[id] = &store.SeenSession{SessionClass: class}
	return c
}

func TestCodingAgentWorkflowDirectDemoAndBlockedClasses(t *testing.T) {
	const day = "2026-12-20"
	userLine := norm.Line{N: 1, Speaker: norm.Me, Body: "For the library catalog move, first inventory the records, then validate the identifiers, and finally switch the shelves."}
	assistantLine := norm.Line{N: 2, Speaker: srcs.SpeakerPersona, Body: "The proposal is to inventory records, validate identifiers, and then switch shelves."}

	t.Run("direct user demonstration passes", func(t *testing.T) {
		ref := "agents/m1/ses-coding-demo"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"}}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != "" {
			t.Fatalf("direct coding-agent workflow rejected: %s", r.rej)
		}
		if !containsFlag(r.e.Flags, entry.FlagWorkflowDirectDemo) {
			t.Fatalf("accepted workflow lacks the direct-demo flag: %v", r.e.Flags)
		}
		if r.e.TaskHint != "library catalog move" || len(r.e.Steps) != 3 || r.e.ExitCriteria == "" {
			t.Fatalf("workflow structure was not mapped: %+v", r.e.WorkflowPatch())
		}
		if entry.IsUntrustedAgentOnly(r.e) {
			t.Fatal("direct-demo workflow must not be treated as agent-only")
		}
	})

	blocked := []struct {
		name  string
		class entry.SessionClass
	}{
		{"dispatched task stays blocked", entry.SessionDispatchedTask},
		{"meta development stays blocked", entry.SessionMetaDev},
		{"scheduled stays blocked", entry.SessionScheduled},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			ref := "agents/m1/ses-blocked-" + strings.ReplaceAll(tc.name, " ", "-")
			u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
			c := codingSessionCurator(t, tc.class, ref)
			o := workflowObservation()
			o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
			r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
			if r.rej == "" {
				t.Fatalf("%s accepted workflow", tc.class)
			}
		})
	}

	t.Run("software specification stays blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-spec"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.IsSoftwareSpec = true
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("software-spec workflow rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})

	t.Run("agent-authored steps stay blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-agent-only"
		u := workflowUnit(ref, "agent", day, []norm.Line{assistantLine}, nil)
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 2, Quote: "inventory records, validate identifiers, and then switch shelves"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej == "" {
			t.Fatal("agent-only workflow accepted")
		}
	})

	t.Run("one-off request stays blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-oneoff"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Reach = "one_off"
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("one-off workflow rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})
}

func TestWorkflowDualTrackEvidenceRequiresUserRuling(t *testing.T) {
	const day = "2026-12-20"
	assistant := norm.Line{N: 1, Speaker: srcs.SpeakerPersona, Body: "Proposal: inventory records, validate identifiers, then switch the shelves."}
	ruling := norm.Line{N: 2, Speaker: norm.Me, Body: "Yes, but validate the identifiers before switching the shelves."}
	bareAgreement := norm.Line{N: 2, Speaker: norm.Me, Body: "ok"}

	t.Run("assistant proposal plus substantive user modification passes", func(t *testing.T) {
		ref := "chats/library-discussion"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant, ruling}, map[int]string{2: entry.WhoSelf})
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"},
			{N: 2, Quote: "validate the identifiers before switching the shelves"},
		}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != "" {
			t.Fatalf("dual-track workflow rejected: %s", r.rej)
		}
		if len(r.e.Evidence) != 2 {
			t.Fatalf("evidence rows = %d, want user ruling plus assistant context", len(r.e.Evidence))
		}
		if !containsEvidenceWho(r.e.Evidence, entry.WhoSelf) {
			t.Fatal("dual-track evidence lost the user's primary line")
		}
	})

	t.Run("bare agreement does not pass as a ruling", func(t *testing.T) {
		ref := "chats/library-agreement"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant, bareAgreement}, map[int]string{2: entry.WhoSelf})
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"},
			{N: 2, Quote: "ok"},
		}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != obsAgreementOnly {
			t.Fatalf("bare-agreement rejection = %q, want %q", r.rej, obsAgreementOnly)
		}
	})

	t.Run("assistant-only proposal is rejected", func(t *testing.T) {
		ref := "chats/library-assistant-only"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant}, nil)
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej == "" {
			t.Fatal("assistant-only workflow accepted")
		}
	})
}

func TestSettleWorkflowPolicyDoesNotSleepAfterQuietActiveDays(t *testing.T) {
	first := "2026-09-01"
	last := "2026-10-15"
	today := "2026-12-20"
	active := []string{}
	for d := last; d <= today; {
		active = append(active, d)
		date, err := time.Parse("2006-01-02", d)
		if err != nil {
			t.Fatalf("bad synthetic date %q: %v", d, err)
		}
		d = date.AddDate(0, 0, 1).Format("2006-01-02")
	}
	// Keep the state's active-day list sorted and inclusive of all earlier dates.
	active = append([]string{first, "2026-09-15", last}, active...)
	sort.Strings(active)
	s := &store.State{ActiveDays: active}

	stable := &entry.Entry{
		Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		MemoryClass: entry.ClassOpsRunbook, MemoryClassV06: entry.ClassWorkflowPolicy,
		Clock: entry.ClockEphemeral, First: first, Last: last, Count: 4,
	}
	tally := Tally{
		For:  []occurrence{{ref: "r1", day: "2026-12-18"}, {ref: "r1", day: "2026-12-19"}},
		Days: []string{"2026-12-18", "2026-12-19"},
	}
	d, _ := Settle(s, stable, tally, today)
	if d.Status != entry.Stable {
		t.Fatalf("persistent workflow status = %q (%s), want stable", d.Status, d.Why)
	}

	env := &entry.Entry{
		Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable,
		MemoryClass: entry.ClassOpsRunbook, MemoryClassV06: entry.ClassEnvProcedure,
		Clock: entry.ClockEphemeral, First: first, Last: last, Count: 4,
	}
	dEnv, _ := Settle(s, env, tally, today)
	if dEnv.Status != entry.Dormant || !strings.Contains(dEnv.Why, "60 days") {
		t.Fatalf("environment procedure decision = %q (%s), want 60-day dormancy", dEnv.Status, dEnv.Why)
	}
}

func containsFlag(flags []string, want string) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

func containsEvidenceWho(ev []entry.Evidence, who string) bool {
	for _, e := range ev {
		if e.Who == who {
			return true
		}
	}
	return false
}
