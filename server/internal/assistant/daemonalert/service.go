package daemonalert

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Message is the rendered observation passed to the relay adapter.
type Message struct {
	Source      string
	SourceTitle string
	Key         string
	Title       string
	Body        string
	State       string
	Severity    string
	Text        string
}

// Delivery is the adapter's accepted outcome.
type Delivery struct {
	Status      assistantwire.DaemonAlertStatus
	QueuedCount int
}

// Host is the narrow assistant-root adapter: read target facts and persist/deliver one rendered alert. It never
// creates, restarts or unarchives a conversation. A non-nil Rejection is a complete CLI-facing refusal.
type Host struct {
	Resolve func(ctx context.Context, conversationID string) (Target, *Rejection)
	Deliver func(ctx context.Context, target Target, msg Message) (Delivery, *Rejection)
}

// Post applies validation, target authorization, cooldown and rate limits, renders the untrusted-data prompt, and
// hands the result to the relay adapter. It never falls back to an ordinary user message or a phone notification.
func Post(ctx context.Context, in assistantwire.DaemonAlertRequest, book *Book, host Host) assistantwire.DaemonAlertReply {
	alert, rejection := CheckRequest(in)
	if rejection != nil {
		return replyFor("", rejection)
	}
	if book == nil || host.Resolve == nil || host.Deliver == nil {
		return replyFor(alert.ConversationID, failed("unavailable", "daemon alert delivery is not initialized"))
	}
	target, rejection := host.Resolve(ctx, alert.ConversationID)
	if rejection != nil {
		return replyFor(alert.ConversationID, rejection)
	}

	if rejection = Authorize(alert, target.MainID, target.Allowed, target); rejection != nil {
		return replyFor(alert.ConversationID, rejection)
	}

	now := book.Clock()
	if book.Duplicate(target.ID, alert.Source, alert.Key, alert.Severity, now) {
		return assistantwire.DaemonAlertReply{
			Status:         assistantwire.DaemonAlertDeduplicated,
			ConversationID: wireids.ConversationID(target.ID),
			Deduplicated:   true,
		}
	}
	token, retryAfter, limited := book.Reserve(alert.Source, target.ID, now)
	if limited {
		return replyFor(alert.ConversationID, &Rejection{
			Status: assistantwire.DaemonAlertRateLimited, Code: "rate_limited",
			Reason: "too many daemon alerts were posted recently; try again later", RetryAfter: retryAfter,
		})
	}

	text := prompts.RenderDaemonAlert(prompts.DaemonAlert{
		Source: alert.Source, Key: alert.Key, Title: alert.Title, Body: alert.Body,
		State: alert.State, Severity: alert.Severity,
	})
	msg := Message{
		Source: alert.Source, SourceTitle: alert.Source, Key: alert.Key, Title: alert.Title,
		Body: alert.Body, State: alert.State, Severity: alert.Severity, Text: text,
	}
	delivery, rejection := host.Deliver(ctx, target, msg)
	if rejection != nil {
		book.Refund(token)
		return replyFor(alert.ConversationID, rejection)
	}
	switch delivery.Status {
	case assistantwire.DaemonAlertDelivered:
		book.MarkDelivered(target.ID, alert.Source, alert.Key, alert.Severity, book.Clock())
	case assistantwire.DaemonAlertQueued, assistantwire.DaemonAlertReplaced:
	default:
		book.Refund(token)
		return replyFor(alert.ConversationID, failed("delivery_failed", "the relay did not accept the alert"))
	}
	return assistantwire.DaemonAlertReply{
		Status:         delivery.Status,
		ConversationID: wireids.ConversationID(target.ID),
		QueuedCount:    delivery.QueuedCount,
	}
}

// DeliveryRejection maps the shared relay adapter's error to a CLI-facing refusal. A full per-target alert queue is
// rate limiting with a bounded wait; every other relay persistence/delivery failure is a failed delivery.
func DeliveryRejection(err error) *Rejection {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == assistantwire.CodeQueueFull {
		return &Rejection{
			Status: assistantwire.DaemonAlertRateLimited, Code: "queue_full", Reason: err.Error(), RetryAfter: 60,
		}
	}
	return &Rejection{Status: assistantwire.DaemonAlertFailed, Code: "relay_unavailable", Reason: err.Error()}
}

func replyFor(id string, r *Rejection) assistantwire.DaemonAlertReply {
	return assistantwire.DaemonAlertReply{
		Status:         r.Status,
		Code:           r.Code,
		Reason:         r.Reason,
		RetryAfter:     r.RetryAfter,
		ConversationID: wireids.ConversationID(id),
	}
}
