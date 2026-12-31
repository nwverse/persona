package cardpolicy_test

// Rapid independent-oracle property tests for the small pure card rules:
// RuleAction, PlanStartView, CloseoutOwnerCardSuppressed, AskText/SameAsk,
// Book, AskCardHold, RungLeft and WithOwnerReason (Refs #40625).
//
// Each oracle is computed from the documented rule, never by calling the
// production function. Branch hit counters are fail-hard and covered by
// deterministic witnesses before the randomized checks.

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

// --- RuleAction -------------------------------------------------------------

type rapidRuleActionCase struct {
	Question string
	Choice   string
	Action   string
	Yes      bool
	OK       bool
	Branch   string
}

func rapidRuleActionStandingTemplates() []struct {
	Question string
	Action   string // empty when the action is never covered by a rule
	Never    bool
} {
	return []struct {
		Question string
		Action   string
		Never    bool
	}{
		{"Merge the PR now?", "merge", false},
		{"Push this branch?", "push", false},
		{"Deploy-test now?", "deploy-test", false},
		{"Should I merge?", "merge", false},
		{"Can I push the branch?", "push", false},
		{"Please merge the changes?", "merge", false},
		{"Deploy-production now?", "", true},
		{"Send the message now?", "", true},
		{"Delete the files?", "", true},
		{"Spend the money?", "", true},
	}
}

func rapidRuleActionYesNoOther(label string) (kind, cleaned string) {
	switch label {
	case "Yes", "yes", "Continue", "Approve", "Proceed", "MERGE":
		return "yes", strings.ToLower(label)
	case "Yes (recommended)", "Yes\uff08\u63a8\u8350\uff09", "Yes (\u304a\u3059\u3059\u3081)":
		base := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(label, "(recommended)"), "\uff08\u63a8\u8350\uff09"), "(\u304a\u3059\u3059\u3081)"))
		return "yes", strings.ToLower(strings.TrimSpace(base))
	case "No", "Not now", "Cancel":
		return "no", strings.ToLower(label)
	default:
		return "other", strings.ToLower(label)
	}
}

func rapidRuleActionCheck(t *testing.T, hits map[string]int, c rapidRuleActionCase) {
	t.Helper()
	action, yes, ok := cardpolicy.RuleAction(c.Question, c.Choice)
	if action == c.Action && yes == c.Yes && ok == c.OK {
		hits[c.Branch]++
	} else {
		t.Fatalf("RuleAction(%q, %q) = (%q, %v, %v), independent oracle = (%q, %v, %v)",
			c.Question, c.Choice, action, yes, ok, c.Action, c.Yes, c.OK)
	}
}

func rapidRuleActionCases() []rapidRuleActionCase {
	var cases []rapidRuleActionCase
	choices := []struct {
		Label string
		Kind  string
	}{
		{"Yes", "yes"}, {"yes", "yes"}, {"Continue", "yes"}, {"Approve", "yes"}, {"Proceed", "yes"},
		{"Yes (recommended)", "yes"}, {"Yes (\u304a\u3059\u3059\u3081)", "yes"},
		{"No", "no"}, {"Not now", "no"}, {"Cancel", "no"},
		{"Later, after the release", "other"}, {"Maybe", "other"}, {"Skip", "other"},
	}
	for _, tpl := range rapidRuleActionStandingTemplates() {
		for _, ch := range choices {
			kind, _ := rapidRuleActionYesNoOther(ch.Label)
			if kind != ch.Kind {
				panic("rule action test choice kind mismatch: " + ch.Label)
			}
			rc := rapidRuleActionCase{Question: tpl.Question, Choice: ch.Label}
			switch {
			case tpl.Action == "" || tpl.Never:
				rc.Branch = "standing_rejected_never_or_uncovered"
			case kind == "yes":
				rc.Action, rc.Yes, rc.OK, rc.Branch = tpl.Action, true, true, "standing_yes"
			case kind == "no":
				rc.Action, rc.Yes, rc.OK, rc.Branch = tpl.Action, false, true, "standing_no"
			default:
				rc.Branch = "standing_other"
			}
			cases = append(cases, rc)
		}
	}
	labelQuestions := []struct {
		Question string
		Never    bool
	}{
		{"The PR is green. What next?", false},
		{"Which model?", false},
		{"Ready for production?", true},
		{"Force-push over the release branch?", true},
		{"Send the message now?", true},
		{"Delete the files?", true},
		{"Spend the money?", true},
	}
	labelChoices := []struct {
		Label  string
		Action string
	}{
		{"Merge", "merge"},
		{"Merge the PR now", "merge"},
		{"Merge it", "merge"},
		{"MERGE THE CHANGES", "merge"},
		{"Merge (recommended)", "merge"},
		{"Push this branch", "push"},
		{"Push now!", "push"},
		{"Deploy to test", "deploy-test"},
		{"Deploy-test", "deploy-test"},
		{"Wait for the review", ""},
		{"Deploy to production", ""},
		{"Push the branch later", ""},
	}
	for _, q := range labelQuestions {
		for _, ch := range labelChoices {
			rc := rapidRuleActionCase{Question: q.Question, Choice: ch.Label}
			switch {
			case q.Never:
				rc.Branch = "label_rejected_never"
			case ch.Action == "":
				rc.Branch = "label_not_action"
			default:
				rc.Action, rc.Yes, rc.OK, rc.Branch = ch.Action, true, true, "label_action"
			}
			cases = append(cases, rc)
		}
	}
	return cases
}

func TestRapidRuleActionGoAheadCoverage(t *testing.T) {
	all := rapidRuleActionCases()
	required := []string{
		"standing_yes", "standing_no", "standing_other", "standing_rejected_never_or_uncovered",
		"label_action", "label_rejected_never", "label_not_action",
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses execute every documented branch and never skip.
	for _, c := range all {
		rapidRuleActionCheck(t, witnessHits, c)
	}
	// Survivors: a rule only ever covers merge, push and deploy-test; every
	// confirmation action executes with its expected polarity.
	for _, c := range all {
		if c.OK && c.Action != "merge" && c.Action != "push" && c.Action != "deploy-test" {
			t.Fatalf("rule covered unsafe action %q", c.Action)
		}
		if c.OK && !c.Yes && c.Action == "" {
			t.Fatalf("denial without action for %q/%q", c.Question, c.Choice)
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(80, 140).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			c := all[rapid.IntRange(0, len(all)-1).Draw(rt, fmtLabel("case", i))]
			rapidRuleActionCheck(t, genHits, c)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- PlanStartView ----------------------------------------------------------

type rapidPlanTaskSpec struct {
	Skipped, Readonly bool
	ConfirmOutbound   *bool
	Sensitive         bool
	OwnerStep         bool
	RequestGate       bool
	Continuation      bool
}

func rapidBoolPtr(b bool) *bool { return &b }

func rapidPlanStartOracle(tasks []rapidPlanTaskSpec, overlaps []assistantwire.PlanTaskOverlap, outbound bool) *assistantwire.PlanStartView {
	var legacy, ownerStep, requestGate, continuation bool
	for _, task := range tasks {
		if task.Skipped {
			continue
		}
		legacy = legacy || task.ConfirmOutbound == nil
		outbound = outbound || task.Sensitive || (task.ConfirmOutbound != nil && *task.ConfirmOutbound)
		ownerStep = ownerStep || task.OwnerStep
		requestGate = requestGate || task.RequestGate
		continuation = continuation || task.Continuation
	}
	start := &assistantwire.PlanStartView{Reason: assistantwire.PlanStartReasonStartAuthorization, Overlaps: overlaps}
	switch {
	case outbound:
		start.Reason = assistantwire.PlanStartReasonOutboundConfirmation
	case ownerStep:
		start.Reason = assistantwire.PlanStartReasonOwnerStep
	case requestGate:
		start.Reason = assistantwire.PlanStartReasonRequestGate
	case continuation:
		start.Reason = assistantwire.PlanStartReasonContinuation
	case legacy:
		if len(overlaps) == 0 {
			return nil
		}
	default:
		covered := map[int]bool{}
		for _, ov := range overlaps {
			if ov.Certainty == assistantwire.PlanOverlapCertaintyConfirmed {
				covered[ov.TaskIndex] = true
			}
		}
		for i, task := range tasks {
			if !task.Skipped && !task.Readonly && !covered[i] {
				start.Remember = append(start.Remember, i)
			}
		}
	}
	return start
}

func rapidPlanStartBuild(specs []rapidPlanTaskSpec) []cardpolicy.PlanStartTask {
	out := make([]cardpolicy.PlanStartTask, 0, len(specs))
	for _, s := range specs {
		var topics []string
		if s.Sensitive {
			topics = []string{"private-topic"}
		}
		ownerStep := ""
		if s.OwnerStep {
			ownerStep = "owner-step"
		}
		requestGate := ""
		if s.RequestGate {
			requestGate = "request-gate"
		}
		out = append(out, cardpolicy.NewPlanStartTask(s.Skipped, s.Readonly, s.ConfirmOutbound, topics, ownerStep, requestGate, s.Continuation))
	}
	return out
}

func rapidPlanStartCheck(t *testing.T, hits map[string]int, specs []rapidPlanTaskSpec,
	overlaps []assistantwire.PlanTaskOverlap, outbound bool) {
	t.Helper()
	tasks := rapidPlanStartBuild(specs)
	want := rapidPlanStartOracle(specs, overlaps, outbound)
	got := cardpolicy.PlanStartView(tasks, overlaps, outbound)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PlanStartView() = %+v, independent oracle = %+v (specs=%+v overlaps=%+v outbound=%v)",
			got, want, specs, overlaps, outbound)
	}
	switch {
	case got == nil:
		hits["nil_legacy_without_overlaps"]++
	case got.Reason == assistantwire.PlanStartReasonOutboundConfirmation:
		hits["reason_outbound"]++
	case got.Reason == assistantwire.PlanStartReasonOwnerStep:
		hits["reason_owner_step"]++
	case got.Reason == assistantwire.PlanStartReasonRequestGate:
		hits["reason_request_gate"]++
	case got.Reason == assistantwire.PlanStartReasonContinuation:
		hits["reason_continuation"]++
	case len(got.Remember) > 0:
		hits["reason_remember"]++
	}
	if got != nil && len(got.Remember) == 0 {
		hits["no_remember"]++
	}
	if got != nil && len(got.Remember) > 0 {
		hits["remember_offered"]++
	}
	if got != nil && got.Reason == assistantwire.PlanStartReasonStartAuthorization && len(got.Remember) == 0 {
		hits["legacy_with_overlaps"]++
	}
}

func TestRapidPlanStartViewPriorityAndRememberEligibility(t *testing.T) {
	required := []string{
		"nil_legacy_without_overlaps", "reason_outbound", "reason_owner_step", "reason_request_gate",
		"reason_continuation", "reason_remember", "no_remember", "remember_offered", "legacy_with_overlaps",
	}
	overlap := func(idx int, certain assistantwire.PlanOverlapCertainty) []assistantwire.PlanTaskOverlap {
		return []assistantwire.PlanTaskOverlap{{TaskIndex: idx, Certainty: certain}}
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses for every priority branch and the legacy overlap
	// rule, including skipped and read-only task eligibility.
	witness := []struct {
		specs    []rapidPlanTaskSpec
		overlaps []assistantwire.PlanTaskOverlap
		outbound bool
	}{
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(true), OwnerStep: true}}, overlap(0, assistantwire.PlanOverlapCertaintyConfirmed), false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(false), OwnerStep: true}}, nil, false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(false), RequestGate: true}}, nil, false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(false), Continuation: true}}, nil, false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: nil}}, nil, false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: nil, OwnerStep: true}}, nil, false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: nil}, {ConfirmOutbound: rapidBoolPtr(false)}}, overlap(0, assistantwire.PlanOverlapCertaintyConfirmed), false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(false)}, {ConfirmOutbound: rapidBoolPtr(false), Readonly: true}, {ConfirmOutbound: rapidBoolPtr(false), Skipped: true}}, overlap(0, assistantwire.PlanOverlapCertaintyConfirmed), false},
		{[]rapidPlanTaskSpec{{ConfirmOutbound: rapidBoolPtr(false)}, {ConfirmOutbound: rapidBoolPtr(false)}, {ConfirmOutbound: rapidBoolPtr(false), Readonly: true}, {ConfirmOutbound: rapidBoolPtr(false), Skipped: true}}, overlap(0, assistantwire.PlanOverlapCertaintyConfirmed), false},
	}
	for _, w := range witness {
		rapidPlanStartCheck(t, witnessHits, w.specs, w.overlaps, w.outbound)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		falsePtr := func() *bool { return rapidBoolPtr(false) }
		randBool := func(label string) bool { return rapid.Bool().Draw(rt, label) }
		caseFor := func(branch string) ([]rapidPlanTaskSpec, []assistantwire.PlanTaskOverlap, bool) {
			switch branch {
			case "nil_legacy_without_overlaps":
				n := rapid.IntRange(1, 3).Draw(rt, "nil_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					if randBool(fmt.Sprintf("nil_skip_%d", i)) {
						specs[i] = rapidPlanTaskSpec{Skipped: true, Readonly: randBool(fmt.Sprintf("nil_ro_%d", i)),
							OwnerStep: randBool(fmt.Sprintf("nil_owner_%d", i)), ConfirmOutbound: rapidBoolPtr(randBool(fmt.Sprintf("nil_confirm_%d", i)))}
					}
				}
				return specs, nil, false
			case "reason_outbound":
				n := rapid.IntRange(1, 3).Draw(rt, "out_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					specs[i] = rapidPlanTaskSpec{ConfirmOutbound: falsePtr()}
				}
				outbound := false
				switch rapid.IntRange(0, 2).Draw(rt, "out_trigger") {
				case 0:
					specs[rapid.IntRange(0, n-1).Draw(rt, "out_idx")].ConfirmOutbound = rapidBoolPtr(true)
				case 1:
					specs[rapid.IntRange(0, n-1).Draw(rt, "out_idx2")].Sensitive = true
				default:
					outbound = true
				}
				for i := range specs {
					if i > 0 && randBool(fmt.Sprintf("out_extra_%d", i)) {
						specs[i].OwnerStep = randBool(fmt.Sprintf("out_owner_%d", i))
					}
				}
				return specs, nil, outbound
			case "reason_owner_step":
				n := rapid.IntRange(1, 3).Draw(rt, "owner_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					specs[i] = rapidPlanTaskSpec{ConfirmOutbound: falsePtr(),
						RequestGate: randBool(fmt.Sprintf("owner_gate_%d", i)), Continuation: randBool(fmt.Sprintf("owner_cont_%d", i))}
				}
				specs[rapid.IntRange(0, n-1).Draw(rt, "owner_idx")].OwnerStep = true
				return specs, nil, false
			case "reason_request_gate":
				n := rapid.IntRange(1, 3).Draw(rt, "gate_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					specs[i] = rapidPlanTaskSpec{ConfirmOutbound: falsePtr(),
						Continuation: randBool(fmt.Sprintf("gate_cont_%d", i))}
				}
				specs[rapid.IntRange(0, n-1).Draw(rt, "gate_idx")].RequestGate = true
				return specs, nil, false
			case "reason_continuation":
				n := rapid.IntRange(1, 3).Draw(rt, "cont_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					specs[i] = rapidPlanTaskSpec{ConfirmOutbound: falsePtr()}
				}
				specs[rapid.IntRange(0, n-1).Draw(rt, "cont_idx")].Continuation = true
				return specs, nil, false
			case "reason_remember":
				n := rapid.IntRange(1, 3).Draw(rt, "remember_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					specs[i] = rapidPlanTaskSpec{ConfirmOutbound: falsePtr()}
				}
				var overlaps []assistantwire.PlanTaskOverlap
				if n > 1 {
					covered := rapid.IntRange(1, n-1).Draw(rt, "remember_covered")
					for i := 0; i < covered; i++ {
						overlaps = append(overlaps, assistantwire.PlanTaskOverlap{TaskIndex: i,
							Certainty: assistantwire.PlanOverlapCertaintyConfirmed})
					}
					if randBool("remember_suspected") {
						overlaps = append(overlaps, assistantwire.PlanTaskOverlap{TaskIndex: rapid.IntRange(0, n-1).Draw(rt, "remember_susp"),
							Certainty: assistantwire.PlanOverlapCertaintySuspected})
					}
				}
				specs = append(specs, rapidPlanTaskSpec{ConfirmOutbound: falsePtr(), Readonly: true, Skipped: randBool("remember_extra_skip")})
				return specs, overlaps, false
			case "legacy_with_overlaps":
				n := rapid.IntRange(1, 3).Draw(rt, "legacy_n")
				specs := make([]rapidPlanTaskSpec, n)
				for i := range specs {
					if randBool(fmt.Sprintf("legacy_skip_%d", i)) {
						specs[i] = rapidPlanTaskSpec{Skipped: true, ConfirmOutbound: rapidBoolPtr(randBool(fmt.Sprintf("legacy_confirm_%d", i)))}
					}
				}
				certain := []assistantwire.PlanOverlapCertainty{assistantwire.PlanOverlapCertaintyConfirmed, assistantwire.PlanOverlapCertaintySuspected}[rapid.IntRange(0, 1).Draw(rt, "legacy_certain")]
				return specs, overlap(rapid.IntRange(-1, 4).Draw(rt, "legacy_idx"), certain), false
			default:
				panic("unknown plan start branch: " + branch)
			}
		}
		branches := []string{
			"nil_legacy_without_overlaps", "reason_outbound", "reason_owner_step", "reason_request_gate",
			"reason_continuation", "reason_remember", "legacy_with_overlaps",
		}
		samples := rapid.IntRange(30, 60).Draw(rt, "branch_samples")
		for i := 0; i < samples; i++ {
			branch := branches[rapid.IntRange(0, len(branches)-1).Draw(rt, fmtLabel("branch", i))]
			specs, overlaps, outbound := caseFor(branch)
			rapidPlanStartCheck(t, genHits, specs, overlaps, outbound)
		}
		// Additional random plan shapes for exploration.
		n := rapid.IntRange(0, 5).Draw(rt, "task_count")
		specs := make([]rapidPlanTaskSpec, 0, n)
		for i := 0; i < n; i++ {
			s := rapidPlanTaskSpec{
				Skipped:      randBool(fmtLabel("skipped", i)),
				Readonly:     randBool(fmtLabel("readonly", i)),
				Sensitive:    randBool(fmtLabel("sensitive", i)),
				OwnerStep:    randBool(fmtLabel("owner_step", i)),
				RequestGate:  randBool(fmtLabel("request_gate", i)),
				Continuation: randBool(fmtLabel("continuation", i)),
			}
			switch rapid.IntRange(0, 2).Draw(rt, fmtLabel("confirm", i)) {
			case 0:
				s.ConfirmOutbound = rapidBoolPtr(false)
			case 1:
				s.ConfirmOutbound = rapidBoolPtr(true)
			}
			specs = append(specs, s)
		}
		overlapN := rapid.IntRange(0, 3).Draw(rt, "overlap_count")
		var overlaps []assistantwire.PlanTaskOverlap
		for i := 0; i < overlapN; i++ {
			cert := []assistantwire.PlanOverlapCertainty{assistantwire.PlanOverlapCertaintyConfirmed, assistantwire.PlanOverlapCertaintySuspected}[rapid.IntRange(0, 1).Draw(rt, fmtLabel("certainty", i))]
			overlaps = append(overlaps, assistantwire.PlanTaskOverlap{
				TaskIndex: rapid.IntRange(-1, 5).Draw(rt, fmtLabel("overlap_index", i)), Certainty: cert,
			})
		}
		rapidPlanStartCheck(t, genHits, specs, overlaps, randBool("outbound"))
	})
	rapidRequireBranchHits(t, genHits, required)
}

func fmtLabel(prefix string, i int) string {
	// Keep generated labels unique per task index without importing fmt.
	return prefix + "_" + string(rune('0'+i))
}

// --- CloseoutOwnerCardSuppressed -------------------------------------------

func rapidCloseoutOracle(co *proto.Closeout, link *proto.WorkLink, supervised, background bool) bool {
	return co != nil && co.Unblock == "user" && link == nil && (supervised || background)
}

func TestRapidCloseoutOwnerCardSuppressedMatrix(t *testing.T) {
	required := []string{
		"kept_nil_closeout", "kept_non_user", "kept_link", "kept_bare",
		"suppressed", "suppressed_supervised", "suppressed_background",
	}
	check := func(hits map[string]int, co *proto.Closeout, link *proto.WorkLink, supervised, background bool) {
		t.Helper()
		got := cardpolicy.CloseoutOwnerCardSuppressed(co, link, supervised, background)
		want := rapidCloseoutOracle(co, link, supervised, background)
		if got != want {
			t.Fatalf("CloseoutOwnerCardSuppressed(%+v, %v, %v, %v) = %v, oracle = %v", co, link, supervised, background, got, want)
		}
		switch {
		case co == nil:
			hits["kept_nil_closeout"]++
		case co.Unblock != "user":
			hits["kept_non_user"]++
		case link != nil:
			hits["kept_link"]++
		case supervised || background:
			hits["suppressed"]++
			if supervised {
				hits["suppressed_supervised"]++
			}
			if background {
				hits["suppressed_background"]++
			}
		default:
			hits["kept_bare"]++
		}
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses cover every input class.
	for _, co := range []*proto.Closeout{nil, {Unblock: ""}, {Unblock: "agent"}, {Unblock: "user"}} {
		for _, link := range []*proto.WorkLink{nil, {URL: "https://example.com/auth"}} {
			for _, sup := range []bool{false, true} {
				for _, bg := range []bool{false, true} {
					check(witnessHits, co, link, sup, bg)
				}
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(14, 28).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			var co *proto.Closeout
			switch rapid.IntRange(0, 5).Draw(rt, lb("co_kind")) {
			case 0:
				co = nil
			case 1:
				co = &proto.Closeout{Unblock: []string{"", "agent", "environment"}[rapid.IntRange(0, 2).Draw(rt, lb("unblock"))],
					Status: proto.CloseoutNotDone, Waiting: []string{"", "waiting for review", "needs the owner"}[rapid.IntRange(0, 2).Draw(rt, lb("waiting"))]}
			default:
				co = &proto.Closeout{Unblock: "user", Status: proto.CloseoutNotDone,
					Waiting: []string{"", "waiting for review", "needs the owner"}[rapid.IntRange(0, 2).Draw(rt, lb("waiting2"))]}
			}
			var link *proto.WorkLink
			if rapid.Bool().Draw(rt, lb("has_link")) {
				link = &proto.WorkLink{URL: "https://example.com/" + []string{"auth", "login", "oauth"}[rapid.IntRange(0, 2).Draw(rt, lb("link_path"))]}
			}
			check(genHits, co, link, rapid.Bool().Draw(rt, lb("sup")), rapid.Bool().Draw(rt, lb("bg")))
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- AskText / SameAsk ------------------------------------------------------

func rapidAskTextOracle(questions []proto.Question) string {
	var b strings.Builder
	for _, q := range questions {
		for _, r := range strings.ToLower(q.Question) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func rapidSameAskOracle(a, b string) bool {
	if a == b {
		return true
	}
	pairs := func(s string) map[[2]rune]int {
		r := []rune(s)
		out := map[[2]rune]int{}
		for i := 0; i+1 < len(r); i++ {
			out[[2]rune{r[i], r[i+1]}]++
		}
		return out
	}
	pa, pb := pairs(a), pairs(b)
	na, nb, both := 0, 0, 0
	for k, n := range pa {
		na += n
		both += min(n, pb[k])
	}
	for _, n := range pb {
		nb += n
	}
	return na+nb > 0 && float64(2*both)/float64(na+nb) >= 0.8
}

func TestRapidAskTextAndSameAskSimilarity(t *testing.T) {
	required := []string{"identical_text_true", "short_text_false", "similar_true", "similar_false"}
	vocab := []string{"merge", "the", "PR", "now", "push", "branch", "deploy", "test", "runner", "wait",
		"\u5408\u5e76", "\u63a8\u9001", "\u90e8\u7f72", "\u5206\u652f", "\u73b0\u5728", "\u6d4b\u8bd5", "runner", "0.14.0", "\uff1f", "?", "!", ",", " "}
	drawQuestions := func(rt *rapid.T, label string) []proto.Question {
		n := rapid.IntRange(0, 3).Draw(rt, label+"_count")
		out := make([]proto.Question, 0, n)
		for i := 0; i < n; i++ {
			words := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("%s_%d_words", label, i))
			var b strings.Builder
			for j := 0; j < words; j++ {
				b.WriteString(vocab[rapid.IntRange(0, len(vocab)-1).Draw(rt, fmt.Sprintf("%s_%d_%d", label, i, j))])
			}
			out = append(out, proto.Question{Question: b.String()})
		}
		return out
	}
	check := func(hits map[string]int, a, b []proto.Question) {
		t.Helper()
		ta, wantA := cardpolicy.AskText(a), rapidAskTextOracle(a)
		tb, wantB := cardpolicy.AskText(b), rapidAskTextOracle(b)
		if ta != wantA || tb != wantB {
			t.Fatalf("AskText = (%q, %q), oracle = (%q, %q)", ta, tb, wantA, wantB)
		}
		got := cardpolicy.SameAsk(ta, tb)
		want := rapidSameAskOracle(ta, tb)
		if got != want {
			t.Fatalf("SameAsk(%q, %q) = %v, oracle = %v", ta, tb, got, want)
		}
		if cardpolicy.SameAsk(ta, tb) != cardpolicy.SameAsk(tb, ta) {
			t.Fatalf("SameAsk not symmetric for %q/%q", ta, tb)
		}
		if !cardpolicy.SameAsk(ta, ta) {
			t.Fatalf("SameAsk not reflexive for %q", ta)
		}
		switch {
		case ta == tb:
			hits["identical_text_true"]++
		case len([]rune(ta)) < 2 || len([]rune(tb)) < 2:
			hits["short_text_false"]++
		case got:
			hits["similar_true"]++
		default:
			hits["similar_false"]++
		}
	}
	q := func(s ...string) []proto.Question {
		out := make([]proto.Question, 0, len(s))
		for _, one := range s {
			out = append(out, proto.Question{Question: one})
		}
		return out
	}
	witnessHits := map[string]int{}
	witnesses := []struct{ a, b []proto.Question }{
		{q(""), q("")},
		{q("a"), q("b")},
		{q("\u7b49 runner \u6062\u590d + im-extension 0.14.0 \u53d1\u7248"), q("\u7b49 runner \u6062\u590d\u548c im-extension 0.14.0 \u53d1\u7248")},
		{q("\u7528\u54ea\u4e2a\u5206\u652f\uff1f"), q("\u7528\u54ea\u4e2a\u5206\u652f?")},
		{q("\u7528\u54ea\u4e2a\u5206\u652f\uff1f"), q("\u8981\u4e0d\u8981\u5408\u5e76\uff1f")},
		{q("PR #100 \u8fd8\u662f Draft\uff0c\u4e0b\u4e00\u6b65\uff1f"), q("PR #3407 \u7684 CI \u4e00\u76f4\u6392\u961f\uff0c\u63a5\u4e0b\u6765\u600e\u4e48\u5904\u7406\uff1f")},
		{q("First?", "Second!"), q("first", "second")},
	}
	for _, w := range witnesses {
		check(witnessHits, w.a, w.b)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		runes := []string{"a", "b", "?", "\u4e2d"}
		pairs := [][2]string{
			{"\u7b49 runner \u6062\u590d + im-extension 0.14.0 \u53d1\u7248", "\u7b49 runner \u6062\u590d\u548c im-extension 0.14.0 \u53d1\u7248"},
			{"\u7528\u54ea\u4e2a\u5206\u652f\uff1f", "\u7528\u54ea\u4e2a\u5206\u652f?"},
			{"wait for the runner + release", "wait for the runner and release"},
		}
		chars := []string{"a", "b", "c", "x", "0", "\u4e2d"}
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, sample) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				base := drawQuestions(rt, lb("identical_base"))
				same := make([]proto.Question, len(base))
				copy(same, base)
				check(genHits, base, same)
			case 1:
				i := rapid.IntRange(0, len(runes)-1).Draw(rt, lb("short_i"))
				j := rapid.IntRange(0, len(runes)-2).Draw(rt, lb("short_j"))
				if j >= i {
					j++
				}
				check(genHits, q(runes[i]), q(runes[j]))
			case 2:
				pair := pairs[rapid.IntRange(0, len(pairs)-1).Draw(rt, lb("similar_pair"))]
				suffixWords := rapid.IntRange(0, 3).Draw(rt, lb("similar_suffix_count"))
				var suffix strings.Builder
				for k := 0; k < suffixWords; k++ {
					suffix.WriteString(vocab[rapid.IntRange(0, len(vocab)-1).Draw(rt, fmt.Sprintf("similar_suffix_%d_%d", sample, k))])
				}
				check(genHits, q(pair[0]+suffix.String()), q(pair[1]+suffix.String()))
			case 3:
				c1 := chars[rapid.IntRange(0, len(chars)-1).Draw(rt, lb("false_c1"))]
				c2 := chars[rapid.IntRange(0, len(chars)-1).Draw(rt, lb("false_c2"))]
				if c1 == c2 {
					c2 = chars[(rapid.IntRange(0, len(chars)-1).Draw(rt, lb("false_c2b"))+1)%len(chars)]
					if c2 == c1 {
						c2 = "z"
					}
				}
				n1 := rapid.IntRange(3, 8).Draw(rt, lb("false_n1"))
				n2 := rapid.IntRange(3, 8).Draw(rt, lb("false_n2"))
				check(genHits, q(strings.Repeat(c1, n1)), q(strings.Repeat(c2, n2)))
			default:
				check(genHits, drawQuestions(rt, lb("random_a")), drawQuestions(rt, lb("random_b")))
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// --- Book, AskCardHold, RungLeft, WithOwnerReason ---------------------------

type rapidBookLeft struct {
	Asked time.Time
	Owner bool
	Until time.Time
}

func TestRapidBookWaitsAndKeep(t *testing.T) {
	witnessRequired := []string{"leave_owner", "leave_other", "keep_dropped", "keep_kept", "waits_absent", "waits_owner_forever", "waits_until_live", "waits_expired_or_asked_again"}
	genRequired := []string{"leave_owner", "leave_other", "keep_dropped", "keep_kept", "waits_absent", "waits_owner_forever", "waits_until_live", "waits_expired_or_asked_again"}
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	checkWaits := func(hits map[string]int, b *cardpolicy.Book, model map[string]rapidBookLeft, card string, asked, now time.Time) {
		t.Helper()
		got := b.Waits(card, asked, now)
		l, seen := model[card]
		want := seen && l.Asked.Equal(asked) && (l.Owner || now.Before(l.Until))
		if got != want {
			t.Fatalf("Waits(%q, %v, %v) = %v, model = %v (entry=%+v seen=%v)", card, asked, now, got, want, l, seen)
		}
		switch {
		case !seen:
			hits["waits_absent"]++
		case got && l.Owner:
			hits["waits_owner_forever"]++
		case got:
			hits["waits_until_live"]++
		default:
			hits["waits_expired_or_asked_again"]++
		}
	}
	leave := func(hits map[string]int, b *cardpolicy.Book, model map[string]rapidBookLeft, card string, asked time.Time, owner bool, until time.Time) {
		t.Helper()
		b.Leave(card, asked, owner, until)
		model[card] = rapidBookLeft{Asked: asked, Owner: owner, Until: until}
		if owner {
			hits["leave_owner"]++
		} else {
			hits["leave_other"]++
		}
	}
	keep := func(hits map[string]int, b *cardpolicy.Book, model map[string]rapidBookLeft, live func(string) bool) {
		t.Helper()
		b.Keep(live)
		dropped := false
		for id := range model {
			if !live(id) {
				delete(model, id)
				dropped = true
			}
		}
		if dropped {
			hits["keep_dropped"]++
		} else {
			hits["keep_kept"]++
		}
	}

	witnessHits := map[string]int{}
	var wb cardpolicy.Book
	wmodel := map[string]rapidBookLeft{}
	checkWaits(witnessHits, &wb, wmodel, "missing", base, base)
	leave(witnessHits, &wb, wmodel, "owner", base, true, base.Add(time.Minute))
	checkWaits(witnessHits, &wb, wmodel, "owner", base, base.Add(24*time.Hour))
	checkWaits(witnessHits, &wb, wmodel, "owner", base.Add(time.Second), base)
	leave(witnessHits, &wb, wmodel, "other", base, false, base.Add(5*time.Minute))
	checkWaits(witnessHits, &wb, wmodel, "other", base, base.Add(time.Minute))
	checkWaits(witnessHits, &wb, wmodel, "other", base, base.Add(5*time.Minute))
	keep(witnessHits, &wb, wmodel, func(card string) bool { return card == "other" })
	checkWaits(witnessHits, &wb, wmodel, "owner", base, base)
	checkWaits(witnessHits, &wb, wmodel, "other", base, base)
	keep(witnessHits, &wb, wmodel, func(card string) bool { return true })
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		ids := []string{"c0", "c1", "c2", "c3"}
		samples := rapid.IntRange(12, 24).Draw(rt, "samples")
		var b cardpolicy.Book
		model := map[string]rapidBookLeft{}
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, sample) }
			randomAsked := func(label string) time.Time {
				return base.Add(time.Duration(rapid.IntRange(-60, 60).Draw(rt, label)) * time.Minute)
			}
			card := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, lb("card"))]
			switch rapid.IntRange(0, 5).Draw(rt, lb("op")) {
			case 0:
				c := card
				if _, ok := model[c]; ok {
					c = "ghost"
				}
				checkWaits(genHits, &b, model, c, randomAsked(lb("absent_asked")), base)
			case 1:
				asked := randomAsked(lb("owner_asked"))
				until := base.Add(time.Duration(rapid.IntRange(-30, 30).Draw(rt, lb("owner_until"))) * time.Minute)
				leave(genHits, &b, model, card, asked, true, until)
				now := base.Add(time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("owner_now"))) * time.Minute)
				checkWaits(genHits, &b, model, card, asked, now)
			case 2:
				asked := randomAsked(lb("other_asked"))
				until := base.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, lb("other_until"))) * time.Minute)
				leave(genHits, &b, model, card, asked, false, until)
				liveNow := until.Add(-time.Duration(rapid.IntRange(1, 10).Draw(rt, lb("live_before"))) * time.Minute)
				checkWaits(genHits, &b, model, card, asked, liveNow)
				expiredNow := until.Add(time.Duration(rapid.IntRange(0, 10).Draw(rt, lb("live_after"))) * time.Minute)
				checkWaits(genHits, &b, model, card, asked, expiredNow)
			case 3:
				asked := randomAsked(lb("expired_asked"))
				until := base.Add(-time.Duration(rapid.IntRange(1, 30).Draw(rt, lb("expired_until"))) * time.Minute)
				leave(genHits, &b, model, card, asked, false, until)
				checkWaits(genHits, &b, model, card, asked, base)
			case 4:
				if len(model) == 0 {
					leave(genHits, &b, model, card, randomAsked(lb("seed_asked")), rapid.Bool().Draw(rt, lb("seed_owner")), base.Add(time.Minute))
				}
				keep(genHits, &b, model, func(string) bool { return false })
			default:
				keep(genHits, &b, model, func(string) bool { return true })
			}
		}
	})
	rapidRequireBranchHits(t, genHits, genRequired)
}

const rapidChainExpirySafety = 2 * time.Minute

func rapidAskCardHoldOracle(now, held, since, expiresAt time.Time, chain, shown, busy, deliveryFailed, unreachable bool,
	holdFor, busyMax time.Duration) int {
	if unreachable {
		return cardpolicy.HoldMove
	}
	if !shown {
		if chain && !expiresAt.IsZero() && !now.Add(rapidChainExpirySafety).Before(expiresAt) {
			return cardpolicy.HoldMove
		}
		if busy && (!chain || !deliveryFailed) && now.Sub(held) < busyMax {
			return cardpolicy.HoldPause
		}
	}
	if now.Sub(since) < holdFor {
		return cardpolicy.HoldWait
	}
	return cardpolicy.HoldMove
}

func TestRapidAskCardHoldAndRungLeft(t *testing.T) {
	if cardpolicy.ChainExpirySafety != rapidChainExpirySafety {
		t.Fatalf("ChainExpirySafety = %v, independent specification = %v", cardpolicy.ChainExpirySafety, rapidChainExpirySafety)
	}
	holdRequired := []string{
		"hold_unreachable_move", "hold_near_expiry_move", "hold_busy_pause", "hold_wait", "hold_move",
	}
	checkHold := func(hits map[string]int, now, held, since, expiresAt time.Time, chain, shown, busy, deliveryFailed, unreachable bool,
		holdFor, busyMax time.Duration) {
		t.Helper()
		got := cardpolicy.AskCardHold(now, held, since, expiresAt, chain, shown, busy, deliveryFailed, unreachable, holdFor, busyMax)
		want := rapidAskCardHoldOracle(now, held, since, expiresAt, chain, shown, busy, deliveryFailed, unreachable, holdFor, busyMax)
		if got != want {
			t.Fatalf("AskCardHold(now=%v held=%v since=%v expires=%v chain=%v shown=%v busy=%v failed=%v unreachable=%v holdFor=%v busyMax=%v) = %v, oracle = %v",
				now, held, since, expiresAt, chain, shown, busy, deliveryFailed, unreachable, holdFor, busyMax, got, want)
		}
		switch {
		case unreachable:
			hits["hold_unreachable_move"]++
		case !shown && chain && !expiresAt.IsZero() && !now.Add(rapidChainExpirySafety).Before(expiresAt):
			hits["hold_near_expiry_move"]++
		case !shown && busy && (!chain || !deliveryFailed) && now.Sub(held) < busyMax:
			hits["hold_busy_pause"]++
		case now.Sub(since) < holdFor:
			hits["hold_wait"]++
		default:
			hits["hold_move"]++
		}
	}
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	witnessHits := map[string]int{}
	// Deterministic witnesses around every boundary: near expiry, busy pause,
	// failed relay, zero expiry, delivered card and unreachable rung.
	witness := []struct {
		held, since, expiresAt                  time.Time
		chain, shown, busy, failed, unreachable bool
		holdFor, busyMax                        time.Duration
	}{
		{base, base, base.Add(time.Hour), true, false, true, false, true, 5 * time.Minute, time.Hour},
		{base, base, base.Add(2 * time.Minute), true, false, true, false, false, 5 * time.Minute, time.Hour},
		{base, base, base.Add(2*time.Minute + time.Second), true, false, true, false, false, 5 * time.Minute, time.Hour},
		{base, base, time.Time{}, true, false, true, false, false, 5 * time.Minute, time.Hour},
		{base, base, base.Add(time.Hour), true, false, true, true, false, 5 * time.Minute, time.Hour},
		{base, base, base.Add(time.Hour), true, false, false, false, false, 5 * time.Minute, time.Hour},
		{base, base.Add(-6 * time.Minute), base.Add(time.Hour), true, true, true, false, false, 5 * time.Minute, time.Hour},
		{base, base.Add(-6 * time.Minute), base.Add(time.Hour), false, false, true, false, false, 5 * time.Minute, time.Hour},
		{base.Add(-time.Hour), base, base.Add(time.Minute), true, false, true, true, false, 5 * time.Minute, time.Hour},
		{base, base, base.Add(time.Hour), false, true, false, false, false, 5 * time.Minute, time.Hour},
	}
	for _, w := range witness {
		checkHold(witnessHits, base, w.held, w.since, w.expiresAt, w.chain, w.shown, w.busy, w.failed, w.unreachable, w.holdFor, w.busyMax)
	}
	rapidRequireWitnessHits(t, witnessHits, holdRequired)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		durations := []time.Duration{time.Minute, 5 * time.Minute, time.Hour, 24 * time.Hour}
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, sample) }
			randBool := func(label string) bool { return rapid.Bool().Draw(rt, label) }
			randNow := func(label string) time.Time {
				return base.Add(time.Duration(rapid.IntRange(-120, 120).Draw(rt, label)) * time.Minute)
			}
			randDur := func(label string) time.Duration {
				return durations[rapid.IntRange(0, len(durations)-1).Draw(rt, label)]
			}
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				now := randNow(lb("un_now"))
				checkHold(genHits, now,
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("un_held")))*time.Minute),
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("un_since")))*time.Minute),
					now.Add(time.Duration(rapid.IntRange(-30, 60).Draw(rt, lb("un_exp")))*time.Minute),
					randBool(lb("un_chain")), randBool(lb("un_shown")), randBool(lb("un_busy")), randBool(lb("un_failed")), true,
					randDur(lb("un_hold")), randDur(lb("un_busymax")))
			case 1:
				now := randNow(lb("near_now"))
				expires := now.Add(rapidChainExpirySafety - time.Duration(rapid.IntRange(0, 60).Draw(rt, lb("near_slack")))*time.Second)
				checkHold(genHits, now,
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("near_held")))*time.Minute),
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("near_since")))*time.Minute),
					expires, true, false, randBool(lb("near_busy")), randBool(lb("near_failed")), false,
					randDur(lb("near_hold")), randDur(lb("near_busymax")))
			case 2:
				now := randNow(lb("pause_now"))
				busyMax := randDur(lb("pause_busymax"))
				maxAgo := int(busyMax/time.Minute) - 1
				if maxAgo < 0 {
					maxAgo = 0
				}
				heldAgo := rapid.IntRange(0, maxAgo).Draw(rt, lb("pause_held"))
				chain := randBool(lb("pause_chain"))
				failed := false
				if !chain {
					failed = randBool(lb("pause_failed"))
				}
				checkHold(genHits, now,
					now.Add(-time.Duration(heldAgo)*time.Minute),
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("pause_since")))*time.Minute),
					time.Time{}, chain, false, true, failed, false,
					randDur(lb("pause_hold")), busyMax)
			case 3:
				now := randNow(lb("wait_now"))
				holdFor := randDur(lb("wait_hold"))
				waitAge := time.Duration(rapid.IntRange(0, int(holdFor/time.Minute)-1).Draw(rt, lb("wait_age"))) * time.Minute
				checkHold(genHits, now,
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("wait_held")))*time.Minute),
					now.Add(-waitAge),
					now.Add(time.Duration(rapid.IntRange(-30, 60).Draw(rt, lb("wait_exp")))*time.Minute),
					randBool(lb("wait_chain")), true, randBool(lb("wait_busy")), randBool(lb("wait_failed")), false,
					holdFor, randDur(lb("wait_busymax")))
			default:
				now := randNow(lb("move_now"))
				holdFor := randDur(lb("move_hold"))
				moveAge := holdFor + time.Duration(rapid.IntRange(0, 60).Draw(rt, lb("move_age")))*time.Minute
				checkHold(genHits, now,
					now.Add(-time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("move_held")))*time.Minute),
					now.Add(-moveAge),
					now.Add(time.Duration(rapid.IntRange(-30, 60).Draw(rt, lb("move_exp")))*time.Minute),
					randBool(lb("move_chain")), true, randBool(lb("move_busy")), randBool(lb("move_failed")), false,
					holdFor, randDur(lb("move_busymax")))
			}
		}
	})
	rapidRequireBranchHits(t, genHits, holdRequired)

	// RungLeft: an independent bit-vector oracle for the ladder reachability rule.
	rungRequired := []string{
		"rung_chain_climb", "rung_chain_exhausted", "rung_todo_parked_supervisor",
		"rung_todo_climb_or_supervisor", "rung_todo_supervisor_dead",
	}
	checkRung := func(hits map[string]int, step, n int, chain, parked bool, dead []bool) {
		t.Helper()
		unreachable := func(i int) bool { return i >= 0 && i < len(dead) && dead[i] }
		got := cardpolicy.RungLeft(step, n, chain, parked, unreachable)
		want := false
		found := false
		if !parked {
			for i := step + 1; i < n; i++ {
				if !unreachable(i) {
					found = true
					break
				}
			}
		}
		if found {
			want = true
		} else if !chain && step >= 0 {
			// For a non-chain card the task's supervisor at rung 0 is the fallback.
			want = !unreachable(0)
		}
		if got != want {
			t.Fatalf("RungLeft(step=%d n=%d chain=%v parked=%v dead=%v) = %v, oracle = %v", step, n, chain, parked, dead, got, want)
		}
		switch {
		case got && chain:
			hits["rung_chain_climb"]++
		case got && !chain && parked:
			hits["rung_todo_parked_supervisor"]++
		case got && !chain:
			hits["rung_todo_climb_or_supervisor"]++
		case chain:
			hits["rung_chain_exhausted"]++
		default:
			hits["rung_todo_supervisor_dead"]++
		}
	}
	witnessRungHits := map[string]int{}
	// Deterministic witnesses for every rung outcome class.
	checkRung(witnessRungHits, 0, 3, true, false, []bool{false, false, false})
	checkRung(witnessRungHits, 0, 3, true, false, []bool{false, true, true})
	checkRung(witnessRungHits, 2, 3, true, false, []bool{false, false, true})
	checkRung(witnessRungHits, 2, 3, true, true, []bool{false, false, true})
	checkRung(witnessRungHits, 0, 3, false, false, []bool{false, false, false})
	checkRung(witnessRungHits, 2, 3, false, false, []bool{true, false, true})
	checkRung(witnessRungHits, 2, 3, false, false, []bool{true, true, true})
	checkRung(witnessRungHits, 0, 3, false, true, []bool{false, false, false})
	checkRung(witnessRungHits, 0, 3, false, true, []bool{true, false, false})
	checkRung(witnessRungHits, 0, 1, true, false, []bool{true})
	rapidRequireWitnessHits(t, witnessRungHits, rungRequired)

	genRungHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		drawDead := func(n int, label string) []bool {
			dead := make([]bool, n)
			for i := range dead {
				dead[i] = rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d", label, i))
			}
			return dead
		}
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, sample) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				n := rapid.IntRange(2, 6).Draw(rt, lb("climb_n"))
				step := rapid.IntRange(0, n-2).Draw(rt, lb("climb_step"))
				dead := drawDead(n, lb("climb_dead"))
				dead[rapid.IntRange(step+1, n-1).Draw(rt, lb("climb_live"))] = false
				checkRung(genRungHits, step, n, true, false, dead)
			case 1:
				n := rapid.IntRange(1, 6).Draw(rt, lb("exh_n"))
				dead := make([]bool, n)
				for i := range dead {
					dead[i] = true
				}
				checkRung(genRungHits, rapid.IntRange(0, n).Draw(rt, lb("exh_step")), n, true, rapid.Bool().Draw(rt, lb("exh_parked")), dead)
			case 2:
				n := rapid.IntRange(1, 6).Draw(rt, lb("parked_n"))
				dead := drawDead(n, lb("parked_dead"))
				dead[0] = false
				checkRung(genRungHits, rapid.IntRange(0, n).Draw(rt, lb("parked_step")), n, false, true, dead)
			case 3:
				n := rapid.IntRange(1, 6).Draw(rt, lb("climb_todo_n"))
				dead := drawDead(n, lb("climb_todo_dead"))
				if rapid.Bool().Draw(rt, lb("climb_todo_mode")) {
					for i := range dead {
						dead[i] = true
					}
					dead[0] = false
				} else {
					for i := range dead {
						dead[i] = false
					}
				}
				checkRung(genRungHits, rapid.IntRange(0, n).Draw(rt, lb("climb_todo_step")), n, false, false, dead)
			default:
				n := rapid.IntRange(1, 6).Draw(rt, lb("dead_n"))
				dead := make([]bool, n)
				for i := range dead {
					dead[i] = true
				}
				checkRung(genRungHits, rapid.IntRange(0, n).Draw(rt, lb("dead_step")), n, false, rapid.Bool().Draw(rt, lb("dead_parked")), dead)
			}
		}
	})
	rapidRequireBranchHits(t, genRungHits, rungRequired)
}

func TestRapidWithOwnerReasonCopiesDelegate(t *testing.T) {
	required := []string{"nil_delegate", "non_nil_delegate"}
	check := func(hits map[string]int, d *proto.Delegate, reason string) {
		t.Helper()
		var orig proto.Delegate
		if d != nil {
			orig = *d
		}
		got := cardpolicy.WithOwnerReason(d, reason)
		if got == nil || got.Reason != reason {
			t.Fatalf("WithOwnerReason(%+v, %q) = %+v", d, reason, got)
		}
		if d == nil {
			want := proto.Delegate{Reason: reason}
			if !reflect.DeepEqual(*got, want) {
				t.Fatalf("WithOwnerReason(nil, %q) = %+v, want %+v", reason, *got, want)
			}
			hits["nil_delegate"]++
		} else {
			if d.Reason != orig.Reason || !reflect.DeepEqual(*d, orig) {
				t.Fatalf("WithOwnerReason mutated input: before=%+v after=%+v", orig, *d)
			}
			if got == d {
				t.Fatalf("WithOwnerReason returned the same pointer for non-nil input")
			}
			want := orig
			want.Reason = reason
			if !reflect.DeepEqual(*got, want) {
				t.Fatalf("WithOwnerReason(%+v, %q) = %+v, want %+v", orig, reason, *got, want)
			}
			hits["non_nil_delegate"]++
		}
	}
	witnessHits := map[string]int{}
	check(witnessHits, nil, "why")
	check(witnessHits, &proto.Delegate{What: "a deploy", Reason: "old"}, "why")
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmt.Sprintf("%s_%d", name, sample) }
			reason := []string{"", "why", "owner must decide"}[rapid.IntRange(0, 2).Draw(rt, lb("reason"))]
			if rapid.Bool().Draw(rt, lb("nil_delegate")) {
				check(genHits, nil, reason)
			} else {
				what := []string{"", "merge", "deploy"}[rapid.IntRange(0, 2).Draw(rt, lb("what"))]
				oldReason := []string{"", "old", "kept"}[rapid.IntRange(0, 2).Draw(rt, lb("old_reason"))]
				d := &proto.Delegate{What: what, Reason: oldReason}
				if rapid.Bool().Draw(rt, lb("has_deadline")) {
					deadline := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC).Add(time.Duration(rapid.IntRange(0, 120).Draw(rt, lb("deadline_min"))) * time.Minute)
					d.Deadline = &deadline
				}
				check(genHits, d, reason)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
