package kb

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
	"github.com/nwverse/persona/server/internal/prompts"
)

// projectRetry is a project whose rewrite failed: how many times in a row, and when it may be tried again. Kept in the
// engine's memory, not in the project's file: PutProject would bump its Updated time and tell the clients about a
// change that is not one, and after a restart one more try is cheap.
type projectRetry struct {
	failures int
	at       time.Time
	// about is what failed (a recording's revision, an item's title and time): a source changed since is tried at
	// once, its failures forgotten. "" for steps without a cheap change signal (projects, topics' sources).
	about string
	// chunk: a knowledge points source whose distill call ran out of time: how many timeline lines its next call
	// carries at most (#4350); 0 for no cap.
	chunk int
}

// retrySet is a step's sources whose call failed, by key: the knowledge base's steps that call the model per source
// (projects, topics, recordings, items) put a failing one off this way (retryWait), so it costs a call now and then,
// not every round. Safe for concurrent use: the knowledge points lane runs two calls of a step at once (#4247). It
// lives on the Service's knowledge base state, not the engine, so a new engine (the hub's settings changed) keeps it.
type retrySet struct {
	mu sync.Mutex
	m  map[string]projectRetry
}

// waits: key failed about about and its next try is not due at now. One that changed since waits no more.
func (r *retrySet) waits(key, about string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.m[key]
	return ok && f.about == about && now.Before(f.at)
}

// fail counts one more failure in a row of key, about what it was asked about, and returns its new state: how many
// failures, and when it may be tried again. A failure about something else starts the count again.
func (r *retrySet) fail(key, about string) projectRetry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]projectRetry{}
	}
	f := r.m[key]
	if f.about != about {
		f = projectRetry{about: about}
	}
	f.failures++
	f.at = time.Now().Add(retryWait(f.failures))
	r.m[key] = f
	return f
}

// chunk is how many timeline lines key's next distill call carries at most (shrink); 0 for no cap.
func (r *retrySet) chunk(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.m[key].chunk
}

// shrink caps key's next distill call at lines (after fail: it keeps the failure's wait). clear forgets it.
func (r *retrySet) shrink(key string, lines int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.m[key]; ok {
		f.chunk = lines
		r.m[key] = f
	}
}

// clear forgets key's failures (it succeeded).
func (r *retrySet) clear(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, key)
}

// keep forgets the failures of every key not in due (done, merged or gone in the meantime).
func (r *retrySet) keep(due map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.m {
		if !due[key] {
			delete(r.m, key)
		}
	}
}

// keepPrefix forgets the failures of keys under prefix that are not in due, leaving other prefixes intact.
func (r *retrySet) keepPrefix(prefix string, due map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.m {
		if strings.HasPrefix(key, prefix) && !due[key] {
			delete(r.m, key)
		}
	}
}

// deferred: err puts the work off rather than failing it, so nothing waits for it and the step stops: the connection is
// paused, no model is set up for it (the next round asks again, as before; not a source's fault), or the run ended.
func deferred(ctx context.Context, err error) bool {
	return ai.IsPaused(err) || ai.IsNotConfigured(err) || ctx.Err() != nil
}

type projectDigest struct {
	metadataOnly bool

	Summary    string          `json:"summary"`
	OneLine    string          `json:"one_line"`
	Goal       string          `json:"goal"`
	MyRole     string          `json:"my_role"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	Importance modelImportance `json:"importance"`
	Relevance  modelScore      `json:"relevance"`
	Tags       []string        `json:"tags"`
	Keywords   []string        `json:"keywords"`
}

// projectStarveAfter is how many cooldowns a project may wait without a rewrite before it goes ahead of
// higher-relevance projects. Without it a project with relevance 0 (never rewritten, or locked: applyTags keeps its
// relevance) and a lower-relevance one would never be picked while higher ones come due again every cooldown.
const projectStarveAfter = 2

// projectWaitStart is since when p has been waiting for a rewrite: its last rewrite, or for a project never rewritten
// (whose first score is written by the rewrite itself) since it was created (its update when the creation time is
// missing). A zero start is a project with no recorded time at all.
func projectWaitStart(p *Project) time.Time {
	if !p.RewrittenAt.IsZero() {
		return p.RewrittenAt
	}
	if !p.Created.IsZero() {
		return p.Created
	}
	return p.Updated
}

// projectStarved reports whether p has waited projectStarveAfter cooldowns (or more) since projectWaitStart (its
// last rewrite, or for a never-rewritten project its creation, or its update when that is missing), so it goes ahead
// of a project with a higher relevance that has only just come due. A cooldown of zero or less counts as
// defaultProjectEvery. A project with no recorded time at all has waited longest and is starved at once.
func projectStarved(p *Project, now time.Time, cooldown time.Duration) bool {
	start := projectWaitStart(p)
	if start.IsZero() {
		return true
	}
	if cooldown <= 0 {
		cooldown = defaultProjectEvery
	}
	return now.Sub(start) >= projectStarveAfter*cooldown
}

// projectRefreshBefore orders the dirty projects a round may rewrite: a refresh the owner or the assistant asked for
// goes first; then starved projects (waiting projectStarveAfter cooldowns since their last rewrite, or for a project
// never rewritten since it was created or updated, and at once when it records no time at all), the longest waiting
// first; then the rest by relevance. Ties go by the oldest rewrite, creation and slug, so the order is deterministic.
func projectRefreshBefore(a, b *Project, now time.Time, cooldown time.Duration) bool {
	if a.RefreshAsked != b.RefreshAsked {
		return a.RefreshAsked
	}
	as, bs := projectStarved(a, now, cooldown), projectStarved(b, now, cooldown)
	if as != bs {
		return as
	}
	if as {
		if aw, bw := projectWaitStart(a), projectWaitStart(b); !aw.Equal(bw) {
			return aw.Before(bw)
		}
	}
	if a.Relevance != b.Relevance {
		return a.Relevance > b.Relevance
	}
	if !a.RewrittenAt.Equal(b.RewrittenAt) {
		return a.RewrittenAt.Before(b.RewrittenAt)
	}
	if !a.Created.Equal(b.Created) {
		return a.Created.Before(b.Created)
	}
	return a.Slug < b.Slug
}

// RefreshProjects updates projects with news, including summaries when enabled. It returns the number refreshed
// and makes at most max model calls, including failures. A project whose rewrite failed waits like a chat
// whose compression failed (retryWait), so a model that keeps failing (2026-11-08: a model name the endpoint did not
// serve, 404 every two minutes) does not cost a call and a log line every round. A project rewritten less than the
// pacing's project_cooldown ago waits too, still dirty, so the news it gets meanwhile is one rewrite at the end of the
// cooldown (pacing.go); one the owner or the assistant asked to refresh goes first. A project that has waited
// projectStarveAfter cooldowns without a rewrite (since its last rewrite, or for a never-rewritten project since its
// creation or update; at once when it records no time at all) goes ahead of higher-relevance ones so none is starved
// (projectRefreshBefore).
// Only the knowledge base loop calls it.
func (e *Engine) RefreshProjects(ctx context.Context, max int) int {
	n, _ := e.RefreshProjectsWithError(ctx, max)
	return n
}

// RefreshProjectsWithError also reports disk deferral and cancellation so the
// maintenance lane keeps incomplete work due without charging a model failure.
func (e *Engine) RefreshProjectsWithError(ctx context.Context, max int) (int, error) {
	if e.Model == nil {
		return 0, nil
	}
	projects, ids, scanErr := e.scanProjects(ctx, &e.projectScan)
	if !usableCandidatePage(ctx, scanErr, len(projects)) {
		return 0, scanErr
	}
	now := e.now()
	pace := e.pacing()
	var dirty []*Project
	live := make(map[string]bool, len(ids))
	for _, id := range ids {
		live[id] = true
	}
	for _, p := range projects {
		if p.Dirty && p.Status != "ignored" && p.Live() && !p.referenceOnly() {
			if e.retries().projects.waits(p.Slug, "", now) || !pace.projectDue(p, now) {
				continue
			}
			dirty = append(dirty, p)
		} else {
			e.retries().projects.clear(p.Slug)
		}
	}
	e.retries().projects.keep(live) // Preserve unread-page backoff; prune IDs absent from this cycle.
	sort.Slice(dirty, func(i, j int) bool {
		return projectRefreshBefore(dirty[i], dirty[j], now, pace.projectEvery)
	})
	n, calls := 0, 0
	for _, p := range dirty {
		if calls >= max || ctx.Err() != nil {
			break
		}
		called, err := e.refreshProjectCall(ctx, p)
		if called {
			calls++
		}
		if err != nil {
			if errors.Is(err, ErrReferenceOnly) {
				e.retries().projects.clear(p.Slug)
				e.logf("project %s: %v: skipped in-flight rewrite", p.Slug, err)
				continue
			}
			if errors.Is(err, heavydisk.ErrPhase) || errors.Is(err, heavydisk.ErrBusy) || ctx.Err() != nil {
				return n, err
			}
			if deferred(ctx, err) { // the connection is held, no model, or the run ended: the rest wait (still dirty)
				break
			}
			r := e.retries().projects.fail(p.Slug, "")
			e.logf("project %s: %v (failed %d time(s) in a row, next try in %s)", p.Slug, err, r.failures, retryWait(r.failures))
			continue
		}
		e.retries().projects.clear(p.Slug)
		if called {
			n++
		}
	}
	if err := ctx.Err(); err != nil {
		return n, err
	}
	return n, scanErr
}

func (e *Engine) refreshProject(ctx context.Context, p *Project) error {
	_, err := e.refreshProjectCall(ctx, p)
	return err
}

// projectRefreshTimeout bounds one kb.project digest model call. Large projects ask for up to 8000 output tokens and
// often reach the ceiling, and JSONMax's larger retry shares this same context, so 3 minutes cut long replies mid-read
// ("ai: read stream: context deadline exceeded") and parked the project in the retry backoff. Project refreshes run
// serially in their own lane, so the longer background budget is cheap; set it back to 3*time.Minute to roll back.
const projectRefreshTimeout = 6 * time.Minute

// ProjectSummaryLimit returns the maximum rune count allowed for an auto-generated
// project summary body (excluding the "# <Name>\n\n" heading added by commitProject).
// It allows 20% for Markdown on top of the prompt's 1500/2500 character targets.
func ProjectSummaryLimit(kind string) int {
	if kind == "long" {
		return 2500 * 12 / 10
	}
	return 1500 * 12 / 10
}

func projectSummaryHeading(name string) string {
	return "# " + name + "\n\n"
}

// ProjectSummaryReadLimit returns the full-mode rune ceiling for reading a project's
// summary.md. It matches ProjectSummaryLimit(p.Kind) plus the "# <Name>\n\n" heading
// written by commitProject so any auto-generated summary fits without tail truncation,
// while oversized manual summaries remain bounded.
func ProjectSummaryReadLimit(p *Project) int {
	if p == nil {
		return ProjectSummaryLimit("")
	}
	return ProjectSummaryLimit(p.Kind) + utf8.RuneCountInString(projectSummaryHeading(p.Name))
}

// refreshProjectCall extracts project fields and optionally rewrites the summary. It reports whether it called the model.
func (e *Engine) refreshProjectCall(ctx context.Context, p *Project) (called bool, err error) {
	var current *Project
	var ok bool
	settleErr := func() (err error) {
		defer e.Store.DeferContextCallbacks()()
		e.Store.lockArchive()
		defer e.Store.unlockArchive()
		phase, end, err := heavydisk.BeginPhase(ctx)
		if err != nil {
			return err
		}
		defer func() {
			if phaseErr := phase.Err(); phaseErr != nil {
				err = errors.Join(heavydisk.ErrPhase, err, phaseErr)
			}
			end()
		}()
		if _, err = e.Store.settleLogLocked(p.Slug); err == nil {
			current, ok = e.Store.Project(p.Slug)
		}
		return err
	}()
	if settleErr != nil {
		return false, settleErr
	}
	if !ok || !current.Live() || current.referenceOnly() {
		return false, nil
	}
	p = current
	if err := validateSummaryPolicy(p.SummaryPolicy); err != nil {
		return false, err
	}
	owner := e.knowledgeOwner()
	owner.ProjectMetadataOnly = p.SummaryPolicy == summaryOff
	in := e.projectInput(p)
	in.Language = owner.Language
	in.systemPrompt = prompts.RenderKBProject(owner)
	if canReuseProject(p, in) {
		in.reuseSummary = true
		return false, e.commitProjectContext(ctx, p, in, projectDigest{})
	}
	prepared := projectPromptView(in.KBProjectInput)
	d := projectDigest{metadataOnly: owner.ProjectMetadataOnly}
	cctx, cancel := context.WithTimeout(ctx, projectRefreshTimeout)
	defer cancel()
	if err := jsonMaxNoThinking(cctx, e.modelFor("kb.project"), in.systemPrompt, prompts.RenderKBProjectInput(prepared), 8000, &d); err != nil {
		return true, err
	}
	if err := cctx.Err(); err != nil {
		return true, err
	}
	return true, e.commitProjectContext(ctx, p, in, d)
}

func (e *Engine) projectInput(p *Project) projectInput {
	tags := e.TopTags(40)
	in, _ := e.projectEvidence(p, e.Store.projectTimeline(p, false))
	in.Goal = p.Goal
	in.Tags = tags
	in.Summary = e.Store.Summary(KindProject, p.Slug)
	return in
}
