package node

// What a stopped omp session (an omp disk row, omp_history.go) answers: its read-only disk transcript (agentexec/light/transcript.go),
// and a message that resumes it in herdr (ompresume.go).

import (
	"context"
	"encoding/json"
	"fmt"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ompStoppedRefusal is a call a stopped session has nothing to answer with (no terminal, nothing running). The text
// is the node's own words (the refusal's detail); clients get rpc-errors.omp_stopped in their language (apierr).
const ompStoppedRefusal = "这个 omp 会话已停止，没有这个操作：发一条消息会在电脑上接着它运行。"

// ompOfflineMethods are the calls ompOfflineCalls answers. Only these look a session up among the stopped ones, so
// the other calls never wait on a scan of omp's session files.
var ompOfflineMethods = map[string]bool{
	"session.items": true, "session.item": true, "session.image": true, "session.visualization": true,
	"session.watch": true, "session.unwatch": true, "session.send": true,
	"session.interrupt": true, "session.modes": true, "session.queue.edit": true, "session.queue.send_now": true,
	"session.rename": true, "session.close": true,
}

// ompDiskReadMethods are the read-only calls that may resolve a session outside the recent 7-day / 80-row scan via
// the uncapped sessions.history catalog. Control and send calls keep the recent lookup and its live-pane
// guards, because resuming drives a real terminal.
var ompDiskReadMethods = map[string]bool{
	"session.items": true, "session.item": true, "session.image": true, "session.visualization": true,
	"session.watch": true, "session.unwatch": true,
}

// ompStopped: a call ompOfflineCalls answers, about a stopped omp session (omp_history.go).
func (n *Node) ompStopped(method, id string) bool {
	if !ompOfflineMethods[method] {
		return false
	}
	if _, ok := n.ompSession(id); ok {
		return true
	}
	if ompDiskReadMethods[method] {
		if s, ok := n.ompDiskAny(id); ok && !n.ompDiskWrittenByLivePane(s) {
			return true
		}
	}
	return false
}

// ompOfflineCalls answers the calls only a reader of the conversation could, for a stopped session: its disk
// transcript for pages and single items, and a send that resumes it in herdr. Terminal calls are not this branch's:
// a stopped session has no terminal.
func (n *Node) ompOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error, bool) {
	switch method {
	case "session.items":
		res, err := n.ompDiskItemsPage(id, params)
		return res, err, true
	case "session.item":
		var q struct {
			ItemID string `json:"item_id"`
			ID     string `json:"id"`
		}
		_ = json.Unmarshal(params, &q)
		itemID := q.ItemID
		if itemID == "" {
			itemID = q.ID
		}
		it, err := n.ompDiskItem(id, itemID)
		return it, err, true
	case "session.image", "session.visualization":
		return nil, fmt.Errorf("no item"), true
	case "session.watch", "session.unwatch":
		return runtimeextras.OKResult(nil), nil, true
	case "session.send": // resumed in herdr, then the message goes there (ompresume.go)
		// One resume at a time: a second send (a quick double tap, two phones) waits for the first and goes to the omp
		// it started, rather than opening a second tab with another omp on the same session file.
		release := n.execution().Recovery().Take(id)
		defer release()
		if r, owner, ok := n.runtimes.RowOf(id); ok && owner != nil && r.Status != proto.StatusOffline {
			res, err, _ := n.runtimeHandle(ctx, owner, "session.send", params)
			return res, err, true
		}
		res, err := n.resumeOmp(ctx, id, params)
		return res, err, true
	case "session.interrupt", "session.modes", "session.queue.edit", "session.queue.send_now", "session.rename", "session.close":
		// A stopped session has no terminal and nothing to rename or stop; a send resumes it.
		return nil, sessionexec.Refusal("omp_stopped", ompStoppedRefusal, nil), true
	}
	return nil, nil, false
}

// ompDiskItemsPage pages a stopped session's cached disk transcript (the JSONL mapping and page contract live in
// agentexec/light). The lookup accepts the uncapped catalog, so old sessions still answer session.items.
func (n *Node) ompDiskItemsPage(id string, raw json.RawMessage) (map[string]any, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, lines, err := n.ompLocal.ReadTranscript(s.Path)
	if err != nil {
		return nil, err
	}
	return light.DiskItemsPage(items, lines, "omp-disk:"+id, raw), nil
}

// ompDiskItem returns one positional item ("<line>#<index>") whole.
func (n *Node) ompDiskItem(id, itemID string) (proto.Item, error) {
	s, ok := n.ompDiskAny(id)
	if !ok {
		return proto.Item{}, &rpc.Error{Code: codeNotFound, Message: "omp session not found"}
	}
	items, _, err := n.ompLocal.ReadTranscript(s.Path)
	if err != nil {
		return proto.Item{}, err
	}
	for _, it := range items {
		if it.ID == itemID {
			return it, nil
		}
	}
	return proto.Item{}, fmt.Errorf("no item %s", itemID)
}
