package kb

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// A conversation's state at its source (#9427, docs/assistant/knowledge.md "Chat state and finished projects"): a
// pull request merged or closed adds no message, so the chat records the state the source reports with every batch,
// and the projects it belongs to are rewritten with it.

// noteChatSource applies the source observations and reports changes to delivery state and URL separately.
func noteChatSource(c *Chat, sc SourceChat, now time.Time) (stateChanged, urlChanged bool) {
	if _, link := canonicalSourceURL(sc.SourceURL); link != "" && link != c.SourceURL {
		c.SourceURL = link
		urlChanged = true
	}
	if sc.State == "" || sc.State == c.State {
		return false, urlChanged
	}
	c.State, c.StateAt = sc.State, sc.StateAt.UTC()
	if c.StateAt.IsZero() {
		c.StateAt = now.UTC()
	}
	return true, urlChanged
}

// recordChatSource saves changed source metadata when Ingest has no new lines.
func (e *Engine) recordChatSource(id string, sc SourceChat) error {
	if sc.State == "" && sc.SourceURL == "" {
		return nil
	}
	e.Store.enterContextDefer()
	defer e.Store.leaveContextDefer()
	e.Store.chatMu.Lock()
	if err := e.Store.recoverIngest(id); err != nil {
		e.Store.chatMu.Unlock()
		return err
	}
	c, ok := e.Store.Chat(id)
	if !ok {
		e.Store.chatMu.Unlock()
		return nil
	}
	stateChanged, urlChanged := noteChatSource(c, sc, time.Now())
	var err error
	if stateChanged || urlChanged {
		// Journal the archive-owned metadata update and its source revision
		// without advancing the message receipt generation.
		err = e.Store.commitIngest(c, nil, archiveDelta[messageReceiptEntries]{}, false, "")
	}
	e.Store.chatMu.Unlock()
	if err != nil {
		return err
	}
	if stateChanged {
		e.chatStateChanged(c)
	}
	return nil
}

// chatStateChanged marks the projects c belongs to for a rewrite, so their summary and one line follow the new state.
// Their Updated stays: nothing was written into them yet.
func (e *Engine) chatStateChanged(c *Chat) {
	seen := map[string]bool{}
	for _, slug := range c.Projects {
		p, ok := e.liveProject(slug)
		if !ok || seen[p.Slug] || p.referenceOnly() || p.Status == "ignored" || p.Dirty {
			continue
		}
		seen[p.Slug] = true
		p.markDirty()
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
			e.logf("project %s: %v", p.Slug, err)
		}
	}
}

// projectEnded reports whether p links chats and every one of them has ended at its source; last is the latest of
// their last messages and state changes.
func (e *Engine) projectEnded(p *Project) (ended bool, last time.Time) {
	return e.projectEndedContext(context.Background(), p)
}

func (e *Engine) projectEndedContext(ctx context.Context, p *Project) (ended bool, last time.Time) {
	if len(p.Chats) == 0 {
		return false, last
	}
	for _, id := range p.Chats {
		if ctx.Err() != nil {
			return false, last
		}
		c, ok := e.Store.Chat(id)
		if !ok || !c.Ended() {
			return false, time.Time{}
		}
		for _, at := range []time.Time{c.LastAt, c.StateAt} {
			if at.After(last) {
				last = at
			}
		}
	}
	return true, last
}

// projectFinishQuiet is how long nothing may have happened to a project whose chats have all ended before
// FinishProjects finishes it.
const projectFinishQuiet = 3 * 24 * time.Hour

// FinishProjects sets to done the projects that are over by the sources' own facts, without a model: active or paused,
// not a long-running direction, status not locked, not busy (an unfinished to-do is filed under it; nil: none is),
// every linked chat ended at its source, and nothing (a chat's message or state change, a timeline entry) for
// projectFinishQuiet. New activity revives such a project as any other (evolveProject). It returns the slugs it
// finished.
func (e *Engine) FinishProjects(now time.Time, busy func(slug string) bool) []string {
	return e.FinishProjectsContext(context.Background(), now, busy)
}

// FinishProjectsContext skips scans and publication once the caller cancels.
func (e *Engine) FinishProjectsContext(ctx context.Context, now time.Time, busy func(string) bool) []string {
	out, _ := e.FinishProjectsWithError(ctx, now, busy)
	return out
}

// FinishProjectsWithError preserves admission failures for the maintenance lane.
func (e *Engine) FinishProjectsWithError(ctx context.Context, now time.Time, busy func(string) bool) ([]string, error) {
	if e.Store.ReadOnly() {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer e.Store.DeferContextCallbacks()()
	projects, _, scanErr := e.scanProjects(ctx, &e.finishScan)
	if !usableCandidatePage(ctx, scanErr, len(projects)) {
		return nil, scanErr
	}
	var out []string
	for _, snapshot := range projects {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if busy != nil && busy(snapshot.Slug) {
			continue
		}
		p, err := e.finishProject(ctx, snapshot.Slug, now)
		if err != nil {
			return out, err
		}
		if p == nil {
			continue
		}
		e.Store.notify(KindProject, p.Slug, "metadata")
		e.Store.notifyContextPut(KindProject, p.Slug, nil, "", false, ctx)
		e.indexContext(ctx, KindProject, p.Slug, p.Name, p.Tagging, p.OneLine, p.Updated)
		out = append(out, p.Slug)
	}
	return out, scanErr
}

// Reread and validate under metaMu, taking the disk phase only after the mutex.
// Writes finish before releasing either lock; all remote observers are outside.
func (e *Engine) finishProject(ctx context.Context, slug string, now time.Time) (*Project, error) {
	s := e.Store
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	phase, end, err := heavydisk.BeginPhase(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	p, ok := s.Project(slug)
	if !ok || !p.Live() || p.referenceOnly() || p.Status != "active" && p.Status != "paused" || p.Kind == "long" || taggingFieldLocked(&p.Tagging, "status") {
		return nil, nil
	}
	ended, last := e.projectEndedContext(phase, p)
	if err := phase.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", heavydisk.ErrPhase, err)
	}
	if !ended {
		return nil, nil
	}
	s.mu.Lock()
	_, err = s.settleLogLocked(p.Slug)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if at := e.lastSettledLogAt(p.Slug); at.After(last) {
		last = at
	}
	if err := phase.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", heavydisk.ErrPhase, err)
	}
	if now.Sub(last) < projectFinishQuiet {
		return nil, nil
	}
	p.Status, p.Updated = "done", e.now().UTC()
	if err := s.writeProjectReplayMetadata(p); err != nil {
		return nil, err
	}
	s.bumpMutationVersion()
	return p, nil
}

// lastSettledLogAt reads the newest timeline time with metaMu already held and
// the timeline settled, including archived shards without taking metaMu again.
func (e *Engine) lastSettledLogAt(slug string) time.Time {
	var line string
	e.Store.scanSettledLog(slug, func(raw []byte) bool {
		line = string(raw)
		return false
	})
	// "- 2006-01-02 15:04 · source · text" (Store.AppendLog)
	if len(line) < len("- 2006-01-02 15:04") {
		return time.Time{}
	}
	at, err := time.ParseInLocation("2006-01-02 15:04", line[2:18], e.Store.Zone())
	if err != nil {
		return time.Time{}
	}
	return at.Add(time.Minute) // the line's minute is cut: count from its end
}
