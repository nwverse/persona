package rolepipeline

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The plan tells one task for the to-do, tells that it has none, or tells nothing. Checked against the rule counted out:
// one name, else one reservation, else the only task of a plan that names and reserves nobody.
func TestRapidMatchPlanTaskIndex(t *testing.T) {
	type task struct {
		todo, reserved string
		skipped        bool
	}
	names, reserves := rapid.SampledFrom([]string{"", "", "", "mine", "other"}), rapid.SampledFrom([]string{"", "mine", "mine", "other"})
	rapid.Check(t, func(t *rapid.T) {
		tasks := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) task {
			return task{names.Draw(t, "todo"), reserves.Draw(t, "reserved"), rapid.Bool().Draw(t, "skipped")}
		}), 0, 4).Draw(t, "tasks")
		var naming, reservations []int
		for i, task := range tasks {
			if task.todo == "mine" {
				naming = append(naming, i)
			} else if task.todo == "" && task.reserved == "mine" {
				reservations = append(reservations, i)
			}
		}
		free := len(tasks) == 1 && tasks[0].todo == "" && !tasks[0].skipped // the only task, and it names nobody
		wantIndex, wantNamed, wantClear := -1, len(naming) > 0, true
		switch {
		case len(naming) == 1:
			wantIndex = naming[0]
		case len(naming) > 1, len(naming) == 0 && len(reservations) > 1:
			wantClear = false
		case len(reservations) == 1:
			wantIndex = reservations[0]
		case free && tasks[0].reserved == "other":
			wantClear = false
		case free:
			wantIndex = 0
		}
		index, named, clear := MatchPlanTaskIndex("mine", len(tasks), func(i int) (string, string, bool) {
			return tasks[i].todo, tasks[i].reserved, tasks[i].skipped
		})
		if index != wantIndex || named != wantNamed || clear != wantClear {
			t.Fatalf("%+v: got %d, %v, %v; want %d, %v, %v", tasks, index, named, clear, wantIndex, wantNamed, wantClear)
		}
	})
}

// linkedAgent is an Agent linked to the to-do "mine" that no stage started.
type linkedAgent struct {
	recorded                     bool // its launch is known, so capability, mode and todo are
	capability, mode, todo, live string
}

// stagePlan is what the caller tells of the to-do's plan. An older read-only plan, older plans that cannot be read and no
// plan at all all come as no grant; that the caller folds them so is the integration tests' to check.
type stagePlan struct{ inForce, grants, readonly, asksBypass bool }

var (
	agentCapabilities = []string{"readonly", "workspace", "full", ""}
	agentModes        = []string{"", proto.ModePlan, proto.ModeBypass, proto.ModeDefault, string(proto.DriverPermissionModeAcceptEdits), "auto", "later-mode"}
	agentTodos        = []string{"mine", "", "other"}
)

// checkLinkedAgents holds the writable stage's permission to the rule counted out: an Agent that may be a restricted
// writer restricts the stage, unless the to-do may write already and the Agent is provably its read-only bystander. It
// returns the mode that the stage got.
func checkLinkedAgents(t interface{ Fatalf(string, ...any) }, agents []linkedAgent, plan stagePlan, bypassWriter bool) string {
	h := permTestHost{launched: map[[2]string]assistantwire.ResolvedLaunchWire{}, observed: map[[2]string]string{}}
	if bypassWriter {
		agents = append(slices.Clone(agents), linkedAgent{recorded: true, capability: "full", mode: proto.ModeBypass, todo: "mine"})
	}
	hasBypass := false
	for i, a := range agents {
		key := [2]string{"box", fmt.Sprint(i)}
		if h.observed[key] = a.live; a.recorded {
			h.launched[key] = assistantwire.ResolvedLaunchWire{Capability: a.capability, LegacyMode: a.mode, Todo: a.todo}
			hasBypass = hasBypass || a.capability == "full" && a.mode == proto.ModeBypass && a.todo != "other"
		}
	}
	mayWrite := hasBypass || plan.inForce && plan.grants && !plan.readonly
	narrows := func(mode string) bool { return mode != "" && mode != proto.ModeBypass }
	restricted := slices.ContainsFunc(agents, func(a linkedAgent) bool {
		ours := a.recorded && a.todo != "other"
		if !narrows(a.live) && !(ours && (a.capability == "readonly" || a.capability == "workspace" || narrows(a.mode))) {
			return false // nothing says that it was held back
		}
		bystander := ours && a.capability == "readonly" &&
			slices.Contains([]string{"", proto.ModePlan, proto.ModeBypass, proto.ModeDefault}, a.mode) &&
			slices.Contains([]string{"", proto.ModePlan, proto.ModeBypass}, a.live)
		return !mayWrite || !bystander
	})
	emit := func(fn func(string, string)) {
		for i := range agents {
			fn("box", fmt.Sprint(i))
		}
	}
	if got := HasRestrictedWriterCustody(context.Background(), h, "mine", mayWrite, emit); got != restricted {
		t.Fatalf("restricted writer custody = %v, want %v: may write %v, agents %+v", got, restricted, mayWrite, agents)
	}
	permission, wantMode, wantCap := "", "", "workspace"
	if plan.asksBypass {
		permission = proto.ModeBypass
	}
	if plan.inForce && !plan.readonly && (!restricted || hasBypass && plan.asksBypass) {
		wantMode, wantCap = proto.ModeBypass, "full"
	}
	mode, capability := ResolveAutonomousStagePermission(context.Background(), h, "mine", emit, plan.inForce, plan.grants, plan.readonly, false,
		permission, "", proto.ModeBypass, "full", false, "", nil)
	if mode != wantMode || capability != wantCap {
		t.Fatalf("stage permission = %q/%q, want %q/%q: plan %+v, agents %+v", mode, capability, wantMode, wantCap, plan, agents)
	}
	return mode
}

// One linked Agent, every case there is.
func TestLinkedAgentPermissionEveryCase(t *testing.T) {
	flags := []bool{false, true}
	for bits := range 1 << 5 {
		on := func(i int) bool { return bits>>i&1 == 1 }
		plan := stagePlan{inForce: on(0), grants: on(1), readonly: on(2), asksBypass: on(3)}
		for _, recorded := range flags {
			for _, capability := range agentCapabilities {
				for _, mode := range agentModes {
					for _, todo := range agentTodos {
						for _, live := range agentModes {
							checkLinkedAgents(t, []linkedAgent{{recorded, capability, mode, todo, live}}, plan, on(4))
						}
					}
				}
			}
		}
	}
}

// Several linked Agents: one that restricts is enough, wherever it stands among bystanders and writers.
func TestRapidLinkedAgentsPermission(t *testing.T) {
	agent := rapid.Custom(func(t *rapid.T) linkedAgent {
		return linkedAgent{
			recorded:   rapid.SampledFrom([]bool{true, true, true, false}).Draw(t, "recorded"),
			capability: rapid.SampledFrom(append([]string{"readonly", "readonly", "readonly"}, agentCapabilities...)).Draw(t, "capability"),
			mode:       rapid.SampledFrom(agentModes).Draw(t, "launch mode"),
			todo:       rapid.SampledFrom(append([]string{"mine", "mine"}, agentTodos...)).Draw(t, "todo"),
			live:       rapid.SampledFrom(append([]string{"", proto.ModePlan}, agentModes...)).Draw(t, "live mode"),
		}
	})
	rapid.Check(t, func(t *rapid.T) {
		plan := stagePlan{
			inForce:    rapid.SampledFrom([]bool{true, true, true, false}).Draw(t, "plan in force"),
			grants:     rapid.Bool().Draw(t, "plan grants"),
			readonly:   rapid.SampledFrom([]bool{false, false, false, true}).Draw(t, "plan read-only"),
			asksBypass: rapid.Bool().Draw(t, "plan asks bypass"),
		}
		checkLinkedAgents(t, rapid.SliceOfN(agent, 0, 4).Draw(t, "agents"), plan, rapid.Bool().Draw(t, "bypass writer"))
	})
}

// Small cases of what TestRapidLinkedAgentsPermission failed on with wrong gates: the one from before read-only
// bystanders, earlier drafts of them, and ones with a condition taken out.
func TestLinkedAgentsPermissionFailingExamples(t *testing.T) {
	edits := string(proto.DriverPermissionModeAcceptEdits)
	reader := linkedAgent{recorded: true, capability: "readonly", todo: "mine"}
	for _, tc := range []struct {
		name         string
		agents       []linkedAgent
		grants       bool
		bypassWriter bool
		want         string
	}{
		{"a bystander restricted a to-do that had a writer", []linkedAgent{reader}, false, true, proto.ModeBypass},
		{"a bystander restricted a writable plan", []linkedAgent{reader}, true, false, proto.ModeBypass},
		{"a read-only Agent was skipped with no write grant", []linkedAgent{reader}, false, false, ""},
		{"one launched in acceptEdits was skipped", []linkedAgent{{true, "readonly", edits, "mine", ""}}, false, true, ""},
		{"one seen in default was skipped", []linkedAgent{{true, "readonly", "", "mine", proto.ModeDefault}}, false, true, ""},
		{"another to-do's was skipped", []linkedAgent{{true, "readonly", "", "other", proto.ModePlan}}, false, true, ""},
		{"a later Agent lifted the restriction", []linkedAgent{{true, "workspace", "", "mine", ""}, reader}, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkLinkedAgents(t, tc.agents, stagePlan{inForce: true, grants: tc.grants}, tc.bypassWriter); got != tc.want {
				t.Fatalf("mode = %q, want %q", got, tc.want)
			}
		})
	}
}
