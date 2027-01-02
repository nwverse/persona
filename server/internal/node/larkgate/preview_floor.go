package larkgate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// EnforceOutboundPreviewReviewFloor requires full-card review for outward or message-preview
// command-gate cards that produce no usable preview (multi-call, dynamic, inline preview off),
// carry file/media attachments, or have a truncated/empty body.
func EnforceOutboundPreviewReviewFloor(ix *proto.Interaction) {
	if ix == nil || (!ix.OutwardWrite && !ix.IsOutwardCard()) {
		return
	}
	ix.EnforceMessagePreviewReviewFloor()
	if p := ix.MessagePreview; p == nil || p.Truncated || strings.TrimSpace(p.Body) == "" || len(p.Attachments) > 0 {
		ix.RequiresReview = true
	}
}
