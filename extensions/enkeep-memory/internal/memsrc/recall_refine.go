package memsrc

import (
	"strings"
	"sync"
	"time"
)

// Async light-model refinement hook.
//
// Hard revision 1 (11:08) overrides the design's synchronous 1.5-2.5s refine
// wait: the first shard returns pure-rule results directly (<5ms, zero model
// calls). A light-model refine is only reserved as a background parallel hook,
// disabled by default. Even if a future operator enables it, it must (a) run
// only in the background, (b) never block context assembly or the first token,
// (c) leave results for the NEXT round when they are not ready in time, and
// (d) hard-reject Claude and GPT routes so no new paid channel is introduced.

// RecallRefineConfig is the zero-cost default configuration.
type RecallRefineConfig struct {
	// Enabled defaults to false; capacity confirmation from the gateway owner
	// is a prerequisite before anyone flips it on.
	Enabled bool
	// Route is the candidate model route (e.g. a low-cost non-Claude/non-GPT chain).
	Route string
	// BudgetMS is the background wait budget; the foreground pipeline never waits.
	BudgetMS int
}

// DefaultRecallRefineConfig returns the safe pure-rule-only configuration.
func DefaultRecallRefineConfig() RecallRefineConfig {
	return RecallRefineConfig{Enabled: false, Route: "", BudgetMS: 0}
}

// recallForbiddenRouteFragments are hard blocks. Claude is excluded by the
// 11:08 hard revision even though the older generic no-GPT guard allowed it.
var recallForbiddenRouteFragments = []string{
	"gpt", "openai", "codex", "azure", "claude", "anthropic",
}

// SanitizeRecallRefineRoute validates a model route for the optional recall
// refiner. It returns the normalized route and false when the route is empty or
// belongs to a forbidden family (Claude / GPT / OpenAI / Codex / Azure).
func SanitizeRecallRefineRoute(route string) (string, bool) {
	r := strings.ToLower(strings.TrimSpace(route))
	if r == "" {
		return "", false
	}
	for _, bad := range recallForbiddenRouteFragments {
		if strings.Contains(r, bad) {
			return r, false
		}
	}
	// Block o1..o5 style OpenAI reasoning families by token prefix.
	if len(r) >= 2 && r[0] == 'o' && r[1] >= '1' && r[1] <= '5' {
		return r, false
	}
	return r, true
}

// RecallRefiner is the future model call. The default shard ships no
// implementation (nil); tests inject a fake to prove the async contract.
type RecallRefiner interface {
	RefineRecall(req RecallRequest, candidates []RecallItem) ([]string, error)
}

// PendingRefineStore holds background results for the next round. It is bounded
// and TTL-evicted so a slow model can never grow memory or block the pipeline.
type PendingRefineStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxSess int
	vals    map[string]pendingRefine
}

type pendingRefine struct {
	ids   []string
	at    time.Time
	ready bool
}

// NewPendingRefineStore creates the next-round store.
func NewPendingRefineStore() *PendingRefineStore {
	return &PendingRefineStore{ttl: 2 * time.Minute, maxSess: 64, vals: map[string]pendingRefine{}}
}

// Store saves a background result for a later turn.
func (s *PendingRefineStore) Store(sessionID string, ids []string) {
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictLocked(time.Now())
	if len(s.vals) >= s.maxSess {
		for k := range s.vals {
			delete(s.vals, k)
			break
		}
	}
	cp := append([]string(nil), ids...)
	s.vals[sessionID] = pendingRefine{ids: cp, at: time.Now(), ready: true}
}

// Take returns and clears a pending result for the next round (consume-once).
func (s *PendingRefineStore) Take(sessionID string) ([]string, bool) {
	if s == nil || sessionID == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.vals[sessionID]
	if !ok || time.Since(v.at) > s.ttl {
		delete(s.vals, sessionID)
		return nil, false
	}
	delete(s.vals, sessionID)
	return append([]string(nil), v.ids...), true
}

func (s *PendingRefineStore) evictLocked(now time.Time) {
	for k, v := range s.vals {
		if now.Sub(v.at) > s.ttl {
			delete(s.vals, k)
		}
	}
}

// LaunchBackgroundRefine starts the optional refiner without blocking. It
// returns false (and does nothing) when disabled, the route is forbidden, or
// no refiner is supplied. The caller's SelectRecall result is never affected.
func LaunchBackgroundRefine(cfg RecallRefineConfig, refiner RecallRefiner, req RecallRequest, candidates []RecallItem, store *PendingRefineStore) bool {
	if !cfg.Enabled || refiner == nil || store == nil {
		return false
	}
	if _, ok := SanitizeRecallRefineRoute(cfg.Route); !ok {
		return false
	}
	snapshotReq := req
	snapshotCands := append([]RecallItem(nil), candidates...)
	go func() {
		// A background refine is best-effort and may simply be dropped.
		done := make(chan struct{})
		go func() {
			ids, err := refiner.RefineRecall(snapshotReq, snapshotCands)
			if err == nil {
				store.Store(snapshotReq.SessionID, ids)
			}
			close(done)
		}()
		wait := time.Duration(cfg.BudgetMS) * time.Millisecond
		if wait <= 0 || wait > 2500*time.Millisecond {
			wait = 1500 * time.Millisecond
		}
		select {
		case <-done:
		case <-time.After(wait):
			// Not ready in time: leave nothing for this round; the next round
			// picks it up only if the refiner finishes and stores it.
		}
	}()
	return true
}
