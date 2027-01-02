package book

import (
	"context"
)

// ReviewVisibility captures the final verdict after escalation and owner policy have run.
type ReviewVisibility struct {
	id, verdict string
	userCheck   bool
}

func (o *ReviewVisibility) Record(id, verdict string, userCheck bool) {
	o.id, o.verdict, o.userCheck = id, verdict, userCheck
}

func (o ReviewVisibility) Visibility(ctx context.Context, quietInternal func(context.Context, string, bool) bool) (quiet, promote bool) {
	switch o.verdict {
	case ReviewAccepted:
		quiet = quietInternal(ctx, o.id, o.userCheck)
		return quiet, !quiet
	case ReviewNeedsUser:
		return false, true
	default:
		return false, false
	}
}
