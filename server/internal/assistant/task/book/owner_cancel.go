package book

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/db"
)

// OwnerCancelRequest carries the immutable facts of one owner-cancel recovery.
type OwnerCancelRequest struct {
	id               string
	reason           string
	expectedVersion  *int64
	decisionID       string
	askPrefix        string
	timeLayout       string
	remove           bool
	checkManualClose bool
	store            any
	hasDB            bool
}

// OwnerCancelHost supplies the root-owned acceptance, investigation and notification facts for one recovery.
// Its methods are named business operations; no lock, live row or reusable write callback crosses the boundary.
type OwnerCancelHost interface {
	PrepareOutsideCancel(ctx context.Context, id string, remove bool) (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error)
	EvalManualClose(base Todo) (string, bool, error)
	CheckOutward(base Todo) error
	LoadCancelRows(base Todo) (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error)
	DeleteRolePipeline(ctx context.Context, id string)
	// AfterCancel runs what follows the write and returns the to-do as it is answered.
	AfterCancel(ctx context.Context, cur Todo, row *db.TodoRow, reason string, now time.Time, result OwnerCancelPublishResult, remove bool) Todo
}

// RecoverOwnerCancel runs the owner-cancel CAS, store transaction and publication inside the book's write and
// supervision-writer boundaries. The root host is called only for its own external facts and after-lock effects.
func (b *Book) RecoverOwnerCancel(ctx context.Context, req OwnerCancelRequest, host OwnerCancelHost) (Todo, error) {
	return lifecycleapi.RunOwnerCancelRecovery(ctx, req.store, req.hasDB, req.id, req.reason, req.expectedVersion,
		req.decisionID, req.askPrefix, req.timeLayout, req.remove, req.checkManualClose,
		func() (Todo, func(), func(context.Context) error, func(context.Context), func(context.Context), error) {
			return host.PrepareOutsideCancel(ctx, req.id, req.remove)
		},
		func() (func(), func()) {
			b.writing.Lock()
			b.reviewWriting.Lock()
			return b.reviewWriting.Unlock, b.writing.Unlock
		},
		func() (Todo, int64, bool, bool, bool) {
			cur, ok := b.Now(req.id)
			return cur, cur.StateRevision, cur.IsConcern(), cur.DoneAt == nil, ok
		},
		host.EvalManualClose,
		host.CheckOutward,
		host.LoadCancelRows,
		func(cur Todo, row *db.TodoRow, sources []db.TodoSupervisionRow, reason string, now time.Time, unlockSup, unlockWrite func()) (Todo, error) {
			published, err := b.applyOwnerCancelPublishLocked(req.id, sources, row, req.remove)
			if err != nil {
				unlockSup()
				unlockWrite()
				return cur, err
			}
			if req.remove {
				unlockSup()
				host.DeleteRolePipeline(ctx, req.id)
				unlockWrite()
				return host.AfterCancel(ctx, cur, row, reason, now, published, true), nil
			}
			unlockSup()
			unlockWrite()
			return host.AfterCancel(ctx, cur, row, reason, now, published, false), nil
		})
}

// WithAskPrefix sets AskPrefix on a new OwnerCancelRequest.
func WithOwnerCancelRequestAskPrefix(v string) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.askPrefix = v }
}

// WithCheckManualClose sets CheckManualClose on a new OwnerCancelRequest.
func WithOwnerCancelRequestCheckManualClose(v bool) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.checkManualClose = v }
}

// WithDecisionID sets DecisionID on a new OwnerCancelRequest.
func WithOwnerCancelRequestDecisionID(v string) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.decisionID = v }
}

// WithExpectedVersion sets ExpectedVersion on a new OwnerCancelRequest.
func WithOwnerCancelRequestExpectedVersion(v *int64) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.expectedVersion = v }
}

// WithHasDB sets HasDB on a new OwnerCancelRequest.
func WithOwnerCancelRequestHasDB(v bool) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.hasDB = v }
}

// WithID sets ID on a new OwnerCancelRequest.
func WithOwnerCancelRequestID(v string) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.id = v }
}

// WithReason sets Reason on a new OwnerCancelRequest.
func WithOwnerCancelRequestReason(v string) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.reason = v }
}

// WithRemove sets Remove on a new OwnerCancelRequest.
func WithOwnerCancelRequestRemove(v bool) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.remove = v }
}

// WithStore sets Store on a new OwnerCancelRequest.
func WithOwnerCancelRequestStore(v any) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.store = v }
}

// WithTimeLayout sets TimeLayout on a new OwnerCancelRequest.
func WithOwnerCancelRequestTimeLayout(v string) func(*OwnerCancelRequest) {
	return func(o *OwnerCancelRequest) { o.timeLayout = v }
}

// NewOwnerCancelRequest builds a OwnerCancelRequest request with explicit options.
func NewOwnerCancelRequest(opts ...func(*OwnerCancelRequest)) OwnerCancelRequest {
	var v OwnerCancelRequest
	for _, opt := range opts {
		opt(&v)
	}
	return v
}
