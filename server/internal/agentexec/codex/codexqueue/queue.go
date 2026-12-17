package codexqueue

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Entry is one entry of a Codex app-server thread's persistent queue
// (`thread/queue/list`). Only the fields the Send-now reconciliation uses are decoded.
type Entry = entry

type entry struct {
	ID    string `json:"id"`
	Input []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"input"`
}

// Text returns the entry's concatenated text input. Codex stores one text item for an
// owner follow-up; joining every text item keeps matching honest if that shape changes.
func (e entry) Text() string {
	out := ""
	for _, in := range e.Input {
		if in.Type == "text" && in.Text != "" {
			if out != "" {
				out += "\n"
			}
			out += in.Text
		}
	}
	return out
}

// TextOnly reports whether every decoded input item is text. A submission that also carries an
// image, skill mention or another typed item is not safe to steer as text and then delete whole.
func (e entry) TextOnly() bool {
	if len(e.Input) == 0 {
		return false
	}
	for _, in := range e.Input {
		if in.Type != "text" {
			return false
		}
	}
	return true
}

// HasID reports whether the submission carries its queue id.
func (e entry) HasID() bool { return e.ID != "" }

// ListPage is one `thread/queue/list` result page.
type ListPage = listPage

type listPage struct {
	Data       []Entry `json:"data"`
	NextCursor string  `json:"nextCursor"`
}

// MaxPages bounds how many queue pages a Send-now reconcile scans. A personal Codex
// queue is short; the bound only stops a misbehaving cursor loop from making unbounded calls.
// Reaching it is a refusal, never a guess about uniqueness.
const MaxPages = 32

// Caller is the narrow app-server RPC surface the queue core needs. The node's wire and
// stdio connections adapt their lowercase call through CallerFunc.
type Caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// CallerFunc adapts a function to Caller.
type CallerFunc func(ctx context.Context, method string, params, out any) error

// Call implements Caller.
func (f CallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

// listParams orders the wire keys as encoding/json sorts them: cursor before threadId.
type listParams struct {
	Cursor   string `json:"cursor,omitempty"`
	ThreadID string `json:"threadId"`
}

// List reads one `thread/queue/list` page. An empty cursor omits the field.
func List(ctx context.Context, c Caller, threadID, cursor string) (ListPage, error) {
	params := listParams{ThreadID: threadID, Cursor: cursor}
	var page ListPage
	err := c.Call(ctx, "thread/queue/list", params, &page)
	return page, err
}

// ListAll follows nextCursor until the queue is exhausted and returns every entry. It
// refuses past MaxPages instead of truncating, because a truncated list cannot prove
// match uniqueness.
func ListAll(ctx context.Context, c Caller, threadID string) (ListPage, []Entry, error) {
	var all []Entry
	cursor := ""
	var first ListPage
	for pageIndex := 0; pageIndex < MaxPages; pageIndex++ {
		page, err := List(ctx, c, threadID, cursor)
		if err != nil {
			return ListPage{}, nil, err
		}
		if pageIndex == 0 {
			first = page
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return first, all, nil
		}
		cursor = page.NextCursor
	}
	// The node's refusal() attaches delivered=none; keep the identical rpc.Error bytes for
	// direct callers of the core.
	return first, all, &rpc.Error{
		Code:    "send_now_unrecognized",
		Message: "Codex's queue has too many pages to check for a unique message.",
		Data:    json.RawMessage(`{"delivered":"none"}`),
	}
}

// RemovalUncertain reports that the text was steered but its persistent entry could not
// be confirmed removed: it may be delivered again at turn end. It mirrors the Claude send-now
// in-doubt outcome and never triggers a retry of the steer.
func RemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
