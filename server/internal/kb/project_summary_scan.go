package kb

import (
	"context"
	"errors"
	"time"
)

func eligibleProjectSummary(p *Project) bool {
	return p.Live() && p.Status != "ignored" && !p.referenceOnly() && !p.LocalOnly && len(p.SensitiveCategories) == 0
}

// Use the existing project refresh cadence, including clean projects with no model work.
// Keep the locks local to a single project so user edits can proceed between files.
func (e *Engine) reconcileProjectSummaries(ctx context.Context, projects []*Project, now time.Time) {
	s := e.Store
	if s.ReadOnly() || !s.recordEvents() {
		return
	}
	for _, p := range projects {
		if ctx.Err() != nil {
			return
		}
		if !eligibleProjectSummary(p) || p.Slug == "" || SafeID(p.Slug) != p.Slug {
			continue
		}
		if err := e.checkProjectSummary(p.Slug, now); err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalidProjectSource) {
			e.logf("project %s: checking summary receipt: %v", p.Slug, err)
		}
	}
}

func (e *Engine) checkProjectSummary(slug string, now time.Time) error {
	s := e.Store
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	stamp := statFile(s.path(KindProject, slug, "summary.md"))
	if !stamp.ok || stamp == e.summaryScans[slug] || now.Sub(time.Unix(0, stamp.mod)) < 10*time.Second {
		return nil
	}
	_, status, err := s.republishProjectSummary(slug, stamp)
	if err == nil && (status == SummaryRepublished || status == SummaryRepublishExisting || status == SummaryRepublishEmpty) {
		if e.summaryScans == nil {
			e.summaryScans = make(map[string]fileTime)
		}
		e.summaryScans[slug] = stamp
	}
	return err
}
