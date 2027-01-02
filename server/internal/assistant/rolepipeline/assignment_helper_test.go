package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// checkReportAssignment is the guard HandleReport applies on every load of a worker's receipt.
func checkReportAssignment(origin, current *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) error {
	if in.SeatRole != "" && !sameParallelReceiptSeat(origin, current, in.SeatRole) {
		return ErrConflict
	}
	return nil
}

// SubmitReceipt applies an owner request (no origin) or a worker report the way the manager does.
func SubmitReceipt(ctx context.Context, h DeliveryHost, req assistantwire.RolePipelineReceiptRequest, origin *assistantwire.RolePipeline, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	saved, decision, err := ApplyReceipt(func() (*assistantwire.RolePipeline, error) {
		p, err := h.Load(ctx)
		if err != nil || p == nil {
			return p, err
		}
		if origin != nil {
			if err := checkReportAssignment(origin, p, req.Receipt); err != nil {
				return nil, err
			}
		}
		return p, CheckTurn(p, "")
	}, func(p *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
		return h.Save(ctx, p, expected, at)
	}, cleanLook, req.Receipt, req.ExpectedRevision, now)
	if err == nil {
		if ledger, ok := h.(seatLedger); ok {
			saved = releaseRetired(ctx, ledger, saved, now)
		}
	}
	return saved, decision, err
}
