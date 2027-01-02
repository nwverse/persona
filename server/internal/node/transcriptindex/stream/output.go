package stream

import (
	"context"
	"log"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife/agentusage"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// LiveOutput supplies the CLI's view of newly pushed items.
type LiveOutput[W comparable] interface {
	InspectItems(string, []proto.Item, *transcript.File)
	SentItems(W, string)
	LiveRecheck(string)
}

type Output[W comparable] struct {
	files     Files[W]
	peer      *rpc.Peer
	execution *sessionexec.Directory
	logical   *sessionexec.Binding[context.Context]
	botmux    scan.Botmux
	messages  Messages
	live      LiveOutput[W]
	logger    *log.Logger
}

func (f Files[W]) Output(peer *rpc.Peer, exec *sessionexec.Directory, binding *sessionexec.Binding[context.Context], botmux scan.Botmux, messages Messages, live LiveOutput[W], logger *log.Logger) Output[W] {
	return Output[W]{f, peer, exec, binding, botmux, messages, live, logger}
}

// CatchUp pushes every item after since in 500-item pages (one page used to be all: after 500 the rest was lost) and
// returns the last seq sent. Images are placeholders (apps fetch them via …/items/{iid}/image): inline data once made a
// screenshot catch-up several megabytes that a slow link carried ahead of its heartbeat (#13677). A fence error stops
// at once and is returned: paging a replaced generation's backlog only holds the shared output order.
func (n Output[W]) CatchUp(id string, f *transcript.File, since int) (int, error) {
	for {
		items, more, span := f.After(since, 500)
		if err := n.Push(id, items, span); err != nil {
			return since, err
		}
		since = span.To
		if !more {
			return since, nil
		}
	}
}

func (n Output[W]) Push(id string, items []proto.Item, span transcript.Span) error {
	if n.peer == nil {
		return nil
	}
	// Fail-closed generation fence before any wire write: a late batch from a
	// replaced connection is dropped and never advances the cursor.
	if err := n.Fence(id); err != nil {
		return err
	}
	n.files.mu.Lock()
	f := n.files.localTranscripts.Files().Get(id)
	w := n.files.watchBook.ActiveValue(id)
	n.files.mu.Unlock()
	items = n.botmux.Cached(id, f, items)
	agentusage.AgentUsage(f, items) // finished subagents' results carry what they used (agent_usage.go)
	items = n.messages.Tag(id, f, items)
	n.live.InspectItems(id, items, f)
	// On the bulk lane with credit: a push of a page with images otherwise went to the transport at once, and the
	// pong behind it waited for all of it (rpc.Peer.NotifyBulk). Never called from the hub connection's read loop.
	for _, part := range sessionexec.PushParts(sessionexec.PushImages(items), span) {
		wire := map[string]any{"session_id": id, "items": nodekit.NonNilItems(part.Items())}
		part.Span().WritePosition(wire, true)
		_ = n.peer.NotifyBulk(context.Background(), "session.items", wire)
	}
	n.Commit(id, span.To)
	n.live.SentItems(w, id) // the words these items brought replace their live copy, right after them (livereply.go)
	return nil
}

// Lock is the sessionexec output order labelled with this Node's generation; never call while holding n.files.mu.
func (n Output[W]) Lock(id string) *sessionexec.Lock {
	return n.execution.Output().LockFor(id, n.logical.Generation())
}

// Fence rejects a push whose connection generation a newer
// connection has replaced. A Node driven directly without Serve (no logical
// binding) is not generation-fenced, as before.
func (n Output[W]) Fence(id string) error {
	b := n.logical
	if b == nil {
		return nil
	}
	if b.Current() {
		return nil
	}
	if n.logger != nil {
		n.logger.Printf("session output push fenced: session=%s generation=%d current=%d",
			id[:min(len(id), 8)], b.Generation(), n.execution.Generation())
	}
	return sessionexec.ErrStaleGeneration
}

// Commit records the batch's end sequence in the resident item
// cursor. A bound generation commits only while current; a direct drive with
// no binding advances the cursor without a fence.
func (n Output[W]) Commit(id string, to int) {
	if to <= 0 {
		return
	}
	if b := n.logical; b != nil {
		_ = n.execution.Output().CommitItems(id, uint64(to), b)
		return
	}
	n.execution.Output().Items(id).Advance(uint64(to))
}

// Refresh parses new transcript lines and pushes them to the hub when the session is watched — also when the new
// lines hold no items (titles, modes): the batch still tells clients they have everything up to its to_seq, so the
// next one does not look like it skipped something.
func (n Output[W]) Refresh(id string, f *transcript.File) error {
	return n.RefreshRead(id, f.RefreshSpan)
}

func (n Output[W]) RefreshExport(id string, f *transcript.File) error {
	return n.RefreshRead(id, f.RefreshExportSpan)
}

// RefreshForPage is Refresh for a read of the session's items, which does not wait for the session's pushes: while a
// watch's catch-up holds the push lock (it goes out after the watch's answer), a page read waited for all of it, on a
// slow link longer than the hub waits for the read (#13677). Then the page is read as the file is: the lines the catch-up
// read are being pushed, and what came after them is the pump's on its next tick.
func (n Output[W]) RefreshForPage(id string, f *transcript.File) error {
	mu := n.Lock(id)
	if !mu.TryLock() {
		if mu.SameOwner() && f.LastSeq() > 0 { // same generation already read a page; else wait for the stale holder
			return nil
		}
		mu.Lock() // never read: the page needs the read
	}
	defer mu.Unlock()
	return n.RefreshLocked(id, f.RefreshSpan)
}

func (n Output[W]) RefreshRead(id string, read func() ([]proto.Item, transcript.Span, error)) error {
	mu := n.Lock(id)
	mu.Lock()
	defer mu.Unlock()
	return n.RefreshLocked(id, read)
}

// RefreshLocked is RefreshRead with the session's push lock held.
func (n Output[W]) RefreshLocked(id string, read func() ([]proto.Item, transcript.Span, error)) error {
	fresh, span, err := read()
	if err != nil || span.To == span.From {
		return err
	}
	n.files.mu.Lock()
	_, watched := n.files.watchBook.Active(id)
	n.files.mu.Unlock()
	if watched {
		return n.Push(id, fresh, span)
	}
	return nil
}
