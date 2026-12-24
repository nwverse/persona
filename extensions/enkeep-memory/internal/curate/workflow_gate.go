package curate

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// normalizeWorkflowObservation trims and bounds the optional process structure.
// Invalid non-empty closed-set values are a schema failure. Fewer than two
// steps is treated as absent (an older or terse answer may carry one action),
// while surplus steps and anti-patterns are clipped to the published limits.
func normalizeWorkflowObservation(o *schema.Observation) bool {
	kind := strings.TrimSpace(o.WorkflowKind)
	if kind != "" {
		kind = entry.NormalizeWorkflowKind(kind)
		if kind == "" {
			return false
		}
	}
	o.WorkflowKind = kind

	taskType := strings.TrimSpace(o.TaskType)
	if taskType != "" {
		taskType = entry.NormalizeTaskType(taskType)
		if taskType == "" {
			return false
		}
	}
	o.TaskType = taskType
	o.TaskHint = strings.TrimSpace(o.TaskHint)
	o.ExitCriteria = strings.TrimSpace(o.ExitCriteria)

	steps := make([]string, 0, len(o.Steps))
	for _, step := range o.Steps {
		step = strings.TrimSpace(step)
		if step == "" {
			continue
		}
		if utf8.RuneCountInString(step) > maxObsField {
			return false
		}
		steps = append(steps, step)
	}
	if len(steps) < 2 {
		steps = nil
	} else if len(steps) > 5 {
		steps = steps[:5]
	}
	o.Steps = steps

	anti := make([]string, 0, len(o.AntiPatterns))
	for _, warning := range o.AntiPatterns {
		warning = strings.TrimSpace(warning)
		if warning == "" {
			continue
		}
		if utf8.RuneCountInString(warning) > maxObsField {
			return false
		}
		anti = append(anti, warning)
	}
	if len(anti) > 2 {
		anti = anti[:2]
	}
	o.AntiPatterns = anti
	return true
}

// applyWorkflowFallbacks fills fields the deterministic impact and choice
// checks require from the richer process structure.
func applyWorkflowFallbacks(o *schema.Observation) {
	if strings.TrimSpace(o.Choice) == "" && len(o.Steps) >= 2 {
		choice := strings.Join(o.Steps, " -> ")
		if utf8.RuneCountInString(choice) > maxObsField {
			runes := []rune(choice)
			choice = string(runes[:maxObsField])
		}
		o.Choice = choice
	}
	if strings.TrimSpace(o.Impact.Moment) == "task_start" && strings.TrimSpace(o.Impact.Object) == "" {
		if object := firstNonEmpty(o.TaskHint, o.TaskType); object != "" {
			o.Impact.Object = object
		}
	}
}

// directUserWorkflowLines returns the user's own non-agreement lines that were
// typed directly rather than relayed by an assistant or a dispatch template.
func directUserWorkflowLines(w *verify.Window, own []obsEvidence) []obsEvidence {
	out := make([]obsEvidence, 0, len(own))
	for _, x := range own {
		if x.who != entry.WhoSelf || x.Role != voice.RoleUser || voice.Agreement(x.Quote) {
			continue
		}
		if w != nil {
			if line, ok := w.All[x.N]; ok && strings.HasPrefix(line.Body, relay.RelayedMark) {
				continue
			}
		}
		out = append(out, x)
	}
	return out
}

// codingAgentWorkflowAllowed is the narrow coding-agent exception: the user
// directly demonstrated or corrected a reusable process, and the answer is not
// a one-off task request or a software/agent specification. The caller has
// already rejected is_software_spec and the dispatched/meta-dev/scheduled
// session classes.
func codingAgentWorkflowAllowed(w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	if o.IsSoftwareSpec || strings.EqualFold(strings.TrimSpace(o.Reach), "one_off") {
		return false
	}
	direct := directUserWorkflowLines(w, own)
	if len(direct) == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(o.Type), "correction") {
		return true
	}
	for _, x := range direct {
		if fastCue.MatchString(x.Quote) {
			return true
		}
	}
	if o.Durable || slices.Contains([]string{"task_kind", "project", "cross_project", "every_turn"}, strings.TrimSpace(o.Reach)) {
		return true
	}
	return len(o.Steps) >= 2
}

// withWorkflowStimulus keeps cited assistant and other-person lines as context
// alongside the user's own primary evidence. Deduplication is by line number
// and quote; the user's rows stay first.
func withWorkflowStimulus(own, all []obsEvidence) []obsEvidence {
	out := slices.Clone(own)
	seen := make(map[string]bool, len(all))
	key := func(x obsEvidence) string {
		return strconv.Itoa(x.N) + "\x00" + x.Quote
	}
	for _, x := range out {
		seen[key(x)] = true
	}
	for _, x := range all {
		k := key(x)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, x)
	}
	return out
}

// hasSubstantiveWorkflowRuling guards dual-track evidence: when other people's
// or the assistant's lines are cited as stimulus, at least one user line must be
// a real modification, decision or correction rather than a bare agreement.
func hasSubstantiveWorkflowRuling(w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	if hasDirectUserCorrection(w, own, o) {
		return true
	}
	for _, x := range directUserWorkflowLines(w, own) {
		if !generic(x.Quote) {
			return true
		}
	}
	return false
}
