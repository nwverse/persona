package kbtools

import (
	"context"
	"log"
	"sync"
	"time"
)

// Closed reason codes for an automatic memory injection that delivered zero
// entries. They name the stage that dropped the round, never the query text,
// entry content or internal source ids. Logs stay free of user content.
const (
	// Query and scene preflight.
	injectQueryFiltered     = "query_filtered"
	injectCallerDenied      = "caller_denied"
	injectRecentUnavailable = "recent_subject_unavailable"
	injectScreenDenied      = "info_screen_denied"
	injectKnowledgeDown     = "knowledge_unavailable"
	injectProjectHidden     = "project_hidden"

	// Provider read.
	injectTimeout           = "timeout"
	injectSourceBackoff     = "source_backoff"
	injectSourceUnavailable = "source_unavailable"
	injectSourceIncomplete  = "source_incomplete"
	injectSourceEmpty       = "source_empty"

	// Post-read filtering and the shared mutation fence.
	injectCandidatesFiltered = "candidates_filtered"
	injectKBChanged          = "kb_changed_during_read"
	injectEmpty              = "empty"
)

// Root assembly gates before MainFacts is called.
const (
	InjectMeetingRoom        = "meeting_room"
	InjectSpacePolicyBlocked = "space_policy_blocked"
	InjectNotEligible        = "not_main_or_leader"
	InjectSpaceScoped        = "space_scoped"
	InjectTopicUnclassified  = "topic_not_classified"
)

type injectTraceKey struct{}

// injectTrace collects the single reason of one automatic-injection round.
// The semantic branch runs in another goroutine, so writes are guarded.
type injectTrace struct {
	start  time.Time
	mu     sync.Mutex
	reason string
}

func withInjectTrace(ctx context.Context) context.Context {
	if injectTraceFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, injectTraceKey{}, &injectTrace{start: time.Now()})
}

func injectTraceFrom(ctx context.Context) *injectTrace {
	tr, _ := ctx.Value(injectTraceKey{}).(*injectTrace)
	return tr
}

// noteInjectReason records the first reason for a zero-entry round. Later
// stages never overwrite an earlier, more specific cause.
func noteInjectReason(ctx context.Context, reason string) {
	if reason == "" {
		return
	}
	if tr := injectTraceFrom(ctx); tr != nil {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if tr.reason == "" {
			tr.reason = reason
		}
	}
}

// BeginAutoInject attaches the per-round trace and returns a finish function
// that logs the closed reason once when no entries were injected.
func BeginAutoInject(ctx context.Context) (context.Context, func(func(string, ...any), int)) {
	ctx = withInjectTrace(ctx)
	tr := injectTraceFrom(ctx)
	return ctx, func(logf func(string, ...any), entries int) { tr.finish(logf, entries) }
}

// NoteAutoInjectReason records a closed reason code on the round trace.
func NoteAutoInjectReason(ctx context.Context, reason string) { noteInjectReason(ctx, reason) }

// LocalPrimaryMemory reports whether the configured primary memory engine is
// a loopback-only provider. Nil, missing or unknown owners fail closed.
func LocalPrimaryMemory(owner any) bool {
	type localPrimaryReader interface {
		LocalPrimaryMemory() bool
	}
	reader, ok := owner.(localPrimaryReader)
	return ok && reader.LocalPrimaryMemory()
}

// LeaderRecallAllowed reports whether an owner-leader direction with a
// non-empty history category may recall. Sensitive directions stay blocked
// unless the primary engine is confirmed loopback-only; per-entry filtering
// still applies downstream.
func LeaderRecallAllowed(topicEmpty, local bool) bool {
	return topicEmpty || local
}

// AssemblyGateReason classifies the pre-provider assembly gates without
// evaluating the provider read. The order mirrors mainFactsSection.
// pendingClear lets a leader follow-up whose single history row was confirmed
// clear proceed while classification is still pending; a post-read recheck
// still discards the section if tagging settles on a sensitive category.
// localLoopback lets a direction whose history carries sensitive categories
// proceed when the primary engine is loopback-only; entries are filtered per
// entry downstream.
func AssemblyGateReason(meeting, spaceBlocked, topicKnown, main, leader, inSpace, pendingClear, localLoopback bool) string {
	switch {
	case meeting:
		return InjectMeetingRoom
	case spaceBlocked:
		return InjectSpacePolicyBlocked
	case !topicKnown && !(leader && (pendingClear || localLoopback)):
		return InjectTopicUnclassified
	case inSpace:
		return InjectSpaceScoped
	case !main && !leader:
		return InjectNotEligible
	default:
		return ""
	}
}

// LogGateSkip logs a gate rejection at the root assembly layer.
func LogGateSkip(logf func(string, ...any), reason string, elapsed time.Duration) {
	emitAutoInject(logf, reason, elapsed)
}

func (tr *injectTrace) reasonOr(fallback string) string {
	if tr == nil {
		return fallback
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.reason != "" {
		return tr.reason
	}
	return fallback
}

func (tr *injectTrace) finish(logf func(string, ...any), entries int) {
	if tr == nil || entries > 0 {
		return
	}
	tr.mu.Lock()
	reason := tr.reason
	start := tr.start
	tr.mu.Unlock()
	if reason == "" {
		reason = injectEmpty
	}
	emitAutoInject(logf, reason, time.Since(start))
}

func emitAutoInject(logf func(string, ...any), reason string, elapsed time.Duration) {
	if reason == "" {
		reason = injectEmpty
	}
	if logf != nil {
		logf("memory auto_inject entries=0 reason=%s elapsed_ms=%d", reason, elapsed.Milliseconds())
		return
	}
	log.Printf("memory auto_inject entries=0 reason=%s elapsed_ms=%d", reason, elapsed.Milliseconds())
}
