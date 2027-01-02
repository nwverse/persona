package assistant

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const criterionObservationsKey = "assistant.criterion_observations"

// sameCriterionObservationFacts ignores read timestamps and display-only fields. An unchanged provider answer
// must not write the observation book or push a task update; its next event is still allowed to trigger a read.
func sameCriterionObservationFacts(a, b assistantwire.CriterionArtifact) bool {
	return todobook.SameCriterionIdentity(a, b) && a.HeadOid == b.HeadOid &&
		a.CurrentHeadOid == b.CurrentHeadOid && a.Build == b.Build &&
		a.CurrentBuild == b.CurrentBuild && a.ObservedState == b.ObservedState && a.VersionChangedAt == b.VersionChangedAt
}

// Observations have their own durable cache: refreshing provider facts must not count as Agent progress.
type criterionObservationBook struct {
	mu     sync.Mutex
	loaded bool
	byTodo map[string][]assistantwire.CriterionArtifact
}

func (s *Service) loadCriterionObservationsLocked(ctx context.Context) error {
	b := &s.criterionObservations
	if b.loaded {
		return nil
	}
	rows := map[string][]assistantwire.CriterionArtifact{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, criterionObservationsKey, &rows); err != nil {
			return err
		}
	}
	if rows == nil {
		rows = map[string][]assistantwire.CriterionArtifact{}
	}
	b.byTodo, b.loaded = rows, true
	return nil
}

func (s *Service) criterionObservationRows(ctx context.Context) (map[string][]assistantwire.CriterionArtifact, error) {
	b := &s.criterionObservations
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadCriterionObservationsLocked(ctx); err != nil {
		return nil, err
	}
	out := make(map[string][]assistantwire.CriterionArtifact, len(b.byTodo))
	for id, rows := range b.byTodo {
		out[id] = slices.Clone(rows)
	}
	return out, nil
}

func (s *Service) recordCriterionObservation(ctx context.Context, id string, observation assistantwire.CriterionArtifact) error {
	b := &s.criterionObservations
	b.mu.Lock()
	if err := s.loadCriterionObservationsLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	rows := slices.Clone(b.byTodo[id])
	index := -1
	for i, old := range rows {
		if todobook.SameCriterionIdentity(old, observation) {
			index = i
			break
		}
	}
	if index >= 0 {
		old := rows[index]
		prior, _ := time.Parse(time.RFC3339Nano, old.ObservedAt)
		at, _ := time.Parse(time.RFC3339Nano, observation.ObservedAt)
		if at.Before(prior) {
			b.mu.Unlock()
			return nil
		}
		// A merged PR cannot reopen; reject inconsistent later provider observations.
		if old.Kind == assistantwire.CriterionArtifactKindPr && old.ObservedState == "merged" && observation.ObservedState != "merged" {
			b.mu.Unlock()
			return nil
		}
		observation.VersionChangedAt = old.VersionChangedAt
		// A review/comment notification does not carry mergeability. On the same head, retain a conflict observed by
		// the explicit conflict event rather than claiming it cleared; a new head is a new revision and starts unknown.
		if old.ObservedState == "conflicts" && observation.ObservedState == "review" && old.CurrentHeadOid == observation.CurrentHeadOid {
			observation.ObservedState = old.ObservedState
		}
		if old.Kind == assistantwire.CriterionArtifactKindPr && old.ObservedState != "merged" && observation.ObservedState != "merged" && old.CurrentHeadOid != "" && observation.CurrentHeadOid != "" && old.CurrentHeadOid != observation.CurrentHeadOid {
			observation.VersionChangedAt = observation.ObservedAt
		}
		if sameCriterionObservationFacts(old, observation) {
			b.mu.Unlock()
			if s.touchCriterionObservationMemory(id, observation) {
				// The observation timestamp is read-time projection data, not a task-row change. Ask clients to refetch
				// without todosChanged's reminder/board/supervision work or a durable observation write.
				s.todoRevisionChanged()
				s.todosPushSoon()
			}
			return nil
		}
		rows[index] = observation
	} else {
		rows = append(rows, observation)
	}
	next := maps.Clone(b.byTodo)
	next[id] = rows
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, criterionObservationsKey, next); err != nil {
			b.mu.Unlock()
			return err
		}
	}
	b.byTodo = next
	b.mu.Unlock()
	// The book lock is released before taking the to-do book's lock (startup loads in the opposite order).

	s.book().RecordCriterionObservation(id, observation)
	s.todosChanged(ctx)
	return nil
}

// touchCriterionObservationMemory updates only the in-memory read time; unchanged deploy heartbeats wait for the recheck interval.
func (s *Service) touchCriterionObservationMemory(id string, observation assistantwire.CriterionArtifact) bool {
	return s.book().TouchCriterionObservation(id, observation)
}
