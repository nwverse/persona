package curate

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

func TestScopesOfAtBirthV26(t *testing.T) {
	knownTable := &known{byName: map[string][]string{
		norm.Q("Synth Project"): {"projects/synth-project"},
	}}
	cases := []struct {
		name      string
		prompt    string
		facet     entry.Facet
		scope     string
		object    string
		workspace string
		known     *known
		want      []entry.Scope
		defaulted bool
	}{
		{"bare unknown is unstated", "daily/26", entry.Interaction, "Synth Machine", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}, true},
		{"typed unknown object survives without a name list", "daily/26", entry.Interaction, "object:Synth Tool", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "Synth Tool"}}, false},
		{"a model is an object", "daily/26", entry.Judgement, "object:Synth Model", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "Synth Model"}}, false},
		{"typed runtime", "daily/26", entry.Interaction, "runtime:Synth Runtime", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeRuntime, Name: "Synth Runtime"}}, false},
		{"typed known project", "daily/26", entry.Interaction, "project:Synth Project", "", "", knownTable,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "Synth Project"}}, false},
		{"unit workspace recognizes project", "daily/26", entry.Interaction, "project:Synth WS", "", "Synth WS", nil,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "Synth WS"}}, false},
		{"unregistered explicit project becomes an object condition", "daily/26", entry.Interaction, "project:Unlisted", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "Unlisted"}}, false},
		{"bare known project is not promoted", "daily/26", entry.Interaction, "Synth Project", "", "", knownTable,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}, true},
		{"empty is defaulted", "daily/26", entry.Interaction, "", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}, true},
		{"explicit global is not defaulted", "daily/26", entry.Interaction, "global", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}, false},
		{"tools parses a typed project before its object fallback", "daily/26", entry.Tools, "project:Synth Project", "fallback", "", knownTable,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "Synth Project"}}, false},
		{"tools empty scope still anchors object", "daily/26", entry.Tools, "", "Synth Tool", "", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "Synth Tool"}}, false},
		{"tools bare scope falls back to object field", "daily/26", entry.Tools, "Bare Name", "Synth Tool", "", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "Synth Tool"}}, false},
		{"older prompt keeps the legacy project fallback", "daily/25", entry.Interaction, "Synth Machine", "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "Synth Machine"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scopesOfAtBirth(tc.prompt, tc.facet, tc.scope, tc.object, tc.workspace, tc.known)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("scopesOfAtBirth() = %#v, want %#v", got, tc.want)
			}
			if def := scopeDefaultedAtBirth(tc.prompt, tc.scope, got); def != tc.defaulted {
				t.Fatalf("scopeDefaultedAtBirth() = %v, want %v", def, tc.defaulted)
			}
		})
	}
}

func TestReachAtBirthV26(t *testing.T) {
	if got := reachAtBirth("daily/26", entry.ReachProject); got != "" {
		t.Fatalf("daily/26 reach=project = %q, want empty", got)
	}
	if got := reachAtBirth("daily/25", entry.ReachProject); got != entry.ReachProject {
		t.Fatalf("daily/25 reach=project = %q, want legacy value", got)
	}
	if got := reachAtBirth("daily/26", entry.ReachTaskKind); got != entry.ReachTaskKind {
		t.Fatalf("daily/26 task_kind reach = %q, want unchanged", got)
	}
}

func TestDailyIngestUsesPromptScopeProtocol(t *testing.T) {
	run := func(promptVer, scope string) *entry.Entry {
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		answer, err := json.Marshal(schema.DailyOutput{Observations: []schema.Observation{{
			Facet: string(entry.Interaction), Text: "Before merging a change, the assistant must show the rollback plan first.",
			Situation: "A change is ready to merge", Choice: "Show the rollback plan and wait for approval", Domain: entry.Work,
			Confidence: "high", Scope: scope, Reach: entry.ReachProject,
			Evidence: []schema.Evidence{{N: 1, Quote: "show me the rollback plan first"}},
			Impact:   schema.ObsImpact{Moment: "every_turn", Action: "Show the rollback plan before merging"},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		u := &Unit{Ref: "chats/synth-scope", Entity: "chats", Day: "2026-12-19",
			Meta:  kbsrc.Meta{Kind: "assistant", Name: "Synth Scope Chat", Tags: []string{"workspace:synth-ws"}},
			Lines: []norm.Line{e2Line(1, "Before merging, show me the rollback plan first.")}, Who: map[int]string{1: entry.WhoSelf}}
		d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
		done := &store.Done{Key: "scope-" + promptVer, Step: "daily", Prompt: promptVer, Ruleset: schema.Ruleset, Day: u.Day}
		run := &store.Run{ID: "scope-" + promptVer, Kind: "daily", Counts: map[string]int{}}
		c.ingest(c.builder(u.Day, []string{"Synth Owner"}), u, d, []string{"Synth Owner"}, nil, string(answer), done, run, nil)
		for _, e := range c.St.S.Entries {
			if e.Facet == entry.Interaction && e.Text != "" {
				return e
			}
		}
		t.Fatalf("no interaction entry for %s: counts=%+v rejections=%+v", promptVer, run.Counts, c.St.S.Rejections)
		return nil
	}

	cur := run("daily/26", "object:Synth Tool")
	if !reflect.DeepEqual(cur.Scopes, []entry.Scope{{Kind: entry.ScopeObject, Name: "Synth Tool"}}) {
		t.Fatalf("daily/26 scopes = %+v, want object", cur.Scopes)
	}
	if cur.Leverage != nil && cur.Leverage.Reach != "" {
		t.Fatalf("daily/26 reach = %+v, want empty", cur.Leverage)
	}
	old := run("daily/25", "Synth Tool")
	if !reflect.DeepEqual(old.Scopes, []entry.Scope{{Kind: entry.ScopeProject, Name: "Synth Tool"}}) {
		t.Fatalf("daily/25 scopes = %+v, want legacy project", old.Scopes)
	}
	if old.Leverage == nil || old.Leverage.Reach != entry.ReachProject {
		t.Fatalf("daily/25 reach = %+v, want legacy project", old.Leverage)
	}
}
