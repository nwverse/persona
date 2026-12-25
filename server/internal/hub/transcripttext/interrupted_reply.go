package transcripttext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ManagerCall performs one assistant HTTP request over the owner's bus connection.
type ManagerCall func(ctx context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error)

// NodeCall reads one session.items page from the node.
type NodeCall func(ctx context.Context, method string, params any, out any) error

// MarkSettled replaces the last synthetic placeholder on a latest-turn page when the conversation's recovery notice
// already exists. It fails open: a missing or unavailable manager leaves the node projection untouched. The caller
// supplies the page's owner input; a page that does not contain one is not eligible.
func MarkSettled(ctx context.Context, machineID, sessionID string, items []proto.Item, pageComplete bool, call ManagerCall) []proto.Item {
	if call == nil || machineID == "" || sessionID == "" || len(items) == 0 {
		return items
	}
	last := candidateIndex(items)
	if last < 0 {
		return items
	}
	owner, ok := firstOwnerItem(items)
	if !ok {
		return items
	}
	if owner.ClientMsgID == "" && !pageComplete {
		return items
	}
	settled, err := hasRecoveryNotice(ctx, machineID, sessionID, owner, call)
	if err != nil || !settled {
		return items
	}
	out := slices.Clone(items)
	out[last].Kind = proto.KindNotice
	out[last].Text = transcript.InterruptedNotice
	return out
}

// MarkItem handles a single-item response by checking the latest turn page. The full-item route has no page owner and
// must not match a notice from an older exchange.
func MarkItem(ctx context.Context, machineID, sessionID string, item proto.Item, nodeCall NodeCall, call ManagerCall) proto.Item {
	if item.Role != "assistant" || !item.RuntimePlaceholder || !transcript.ReplyPlaceholder(item.Text) || nodeCall == nil {
		return item
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	if err := nodeCall(ctx, "session.items", map[string]any{
		"session_id": sessionID, "turns": 1, "lazy_images": true,
	}, &page); err != nil || len(page.Items) == 0 {
		return item
	}
	complete := page.HasMore != nil && !*page.HasMore
	marked := MarkSettled(ctx, machineID, sessionID, page.Items, complete, call)
	for i := range marked {
		if marked[i].ID == item.ID {
			return marked[i]
		}
	}
	return item
}

// RefreshPage reprojects a node page after a recovery feed event. It returns the raw session.items payload with the
// item list replaced, or false when the event belongs to an exchange that is no longer the latest one.
func RefreshPage(ctx context.Context, machineID, sessionID string, raw []byte, call ManagerCall) ([]byte, bool) {
	var payload map[string]json.RawMessage
	if json.Unmarshal(raw, &payload) != nil {
		return nil, false
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore *bool        `json:"has_more"`
	}
	if json.Unmarshal(raw, &page) != nil || len(page.Items) == 0 {
		return nil, false
	}
	complete := page.HasMore != nil && !*page.HasMore
	items := MarkSettled(ctx, machineID, sessionID, page.Items, complete, call)
	if len(items) == 0 {
		return nil, false
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, false
	}
	sessionIDJSON, err := json.Marshal(sessionID)
	if err != nil {
		return nil, false
	}
	payload["session_id"], payload["items"] = sessionIDJSON, encoded
	out, err := json.Marshal(payload)
	if err != nil {
		return nil, false
	}
	return out, true
}

func candidateIndex(items []proto.Item) int {
	last := -1
	for i := range items {
		it := items[i]
		if it.Role == "assistant" && (it.Kind == proto.KindText || it.Kind == proto.KindThinking) &&
			it.RuntimePlaceholder && transcript.ReplyPlaceholder(it.Text) {
			last = i
		}
	}
	return last
}

func firstOwnerItem(items []proto.Item) (proto.Item, bool) {
	for i := range items {
		it := items[i]
		if it.Role != "user" || it.ToolUseID != "" || it.Wake ||
			(it.Kind != proto.KindText && it.Kind != proto.KindImage) || it.ID == "" {
			continue
		}
		if it.Injected != nil || it.From != "" || it.Source != nil || it.Queued {
			continue
		}
		if in := prompts.ParseInjected(it.Text); in != nil {
			continue
		}
		return it, true
	}
	return proto.Item{}, false
}

func hasRecoveryNotice(ctx context.Context, machineID, sessionID string, owner proto.Item, call ManagerCall) (bool, error) {
	req := assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/assistant/conversations/" + url.PathEscape(sessionID) + "/feed",
		Query:  "tail=500",
		Header: map[string][]string{assistantwire.RoleHeader: {"full"}},
	}
	res, err := call(ctx, req)
	if err != nil || res.Status != http.StatusOK {
		return false, err
	}
	var page struct {
		Items []assistantwire.FeedItem `json:"items"`
	}
	if err := json.Unmarshal(res.Body, &page); err != nil {
		return false, err
	}
	noticeIDs := []string{replyNoticeID(machineID, sessionID, owner.ID)}
	if owner.ClientMsgID != "" {
		noticeIDs = append(noticeIDs, replyNoticeID(machineID, sessionID, "restart:"+owner.ClientMsgID))
	}
	for _, item := range page.Items {
		if item.Conversation != sessionID || item.Kind != assistantwire.FeedNotice {
			continue
		}
		if slices.Contains(noticeIDs, item.ID) || item.Ref == owner.ID {
			return true, nil
		}
	}
	return false, nil
}

// Caller adapts a hub bus caller to ManagerCall.
func Caller(caller buswire.Caller) ManagerCall {
	if caller == nil {
		return nil
	}
	return func(ctx context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		return buswire.Call(ctx, caller, assistantwire.HTTPMethod, req)
	}
}

func replyNoticeID(machineID, sessionID, ownerID string) string {
	sum := sha256.Sum256([]byte(machineID + "\x00" + sessionID + "\x00" + ownerID))
	return "assistant-reply-" + hex.EncodeToString(sum[:])
}
