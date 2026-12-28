package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type recordingArtifactViewStore struct {
	batches [][]db.ArtifactViewDelta
}

func (s *recordingArtifactViewStore) FlushArtifactViewCounts(_ context.Context, batch []db.ArtifactViewDelta) error {
	cp := append([]db.ArtifactViewDelta(nil), batch...)
	s.batches = append(s.batches, cp)
	return nil
}

func TestFlushArtifactViewsRespectsDRQuarantineAndQuiesce(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("skips during DR quarantine without dropping buffered views", func(t *testing.T) {
		h := &Hub{}
		h.admin.dr.EnterSelfFence(t.Context(), nil, 1, 2, "hub-peer", "observed_higher_term", nil)
		h.artifacts.views.Record("art-dr", now)

		h.flushArtifactViews(t.Context())

		rec := &recordingArtifactViewStore{}
		h.artifacts.views.Flush(t.Context(), rec)
		if len(rec.batches) != 1 || len(rec.batches[0]) != 1 || rec.batches[0][0].ArtifactID != "art-dr" {
			t.Fatalf("buffered views after quarantined flush = %+v, want art-dr preserved", rec.batches)
		}
	})

	t.Run("skips during snapshot quiesce without dropping buffered views", func(t *testing.T) {
		h := &Hub{}
		if err := h.quiesce.pause(t.Context()); err != nil {
			t.Fatalf("quiesce.pause: %v", err)
		}
		h.artifacts.views.Record("art-quiesce", now)

		h.flushArtifactViews(t.Context())

		h.quiesce.resume()
		rec := &recordingArtifactViewStore{}
		h.artifacts.views.Flush(t.Context(), rec)
		if len(rec.batches) != 1 || len(rec.batches[0]) != 1 || rec.batches[0][0].ArtifactID != "art-quiesce" {
			t.Fatalf("buffered views after quiesced flush = %+v, want art-quiesce preserved", rec.batches)
		}
	})
}
