package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Chats lists the disk conversations when the manager enabled this source.
func (c *Local) chats(home string) []Chat {
	if !c.historyOn.Load() {
		return nil
	}
	return c.history.Chats(home)
}

// Snapshot reads one stored conversation. botmux is the wrapper conversation id when this session is one.
func (c *Local) Snapshot(home, id, botmux string) (*Snapshot, error) {
	return c.history.StoredSnapshot(home, id, c.historyOn.Load(), botmux)
}

// InfoLookup answers session.info for a stored conversation.
func (c *Local) InfoLookup(home, id string) (any, error) {
	return c.history.InfoLookup(home, id, c.historyOn.Load())
}

// OfflineRows lists stopped Cursor rows not already owned by a live runtime or pane.
func (c *Local) OfflineRows(home string, seen map[string]bool) []proto.Session {
	return OfflineRows(c.chats(home), seen, time.Now())
}

// Handles reports whether the history store has this conversation, independently of the on switch or method prefix.
func (c *Local) Handles(home, id string) bool { return c.history.Handles(home, id) }

// Stored reports whether this method may be answered from a disk conversation. A live pane or runtime owns its id.
func (c *Local) Stored(home, method, id string, live func() bool) bool {
	if !strings.HasPrefix(method, "session.") || method == "session.start" || !c.historyOn.Load() || live() {
		return false
	}
	return c.history.Handles(home, id)
}

// HistoryChats selects Cursor conversations for sessions.history and applies the shared folder and runtime
// exclusions. inWindow, scope and blocked are the node's existing shared window and folder policy results.
func (c *Local) HistoryChats(home string, inWindow func(time.Time) bool, ownedOnly bool, runtimeIDs map[string]bool,
	keep map[string]bool, scope func(cwd string) bool, blocked func(id, cwd string, keep map[string]bool) bool) []Chat {
	if ownedOnly {
		return nil
	}
	linked := c.panes.LinkedIDs()
	var out []Chat
	for _, ch := range c.chats(home) {
		if runtimeIDs[ch.ID] || linked[ch.ID] || !inWindow(ch.Modified) || !scope(ch.Cwd) || blocked(ch.ID, ch.Cwd, keep) {
			continue
		}
		out = append(out, ch)
	}
	return out
}

// Watch follows one stored or pane transcript until unwatch, the connection ends, or a stored snapshot disappears.
// publish receives only a delta Cursor has already compared; the node turns it into the protocol notification.
func (c *Local) watch(parent context.Context, id string, snap func() (*Snapshot, error), stored bool,
	publish func(id string, items []proto.Item, fromSeq, toSeq int, history string, reset bool)) {
	c.watchMu.Lock()
	if c.watches == nil {
		c.watches = map[string]*localWatch{}
	}
	if w, ok := c.watches[id]; ok {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	handle := &localWatch{cancel: cancel, stored: stored}
	c.watches[id] = handle
	c.watchMu.Unlock()
	before, _ := snap()
	every := WatchInterval()
	go func() {
		defer func() {
			c.watchMu.Lock()
			if c.watches[id] == handle {
				delete(c.watches, id)
			}
			c.watchMu.Unlock()
			cancel()
		}()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			now, err := snap()
			if err != nil {
				var rpcErr *rpc.Error
				if errors.As(err, &rpcErr) && rpcErr.Code == codeNotFound && stored {
					return
				}
				continue
			}
			if now != before {
				items, fromSeq, toSeq, history, reset, changed := SnapshotDelta(before, now)
				if changed {
					publish(id, items, fromSeq, toSeq, history, reset)
				}
			}
			before = now
		}
	}()
}

// Unwatch stops and removes one transcript watch.
func (c *Local) unwatch(id string) {
	c.watchMu.Lock()
	if w, ok := c.watches[id]; ok {
		w.cancel()
		delete(c.watches, id)
	}
	c.watchMu.Unlock()
}

type readOK struct {
	OK bool `json:"ok"`
}

// userInputs indexes the shared input page using the node's runtime-read coalescing and echo decoration.
type userInputs func(ctx context.Context, id string, before int, metaOnly, highlights, includeEvents bool,
	pending, starred []string, read func(any) (json.RawMessage, error)) (proto.UserInputIndex, error)

// navigate serves the shared InputPreviews/ItemsWindow paging and echo decoration.
type navigate func(ctx context.Context, method string, params json.RawMessage, read func(any) (json.RawMessage, error)) (any, error)

// ReadCalls serves the read-only session methods a stored or pane transcript owns. handled is false for a method
// outside this reader; the caller then returns its usual unsupported/runtime fallback.
func (c *Local) ReadCalls(ctx context.Context, method, id string, params json.RawMessage,
	snap func() (*Snapshot, error), info func() (any, error), stored bool,
	userInputs userInputs, navigate navigate,
	publish func(id string, items []proto.Item, fromSeq, toSeq int, history string, reset bool)) (any, error, bool) {
	read := func(q any) (json.RawMessage, error) { return ReadItems(snap, q) }
	var p ItemsParams
	_ = json.Unmarshal(params, &p)
	switch method {
	case "session.items":
		if p.UserInputs {
			res, err := userInputs(ctx, id, p.BeforeSeq, p.MetaOnly, p.Highlights, p.Highlights && p.IncludeEvents, p.PendingToolUseIDs, p.StarredItemIDs, read)
			return res, err, true
		}
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		return ItemsOf(s, params), nil, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := navigate(ctx, method, params, read)
		return res, err, true
	case "session.item":
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		if it, ok := s.ItemByID(textfmt.FirstNonEmpty(p.ItemID, p.ID)); ok {
			return it, nil, true
		}
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.info":
		res, err := info()
		return res, err, true
	case "session.watch":
		c.watch(rpc.ConnContext(ctx), id, snap, stored, publish)
		return readOK{OK: true}, nil, true
	case "session.unwatch":
		c.unwatch(id)
		return readOK{OK: true}, nil, true
	case "session.seen":
		return readOK{OK: true}, nil, true
	}
	return nil, nil, false
}
