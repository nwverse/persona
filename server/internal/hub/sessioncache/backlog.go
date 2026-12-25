package sessioncache

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// BacklogInitialTurns is the number of latest exchanges sent on initial WS subscribe backlog.
	BacklogInitialTurns = 2
	// BacklogMaxPages caps WS catch-up at 4,000 items (8 × 500) before signaling more_after.
	BacklogMaxPages = 8
)

// BacklogTip carries the hub's known transcript watermark and session state for
// reconciliation metadata on degraded or failed backlog frames.
type BacklogTip struct {
	Seq           int
	History       string
	SessionStatus string
	SessionState  string
	SessionRev    int64
}

// BuildBacklogTip combines a machine's last observed stream cursor with the hot
// tail cache tip and listed session metadata.
func BuildBacklogTip(c *Cache, key Key, lastSeq int, lastHistory, status, state string, rev int64) BacklogTip {
	seq, hist := lastSeq, lastHistory
	if cSeq, cHist, ok := c.Tip(key); ok && cSeq > seq {
		seq, hist = cSeq, cHist
	}
	return BacklogTip{
		Seq:           seq,
		History:       hist,
		SessionStatus: status,
		SessionState:  state,
		SessionRev:    rev,
	}
}

// BacklogRetryPolicy bounds transient retries for a single WebSocket backlog page.
type BacklogRetryPolicy struct {
	Delays    []time.Duration
	Wait      func(context.Context, time.Duration) error
	Retryable func(error) bool
}

// DefaultBacklogRetryPolicy retries transient node errors twice with short bounded backoff.
var DefaultBacklogRetryPolicy = BacklogRetryPolicy{
	Delays: []time.Duration{150 * time.Millisecond, 350 * time.Millisecond},
}

// BacklogCallbacks hooks one RunBacklog loop into the hub's RPC, frame delivery,
// and error emission paths.
type BacklogCallbacks struct {
	Fetch   func(params map[string]any, out *Page) error
	Deliver func(page Page, moreAfter, batchMore bool) (keepGoing bool)
	OnError func(after int, err error)
}

// BacklogQuery constructs the cache Query matching one WebSocket backlog page.
func BacklogQuery(since, after int, lazy, fold bool) Query {
	if since > 0 {
		return Query{after: true, afterSeq: after, lazyImages: lazy}
	}
	return Query{turns: BacklogInitialTurns, foldWork: fold, lazyImages: lazy}
}

// BacklogParams builds the session.items RPC parameter map for one WebSocket backlog page.
func BacklogParams(sid string, since, after int, lazy, fold bool) map[string]any {
	params := map[string]any{"session_id": sid, "lazy_images": lazy}
	if since > 0 {
		params["after_seq"] = after
	} else {
		params["turns"] = BacklogInitialTurns
		if fold {
			params["fold_work"] = true
		}
	}
	return params
}

// BacklogNext computes whether a catch-up backlog loop should request another page,
// the next after_seq cursor, and whether maxPages capped the catch-up (more_after).
func BacklogNext(since, page, maxPages int, p Page) (nextAfter int, more bool, cappedMoreAfter bool) {
	items := p.Items()
	more = since > 0 && p.MoreAfter() && len(items) > 0
	if more && page+1 >= maxPages {
		return 0, false, true
	}
	if !more {
		return 0, false, false
	}
	nextAfter = items[len(items)-1].Seq
	if to := p.ToSeq(); to != nil && *to > nextAfter {
		nextAfter = *to
	}
	return nextAfter, true, false
}

// BacklogFrameState computes the continuation cursor and frame flags for one
// delivered backlog page. Stale fallback pages never loop for another remote
// page and set more_after=true whenever the stale tail is incomplete or behind
// the hub's known tip sequence.
func BacklogFrameState(since, page, maxPages int, p Page, tipSeq int) (nextAfter int, more, moreAfter, batchMore bool) {
	if p.Stale() {
		to := intOf(p.ToSeq())
		return 0, false, p.MoreAfter() || (tipSeq > 0 && to < tipSeq), false
	}
	nextAfter, more, capped := BacklogNext(since, page, maxPages, p)
	if capped {
		return 0, false, true, false
	}
	return nextAfter, more, false, more
}

// BacklogErrorFrame builds the WebSocket error frame emitted when backlog
// reconciliation cannot complete, attaching structured incomplete/retryable and
// hub-known tip metadata while preserving the localized error payload.
func BacklogErrorFrame(raw []byte, machineID, sid string, since, after int, err error, tip BacklogTip) map[string]any {
	failure := map[string]any{}
	_ = json.Unmarshal(raw, &failure)
	failure["type"] = "error"
	failure["machine_id"] = machineID
	failure["session_id"] = sid
	failure["backlog"] = true
	failure["incomplete"] = true
	failure["retryable"] = NodeUnavailable(err)
	failure["since_seq"] = since
	failure["after_seq"] = after
	if tip.Seq > 0 {
		failure["latest_seq"] = tip.Seq
	}
	if tip.History != "" {
		failure["history"] = tip.History
	}
	if tip.SessionStatus != "" {
		failure["session_status"] = tip.SessionStatus
	}
	if tip.SessionState != "" {
		failure["session_state"] = tip.SessionState
	}
	if tip.SessionRev > 0 {
		failure["session_rev"] = tip.SessionRev
	}
	return failure
}

// BacklogFetch executes one WebSocket backlog session.items read. When the
// session is listed with a positive revision and the hot tail cache already
// holds a fresh contiguous answer, it serves immediately without contacting
// the node. Otherwise it fences both initial (since == 0) and incremental
// (since > 0) reads with BeginRead, warms the cache with StoreRead on success,
// and falls back to StaleRead on NodeUnavailable failures so clients receive a
// fenced stale snapshot instead of an error frame.
func (c *Cache) BacklogFetch(
	key Key,
	session Session,
	sid string,
	since, after, page int,
	lazy, fold bool,
	fetch func(params map[string]any, out *Page) error,
) (Page, error) {
	return c.BacklogReconcile(
		context.Background(), key, session, sid, since, after, page,
		lazy, fold, false, BacklogRetryPolicy{}, fetch,
	)
}

// BacklogReconcile fetches one WebSocket backlog page with offline stale fast
// path, fresh hot-cache lookup, bounded transient retry on recoverable node
// failures, fenced StoreRead cache warming, and fenced StaleRead fallback for
// both initial (since == 0) and incremental (since > 0) catch-ups.
func (c *Cache) BacklogReconcile(
	ctx context.Context,
	key Key,
	session Session,
	sid string,
	since, after, page int,
	lazy, fold, offline bool,
	policy BacklogRetryPolicy,
	fetch func(params map[string]any, out *Page) error,
) (Page, error) {
	q := BacklogQuery(since, after, lazy, fold)
	if c != nil && offline {
		if p, ok := c.Stale(key, session, q); ok {
			return p, nil
		}
	}
	if c != nil && session.listed && session.rev > 0 {
		if p, ok := c.Lookup(key, session, q); ok {
			return p, nil
		}
	}
	params := BacklogParams(sid, since, after, lazy, fold)
	ticket := c.BeginRead(key)
	wait := policy.Wait
	if wait == nil {
		wait = waitContext
	}
	retryable := policy.Retryable
	if retryable == nil {
		retryable = NodeUnavailable
	}
	var res Page
	var err error
	for attempt := 0; ; attempt++ {
		res = Page{}
		err = fetch(params, &res)
		if err == nil {
			c.StoreRead(key, ticket, session, q, res)
			return res, nil
		}
		if attempt >= len(policy.Delays) || !NodeUnavailable(err) || !retryable(err) {
			break
		}
		if waitErr := wait(ctx, policy.Delays[attempt]); waitErr != nil {
			err = waitErr
			break
		}
		if c != nil && session.listed && session.rev > 0 {
			if p, ok := c.Lookup(key, session, q); ok {
				return p, nil
			}
		}
	}
	if NodeUnavailable(err) {
		if p, ok := c.StaleRead(key, session, q, ticket); ok {
			return p, nil
		}
	}
	return Page{}, err
}

// RunBacklog drives a complete WebSocket backlog reconciliation loop across
// pages up to BacklogMaxPages, delivering each page via cb.Deliver and emitting
// structured failure state via cb.OnError if reconciliation cannot complete.
func (c *Cache) RunBacklog(
	ctx context.Context,
	key Key,
	session Session,
	sid string,
	since int,
	lazy, fold, offline bool,
	tipSeq int,
	policy BacklogRetryPolicy,
	cb BacklogCallbacks,
) {
	after := since
	for page := 0; ; page++ {
		res, err := c.BacklogReconcile(ctx, key, session, sid, since, after, page, lazy, fold, offline, policy, cb.Fetch)
		if err != nil {
			if cb.OnError != nil {
				cb.OnError(after, err)
			}
			return
		}
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(since, page, BacklogMaxPages, res, tipSeq)
		if cb.Deliver != nil && !cb.Deliver(res, moreAfter, batchMore) {
			return
		}
		if !more {
			return
		}
		after = nextAfter
	}
}

// ItemsFrameParams holds the fields serialized into an outbound WebSocket
// type="items" frame.
type ItemsFrameParams struct {
	MachineID        string
	SessionID        string
	Items            []proto.Item
	Span             Span
	CommittedToSeq   *int
	Backlog          bool
	Partial          bool
	Fallback         bool
	Stale            bool
	HasMore          *bool
	MoreAfter        bool
	IncludeHasMore   bool
	IncludeMoreAfter bool
	IncludeBatchMore bool
}

// BuildItemsFrameMap builds the wire JSON map for one WebSocket type="items" frame.
func BuildItemsFrameMap(p ItemsFrameParams) map[string]any {
	items := p.Items
	if items == nil {
		items = []proto.Item{}
	}
	out := map[string]any{
		"type": "items", "machine_id": p.MachineID, "session_id": p.SessionID, "items": items,
	}
	if p.Span.history != "" {
		out["history"] = p.Span.history
	}
	if p.Span.fromSeq != nil {
		out["from_seq"] = *p.Span.fromSeq
	}
	if p.Span.toSeq != nil {
		out["to_seq"] = *p.Span.toSeq
	}
	if p.Span.clearFloorSeq != nil {
		out["clear_floor_seq"] = *p.Span.clearFloorSeq
	}
	if p.CommittedToSeq != nil {
		out["committed_to_seq"] = *p.CommittedToSeq
	}
	if p.Backlog {
		out["backlog"] = true
	}
	if p.Partial {
		out["partial"] = true
	}
	if p.Fallback {
		out["fallback"] = true
	}
	if p.Stale {
		out["stale"] = true
	}
	if p.IncludeHasMore && p.HasMore != nil {
		out["has_more"] = *p.HasMore
	}
	if p.IncludeMoreAfter && p.MoreAfter {
		out["more_after"] = true
	}
	if p.IncludeBatchMore {
		out["batch_more"] = true
	}
	return out
}
