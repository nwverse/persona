package inboxcontext

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// WriteDraftQuickError writes the mapped HTTP error response for POST /api/v1/inbox/{id}/draft.
func WriteDraftQuickError(w http.ResponseWriter, err error, noItem, policyDenied, stale, unconfigured, withheld, policyBlocked bool, unconfiguredErr error) {
	status, code := DraftQuickHTTPStatus(noItem, policyDenied, stale, unconfigured, withheld, policyBlocked)
	if code == assistantwire.CodeModelUnavailable {
		apierr.WriteCode(w, status, code, unconfiguredErr)
	} else if code != "" {
		apierr.WriteCode(w, status, code, err)
	} else {
		apierr.Write(w, status, err)
	}
}

// WriteReplyCodedError writes the coded error payload for POST /api/v1/inbox/{id}/reply when a known reply error matches.
func WriteReplyCodedError(w http.ResponseWriter, invalidSender, senderChanged, mailTargetChanged, draftDismissed, itemDone bool) bool {
	status, code, msg, ok := ReplyCodedError(i18n.OfWriter(w), invalidSender, senderChanged, mailTargetChanged, draftDismissed, itemDone)
	if !ok {
		return false
	}
	apierr.WriteBody(w, status, map[string]any{"code": code, "error": msg, "retryable": false, "delivered": "none"})
	return true
}

// WriteSetInboxDoneError writes the mapped error for POST /api/v1/inbox/{id}/done.
func WriteSetInboxDoneError(w http.ResponseWriter, err error, noItem bool) {
	if noItem {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	apierr.Write(w, http.StatusInternalServerError, err)
}

// WriteDocStatusError writes the mapped error for POST /api/v1/inbox/{id}/doc/status.
func WriteDocStatusError(w http.ResponseWriter, err error, noItem, noDocRow bool) {
	switch {
	case noItem:
		apierr.Write(w, http.StatusNotFound, err)
	case noDocRow:
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusBadGateway, err)
	}
}

// WriteInboxRefreshError writes the 502 inbox_refresh_failed payload for POST /api/v1/inbox/refresh.
func WriteInboxRefreshError(w http.ResponseWriter, err error) {
	l := i18n.OfWriter(w)
	apierr.WriteBody(w, http.StatusBadGateway, map[string]any{
		"code":      assistantwire.CodeInboxRefreshFailed,
		"error":     i18n.T(l, "assistant-inbox.refresh_failed"),
		"detail":    i18n.Localize(err, l),
		"retryable": true,
	})
}

// WriteReplyFallbackError writes non-coded error responses for POST /api/v1/inbox/{id}/reply.
func WriteReplyFallbackError(w http.ResponseWriter, err error, noItem, answerOnly bool) {
	switch {
	case noItem:
		apierr.Write(w, http.StatusNotFound, err)
	case answerOnly:
		apierr.Write(w, http.StatusForbidden, err)
	default:
		apierr.Write(w, http.StatusBadGateway, err)
	}
}
