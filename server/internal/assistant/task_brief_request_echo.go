package assistant

import (
	"github.com/nwverse/persona/server/internal/db"
	"slices"
	"strings"
)

// A historical check can quote the request without belonging to the formal brief.
// Hide only that exact, untruncated source-backed echo in the read projection. A
// criterion actually present in the brief remains authoritative, even if similar.
// Storage, scope, original words and revision-bound owner actions are not rewritten.
func withoutRequestEcho(t Todo, brief TaskBrief) Todo {
	if t.Supervision == nil || brief.Request == nil || brief.Request.Truncated || brief.Request.Part {
		return t
	}
	norm := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	request := norm(brief.Request.Text)
	canonical := brief.Criteria
	if canonical == nil {
		canonical = brief.DoneWhen
	}
	if request == "" || slices.ContainsFunc(canonical, func(c string) bool { return norm(c) == request }) {
		return t
	}
	same := func(text string) bool { return norm(text) == request }
	out := t
	copy := *t.Supervision
	copy.Criteria = slices.Clone(t.Supervision.Criteria)
	copy.Reviews = slices.Clone(t.Supervision.Reviews)
	for i := range copy.Reviews {
		copy.Reviews[i].Checks = slices.Clone(copy.Reviews[i].Checks)
	}
	out.Supervision = &copy
	out.Supervision.DoneWhen = slices.DeleteFunc(slices.Clone(out.Supervision.DoneWhen), same)
	out.Supervision.Criteria = slices.DeleteFunc(out.Supervision.Criteria, func(c db.TodoCriterion) bool { return same(c.Criterion) })
	for i := range out.Supervision.Reviews {
		out.Supervision.Reviews[i].Checks = slices.DeleteFunc(out.Supervision.Reviews[i].Checks, func(c ReviewCheck) bool { return same(c.Criterion) })
	}
	return out
}
