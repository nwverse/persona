package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/rewind"
)

// POST /api/v1/sessions/{mid}/{sid}/rewind (#2436): go back in a Claude session to before one of its messages — the node
// types Claude Code's /rewind into the session's terminal and walks its screens (node/rewind.go). That restores files
// and removes the conversation after the message, so only a full device may ask; an answer-only device (the watch) and
// the tokens an extension holds are refused here and by the lists of what they may call. The handler and its body
// validation live in internal/hub/rewind; this binding supplies the hub's request context and node call.

// rewindMaxPrompt bounds the prompt text in tests that build an oversized body.
const rewindMaxPrompt = rewind.MaxPrompt

// rewindSession is the route's hub binding.
func (h *Hub) rewindSession(w http.ResponseWriter, r *http.Request, m *Machine) {
	rewind.Handler(rewind.Deps{
		FullDevice:  func(ctx context.Context) bool { return principalOf(ctx).Role == roleFull },
		PaneAddress: paneAddress,
		Decode:      decodeJSONBody,
		CallNode: func(w http.ResponseWriter, r *http.Request, method string, params any, timeout time.Duration, outdated string, onErr func(error) bool) (json.RawMessage, bool) {
			var handle []func(error) bool
			if onErr != nil {
				handle = append(handle, onErr)
			}
			return h.callNode(w, r, m, method, params, timeout, outdated, nil, handle...)
		},
		WriteErr:     writeErr,
		WriteBodyErr: writeBodyErr,
		WriteErrCode: writeErrCode,
		WriteRawJSON: writeRawJSON,
		WriteJSON:    writeJSON,
	})(w, r)
}
