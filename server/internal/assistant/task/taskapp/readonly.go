package taskapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// IsReadonlyTask recognizes persisted read-only work and both launch permission spellings. capability=plan is the
// workspace-plus-initial-plan posture, not readonly; dispatchcap owns that distinction for every entry.
func IsReadonlyTask(readonly bool, permission, capability string) bool {
	return dispatchcap.ReadonlyIntent(readonly, permission, capability)
}

// ReadonlyPermission preserves an explicitly requested plan sandbox in Instructions only mode.
func ReadonlyPermission(promptOnly bool, callerMode *string) string {
	if promptOnly && (callerMode == nil || *callerMode != "plan") {
		return "default"
	}
	return "plan"
}

// CheckReadonlyReuse requires a named writable mode and a continuation reason before asking the owner to widen scope.
func CheckReadonlyReuse(id, continuesWhy string, askedMode *string, capability string) (bool, error) {
	why := strings.TrimSpace(continuesWhy)
	explicit := why != "" && why != "continuation" && (askedMode != nil && strings.TrimSpace(*askedMode) != "" || strings.TrimSpace(capability) != "")
	if !explicit {
		return false, i18n.Err("assistant-tasks.readonly_reuse", i18n.Args{"todo": id})
	}
	return true, nil
}

// OwnerReadonlyApproval returns the time of an explicit execute grant made after the read-only dispatch.
// Ordinary owner engagement is not permission to widen a task: only a live decision row marked grants_execute can
// authorize the supervisor's writable continuation. Scoped execution decisions are usable only through the matching
// scope and target check.
func OwnerReadonlyApproval(rows []db.TodoDecisionRow, readonlyAt time.Time) (time.Time, bool) {
	if readonlyAt.IsZero() {
		return time.Time{}, false
	}
	for _, row := range rows {
		if !row.GrantsExecute || row.ExecutionMode != "" || row.SupersededBy != "" || !row.CreatedAt.UTC().After(readonlyAt) {
			continue
		}
		return row.CreatedAt, true
	}
	return time.Time{}, false
}

// AdvanceReadonlyFallback tracks the latest non-resume agent link timestamp separately
// from an answer_resume lower bound so a resumed legacy row without a prior dispatch
// record still preserves a post-resume cutoff while earlier dispatches remain intact.
func AdvanceReadonlyFallback(primary, resume time.Time, source string, linkedAt time.Time) (time.Time, time.Time) {
	if source == "answer_resume" {
		if linkedAt.After(resume) {
			resume = linkedAt
		}
		return primary, resume
	}
	if linkedAt.After(primary) {
		primary = linkedAt
	}
	return primary, resume
}

// ResolveReadonlyFallback prefers the non-resume dispatch timestamp when present and falls
// back to the answer_resume lower bound only when no non-resume link was recorded.
func ResolveReadonlyFallback(primary, resume time.Time) time.Time {
	if !primary.IsZero() {
		return primary
	}
	return resume
}

// ReadonlyAgentsFallback resolves the fallback readonly timestamp across a slice of linked
// agent records indexed by at without pulling assistant root types into taskapp.
func ReadonlyAgentsFallback(n int, at func(int) (source string, linkedAt time.Time)) time.Time {
	var primary, resume time.Time
	for i := range n {
		source, linkedAt := at(i)
		primary, resume = AdvanceReadonlyFallback(primary, resume, source, linkedAt)
	}
	return ResolveReadonlyFallback(primary, resume)
}

// PermissionRank orders modes by the authority retained across a provider or launcher switch.
func PermissionRank(mode string, readonly bool) int {
	switch m := strings.TrimSpace(mode); m {
	case "plan":
		return 0
	case "":
		if readonly {
			return 0
		}
	case "auto", "acceptEdits":
		return 2
	case "dontAsk", "bypassPermissions":
		return 3
	}
	return 1
}

// CheckPlanBrief validates a task's brief and fills the defaults used in model-led planning.
func CheckPlanBrief(title string, goal, continuesWhy *string, continues bool, doneWhen []string, readonly, modelLed bool) (string, error) {
	if continues {
		if *continuesWhy == "" {
			if modelLed {
				*continuesWhy = "continuation"
				return "", nil
			}
			return "", errors.New("continues needs continues_why: one line on why the earlier task stopped and this one takes over")
		}
		return "", nil
	}
	if modelLed {
		if readonly {
			if *goal == "" {
				*goal = textfmt.Clip(textfmt.OneLine(title), 200)
			}
			return "", nil
		}
		if len(doneWhen) == 0 {
			return fmt.Sprintf("Task %q was planned without done_when criteria (open acceptance); verify results against the prompt before accepting.", title), nil
		}
		return "", nil
	}
	var missing []string
	if readonly {
		if *goal == "" {
			missing = append(missing, "goal (what the owner gets from it, in one sentence)")
		}
	} else if len(doneWhen) == 0 {
		missing = append(missing, "done_when (at least one result that can be checked)")
	}
	if len(missing) == 0 {
		return "", nil
	}
	kind := "a writable task"
	if readonly {
		kind = "a read-only task"
	}
	return "", fmt.Errorf("%s needs %s; nothing was planned. Add them and call task_plan again (a task that takes over from another "+
		"gives continues and continues_why instead and keeps that task's brief)", kind, strings.Join(missing, " and "))
}

// ReadonlyContinuationMode applies only to fresh dispatch. A running sandbox never changes mode.
func ReadonlyContinuationMode(stopped, independent, supervisorWithinCeiling, trusted bool) bool {
	return stopped && independent && supervisorWithinCeiling && trusted
}

type auditedStartKey struct{}

func WithAuditedStart(ctx context.Context, machine string) context.Context {
	return context.WithValue(ctx, auditedStartKey{}, machine)
}
func AuditedStartMachine(ctx context.Context) string {
	m, _ := ctx.Value(auditedStartKey{}).(string)
	return m
}

// RecordNoReportChannel updates the set of worker session keys ("<machine>/<session>")
// explicitly confirmed at dispatch to lack a verified reporting entry (neither MCP nor
// a verified CLI executable). When hasChannel is true, the session is removed from the
// set so a worker that gains or starts with a verified entry always restores fail-closed
// enforcement. Nil/empty input stays fail-closed by default.
func RecordNoReportChannel(existing []string, machine, session string, hasChannel bool) []string {
	if machine == "" || session == "" {
		return existing
	}
	key := machine + "/" + session
	if hasChannel {
		out := slices.DeleteFunc(slices.Clone(existing), func(s string) bool { return s == key })
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if slices.Contains(existing, key) {
		return existing
	}
	return append(slices.Clone(existing), key)
}

// AllWorkersConfirmedNoReportChannel reports whether a read-only task has at least one
// active non-review worker and every such worker is explicitly recorded in noReportSessions
// as having no verified reporting entry. Any unmarked, unknown, newly linked, or
// channel-capable worker causes this function to return false (fail-closed).
func AllWorkersConfirmedNoReportChannel(noReportSessions []string, n int, at func(int) (active, isReview bool, machine, session string)) bool {
	if len(noReportSessions) == 0 || n == 0 {
		return false
	}
	workers := 0
	for i := range n {
		active, isReview, machine, session := at(i)
		if !active || isReview {
			continue
		}
		if machine == "" || session == "" {
			return false
		}
		workers++
		if !slices.Contains(noReportSessions, machine+"/"+session) {
			return false
		}
	}
	return workers > 0
}

var workerChecklistMarker = lazyre.New(`^(?:(?:[-*+•]|\p{Nd}+[.)]) +|\p{Nd}+[、．）] *)?(?:\[[ xX]\] +)?`) // i18n-ignore: CJK list numbering a task's checklist lines use, matched in its own text
var workerCriterionMarkup = lazyre.New("(`+[^`]+`+)|" + `\*\*([^*]+)\*\*|__([^_]+)__`)

const workerCriterionPunctuation = ".,;:!?…。，、；：！？" // i18n-ignore: CJK punctuation trimmed from criteria in the task's own words

// WorkerPromptCriteria removes criteria already supplied as checklist lines or longer clauses in the assignment.
// The supervisor keeps the original criteria and the worker sees the original wording of any remaining criteria.
func WorkerPromptCriteria(prompt, taskContext string, doneWhen []string) []string {
	if len(doneWhen) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var paragraphs []string
	for _, body := range []string{prompt, taskContext} {
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			lines[i] = normalizeWorkerCriterionLine(line)
			seen[trimWorkerCriterion(lines[i])] = true
		}
		for paragraph := range strings.SplitSeq(strings.Join(lines, "\n"), "\n\n") {
			paragraphs = append(paragraphs, strings.Join(strings.Fields(paragraph), " "))
		}
	}
	var criteria []string
	for _, criterion := range doneWhen {
		normalized := trimWorkerCriterion(normalizeWorkerCriterionLine(criterion))
		if !seen[normalized] && !workerCriterionInParagraphs(normalized, paragraphs) {
			criteria = append(criteria, criterion)
		}
	}
	return criteria
}

func normalizeWorkerCriterionLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = workerChecklistMarker.ReplaceAllString(text, "")
	// Keep emphasis-like characters inside inline code literal.
	text = workerCriterionMarkup.ReplaceAllString(text, "$1$2$3")
	return strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
}

func trimWorkerCriterion(text string) string {
	return strings.Trim(text, " \"'“”‘’"+workerCriterionPunctuation)
}

// workerCriterionInParagraphs checks longer criteria at clause boundaries so short phrases and partial clauses
// cannot erase a new requirement merely because they share words with the assignment.
func workerCriterionInParagraphs(criterion string, paragraphs []string) bool {
	if utf8.RuneCountInString(criterion) < 20 {
		return false
	}
	for _, paragraph := range paragraphs {
		for start := 0; start < len(paragraph); {
			index := strings.Index(paragraph[start:], criterion)
			if index < 0 {
				break
			}
			i := start + index
			start = i + len(criterion)
			before := strings.TrimSpace(paragraph[:i])
			after := strings.TrimSpace(paragraph[start:])
			left, _ := utf8.DecodeLastRuneInString(before)
			right, _ := utf8.DecodeRuneInString(after)
			if (before == "" || strings.ContainsRune(workerCriterionPunctuation, left)) &&
				(after == "" || strings.ContainsRune(workerCriterionPunctuation, right)) {
				return true
			}
		}
	}
	return false
}
