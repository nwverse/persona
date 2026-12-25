package taskworkspace

import (
	"context"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// A separate sort range on existing receipts provides a bounded point-in-time
// lookup. Neither a manual import nor a successful schedule attempt can enter it.
func boundReceiptPrefix(b collectionBinding, cycle string) []byte {
	return []byte("qb/" + okrIDHash(b.Direction) + "/" + okrIDHash(b.Tenure) + "/" + okrIDHash(cycle) + "/" + okrIDHash(b.Task) + "/" + strconv.FormatUint(b.Generation, 10) + "/")
}

func boundReceiptTenurePrefix(direction, tenure string) []byte {
	return []byte("qb/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

// latestBoundMeasuredAt returns the newest committed bound receipt time for a
// tenure. The manual result uses it immediately after its own fenced commit;
// the board uses the cycle-scoped prefix instead.
func (s *okrStore) latestBoundMeasuredAt(ctx context.Context, direction, tenure string) (time.Time, error) {
	prefix := boundReceiptTenurePrefix(direction, tenure)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection), Order: modapi.RecordScanSortDesc,
		Lower: prefix, Upper: okrPrefixEnd(prefix), Limit: 1,
	})
	if err != nil {
		return time.Time{}, err
	}
	if len(page.Records) == 0 {
		return time.Time{}, nil
	}
	receipt, err := okrDecode[okrObservationReceipt](&page.Records[0])
	if err != nil || receipt.Artifact == nil || receipt.BoundMeasuredAt.IsZero() {
		return time.Time{}, nil
	}
	return receipt.BoundMeasuredAt, nil
}

// latestManualRequestForBoard reports the newest admission state for the
// tenure without exposing task, node, source or digest material.
func (s *okrStore) latestManualRequestForBoard(ctx context.Context, direction, tenure string) *manualCollectionRequest {
	request, err := s.latestActiveManualRequest(ctx, direction, tenure)
	if err != nil || request != nil {
		return request
	}
	prefix := okrManualPrefixFor(direction, tenure)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection), Order: modapi.RecordScanSortDesc,
		Lower: prefix, Upper: okrPrefixEnd(prefix), Limit: 1,
	})
	if err != nil || len(page.Records) == 0 {
		return nil
	}
	latest, decodeErr := okrDecode[manualCollectionRequest](&page.Records[0])
	if decodeErr != nil || latest.DirectionID != direction || latest.TenureID != tenure {
		return nil
	}
	return &latest
}

// Reading the board never creates, repairs or starts a task. A missing
// scheduler must not make the historical measurement ledger unreadable.
func (s *okrStore) boardCollection(ctx context.Context, board okrwire.Board, ptr okrActivePointer) *okrwire.CollectionBindingView {
	if board.Cycle == nil || board.Cycle.Cycle.Status != okrwire.CycleStatusActive {
		return nil
	}
	view := &okrwire.CollectionBindingView{State: okrwire.BindingOff}
	if !board.Controls.CollectionAuthorized {
		return view
	}
	view.State = okrwire.BindingUnavailable
	cycle := board.Cycle.Cycle
	if cycle.ID == "" || cycle.ID != ptr.CycleID || cycle.DirectionID != board.DirectionID || cycle.TenureID != board.TenureID || ptr.DirectionID != board.DirectionID || ptr.TenureID != board.TenureID {
		return view
	}
	direction, tenure := string(board.DirectionID), string(board.TenureID)
	if latest := s.latestManualRequestForBoard(ctx, direction, tenure); latest != nil {
		view.ManualState = latest.State
		view.ManualRequestID = okrwire.ManualRequestID(latest.RequestID)
		view.ManualUpdatedAt = latest.UpdatedAt
	}
	record, err := s.get(ctx, okrStateCollection, collectionKey(direction, tenure))
	if err != nil {
		return view
	}
	if record == nil {
		view.State = okrwire.BindingMissing
		return view
	}
	binding, err := okrDecode[collectionBinding](record)
	if err != nil || binding.Direction != direction || binding.Tenure != tenure {
		return view
	}
	live, err := s.checkCollectionOwner(ctx, binding, true)
	if err != nil {
		return view
	}

	prefix := boundReceiptPrefix(binding, string(cycle.ID))
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection), Order: modapi.RecordScanSortDesc,
		Lower: prefix, Upper: okrPrefixEnd(prefix), Limit: 1,
	})
	if err != nil {
		return view
	}
	if len(page.Records) > 0 {
		receipt, err := okrDecode[okrObservationReceipt](&page.Records[0])
		if err != nil || receipt.Artifact == nil || receipt.BoundMeasuredAt.IsZero() {
			return view
		}
		view.LastMeasuredAt = receipt.BoundMeasuredAt
	}
	view.State = okrwire.BindingLive
	view.NextRunAt = live.NextRunAt
	view.LastAttemptAt = live.LastAttemptAt
	view.ManualAllowed = live.Collector.Approved && live.Collector.AllowManual
	return view
}
