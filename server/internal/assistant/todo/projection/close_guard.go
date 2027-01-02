package projection

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NormalizeRepoGateURL canonicalizes a repository or pull-request URL for delivery-gate matching.
func NormalizeRepoGateURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.IndexAny(raw, "#?"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimRight(raw, "/"))
}

// MapIDs extracts an ID slice from items in order.
func MapIDs[T any](items []T, id func(T) string) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = id(items[i])
	}
	return ids
}

// ProjectSlugs collects distinct non-empty project slugs from facts.
func ProjectSlugs(facts []Facts) map[string]bool {
	projects := map[string]bool{}
	for _, fact := range facts {
		if fact.Project != "" {
			projects[fact.Project] = true
		}
	}
	return projects
}

// ApplySLA applies owner-priority and SLA settings to f.
func (f *Facts) ApplySLA(prioritizeOwner bool, pendingReviewHours, canWaitHours int) {
	f.PrioritizeOwnerRequests = prioritizeOwner
	if pendingReviewHours == 0 {
		f.PendingReviewSLADisabled = true
	} else {
		f.PendingReviewSLAHours = pendingReviewHours
	}
	if canWaitHours == 0 {
		f.CanWaitSLADisabled = true
	} else {
		f.CanWaitSLAHours = canWaitHours
	}
}

// closeGuard projects the highest-priority deterministic close blocker for an open to-do,
// matching the guard order enforced by PATCH {done: true}.
func closeGuard(f *Facts) *assistantwire.TodoCloseGuard {
	if f == nil || f.closed() {
		return nil
	}
	if f.OutsideDecisionPending {
		return &assistantwire.TodoCloseGuard{Code: assistantwire.TodoCloseGuardCodeOutsideDecisionPending}
	}
	return nil
}
