package taskworkspace

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// legacyProjection renders the new single-direction records as the old Board → CycleSnapshot → Cycle shape for
// frozen phone clients. The old route stays read-only and deprecated; it never exposes the new metric point model,
// presentation state or collection binding.
func (s *okrStore) legacyProjection(ctx context.Context, direction string) (okrwire.Board, error) {
	if _, err := s.requireDirection(ctx, direction); err != nil {
		return okrwire.Board{}, err
	}
	receipt, err := s.ensureLegacyImport(ctx, direction)
	if err != nil {
		return okrwire.Board{}, err
	}
	okr, _, err := s.loadOKR(ctx, direction)
	if err != nil {
		return okrwire.Board{}, err
	}

	board := okrwire.Board{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(receipt.SourceTenureID),
		Controls: okrwire.Controls{
			UIVisible:      false,
			TargetAccepted: false,
		},
		Metrics: []okrwire.MetricBoard{},
	}
	if okr == nil || !okr.Enabled {
		return board, nil
	}

	board.Controls.UIVisible = true
	board.Controls.TargetAccepted = true
	board.ControlsRevision = okr.Revision

	keyResults := make([]okrwire.CycleKeyResult, 0, len(okr.KeyResults))
	for i := range okr.KeyResults {
		kr := okr.KeyResults[i]
		keyResults = append(keyResults, okrwire.CycleKeyResult{
			ID:         okrwire.CycleKeyResultID(kr.ID),
			Title:      kr.Title,
			Status:     okrwire.KeyResultStatus(kr.Status),
			Acceptance: strings.Join(kr.Criteria, "\n"),
			MetricIDs:  []okrwire.MetricID{},
		})
	}
	updatedAt := okr.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	board.Cycle = &okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID:          "direction-okr",
			DirectionID: okrwire.DirectionID(direction),
			TenureID:    okrwire.TenureID(receipt.SourceTenureID),
			Title:       okr.Objective,
			Objective:   okr.Objective,
			Phase:       okrwire.CyclePhaseTracking,
			Status:      okrwire.CycleStatusActive,
		},
		KeyResults: keyResults,
		Metrics:    []okrwire.MetricSpec{},
		Series:     []okrwire.MetricSeries{},
		Revision:   okr.Revision,
		UpdatedAt:  updatedAt,
	}
	return board, nil
}
