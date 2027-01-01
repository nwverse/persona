package repositorystore

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/captures/capturestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
)

// The composite assistant store exposes quick capture through the neutral captureswire port backed by
// assistant/captures/capturestore over db.Executor. Putting this composition wiring here, in the repositorystore
// subpackage rather than the assistant root, keeps the root package's "only shrinks" line budget untouched. The
// capture component depends only on captureswire; this is the composition-root adaptation.

var _ captureswire.Store = (*Store)(nil)

func (s *Store) captureStore() *capturestore.Store {
	if s == nil {
		return nil
	}
	return capturestore.New(s.DB)
}

// Captures is captureswire.Reader.
func (s *Store) Captures(ctx context.Context, filter captureswire.Filter) ([]captureswire.Capture, error) {
	return s.captureStore().Captures(ctx, filter)
}

// InsertCapture is captureswire.Writer.
func (s *Store) InsertCapture(ctx context.Context, capture captureswire.Capture) (captureswire.Capture, bool, error) {
	return s.captureStore().InsertCapture(ctx, capture)
}

// CapturesToSort is captureswire.Writer.
func (s *Store) CapturesToSort(ctx context.Context, maxAttempts, limit int) ([]captureswire.Capture, error) {
	return s.captureStore().CapturesToSort(ctx, maxAttempts, limit)
}

// SetCaptureResult is captureswire.Writer.
func (s *Store) SetCaptureResult(ctx context.Context, id captureswire.CaptureID, status assistantwire.CaptureStatus,
	sort, filedTo []byte, errText string, tried bool) (bool, error) {
	return s.captureStore().SetCaptureResult(ctx, id, status, sort, filedTo, errText, tried)
}
