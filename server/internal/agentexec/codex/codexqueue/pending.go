package codexqueue

import "context"

// pendingParams is the `thread/queue/list` params for the dedupe probe. Field order keeps the
// wire keys sorted: cursor before threadId.
type pendingParams struct {
	Cursor   string `json:"cursor,omitempty"`
	ThreadID string `json:"threadId"`
}

// pendingPage is the narrow list response the probe reads.
type pendingPage struct {
	Data []struct {
		ClientID string `json:"clientUserMessageId"`
	} `json:"data"`
	Next string `json:"nextCursor"`
}

// SubmissionPending reports whether a queued submission carrying id already exists in the
// thread's persistent queue, following every cursor page. Listing is read-only.
func SubmissionPending(ctx context.Context, call Caller, thread, id string) (bool, error) {
	params := pendingParams{ThreadID: thread}
	for {
		var page pendingPage
		if err := call.Call(ctx, "thread/queue/list", params, &page); err != nil {
			return false, err
		}
		for _, message := range page.Data {
			if message.ClientID == id {
				return true, nil
			}
		}
		if page.Next == "" {
			return false, nil
		}
		params.Cursor = page.Next
	}
}
