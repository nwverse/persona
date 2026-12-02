package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	todoCategoryQueueLimit = 64
	todoCategoryTimeout    = 20 * time.Second
)

type todoCategoryJob struct {
	id      string
	cfg     *todoCategorySettings
	signals todoCategorySignals
}

// Queue at most one pending input per to-do, with a single worker per manager. Bursts beyond the queue's capacity
// leave items uncategorized until their next meaningful edit. Automatic matching never waits for a model.
func (s *Service) queueTodoCategoryLocked(id string, cfg *todoCategorySettings, signals todoCategorySignals) {
	if !cfg.wire.UseAI || !cfg.wire.Enabled {
		return
	}
	active := false
	for _, category := range cfg.wire.Categories {
		if !category.Paused {
			active = true
			break
		}
	}
	if !active {
		return
	}
	b := &s.categories
	job := todoCategoryJob{id: id, cfg: cfg, signals: signals}
	for i, pending := range b.pending {
		if pending.id == id {
			b.pending[i] = job
			return
		}
	}
	if b.running != nil && b.running.id == id && b.running.cfg == cfg && b.running.signals.equal(signals) {
		return
	}
	if len(b.pending) >= todoCategoryQueueLimit {
		return
	}
	if b.running == nil {
		b.running = &job
		go s.runTodoCategoryQueue(s.runCtx(), job)
		return
	}
	b.pending = append(b.pending, job)
}

func (s *Service) runTodoCategoryQueue(ctx context.Context, job todoCategoryJob) {
	b := &s.categories
	for {
		s.runTodoCategoryJob(ctx, job)
		b.mu.Lock()
		if len(b.pending) == 0 || ctx.Err() != nil {
			b.pending = nil
			b.running = nil
			b.mu.Unlock()
			return
		}
		job = b.pending[0]
		b.pending[0] = todoCategoryJob{}
		b.pending = b.pending[1:]
		b.running = new(job)
		b.mu.Unlock()
	}
}

func (s *Service) runTodoCategoryJob(ctx context.Context, job todoCategoryJob) {
	ctx, cancel := context.WithTimeout(ctx, todoCategoryTimeout)
	defer cancel()
	b := &s.categories
	b.mu.Lock()
	current := s.todoCategoryJobCurrentLocked(ctx, job)
	b.mu.Unlock()
	if !current {
		return
	}
	classify := b.classify
	if classify == nil {
		classify = s.askTodoCategoryModel
	}
	id := classify(ctx, job)
	category, ok := job.cfg.category(id)
	if !ok || category.Paused || ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.todoCategoryJobCurrentLocked(ctx, job) {
		return
	}
	if err := s.setTodoCategoryLocked(ctx, job.id, assistantwire.TodoCategoryAssignment{
		CategoryID: id, CategorySource: assistantwire.TodoCategoryByAI,
	}); err != nil {
		s.logf("todo categories: cannot save classification: %v", err)
	}
}

func (s *Service) todoCategoryJobCurrentLocked(ctx context.Context, job todoCategoryJob) bool {
	if ctx.Err() != nil || s.categories.settings.Load() != job.cfg {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, todoCategoryStoreWait)
	defer cancel()
	todo, ok := s.todoNow(job.id)
	if !ok {
		return false
	}
	rows, err := s.todoCategoryRowsLocked(ctx, []string{job.id})
	if err != nil || rows[job.id].CategorySource != "" {
		return false
	}
	signals, err := s.todoCategorySignals(ctx, todo)
	return err == nil && job.signals.equal(signals)
}

func (s *Service) askTodoCategoryModel(ctx context.Context, job todoCategoryJob) assistantwire.TodoCategoryID {
	type modelCategory struct {
		ID   assistantwire.TodoCategoryID `json:"id"`
		Name string                       `json:"name"`
		Hint string                       `json:"hint,omitempty"`
	}
	// The opt-in classifier gets the title and user-supplied category hints. Notes, links, and source contents
	// are unnecessary, and it receives no tools or ability to change a to-do.
	input := struct {
		Title      string          `json:"title"`
		Categories []modelCategory `json:"categories"`
	}{Title: clipRunesTo(job.signals.title, 240)}
	for _, category := range job.cfg.wire.Categories {
		if !category.Paused {
			input.Categories = append(input.Categories, modelCategory{ID: category.ID, Name: category.Name, Hint: category.Hint})
		}
	}
	raw, _ := json.Marshal(input)
	var answer struct {
		CategoryID assistantwire.TodoCategoryID `json:"category_id"`
	}
	req := ai.Request{System: prompts.RenderTodoCategory(), Messages: []ai.Message{{Role: ai.RoleUser, Content: string(raw)}},
		MaxTokens: 80, DisableThinking: true, BoundOutput: true}
	err := s.purposeModel(purposeTriage).JSONRequest(ctx, req, &answer)
	if modelUnconfigured(err) {
		answer.CategoryID = ""
		err = s.purposeModel("kb").JSONRequest(ctx, req, &answer)
	}
	if err != nil {
		return ""
	}
	return answer.CategoryID
}
