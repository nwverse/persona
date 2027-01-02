package agy

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// Local is the per-node private agy state: pane list markers, stop marks,
// shown conversations, titles, roots, compaction cursors, watch baselines,
// parent-subagent detection, transcript revisions and snapshots, metadata
// entries/folds, screen errors and the striped read locks. It owns its lock;
// the node root reads and writes through value-returning methods and never
// reaches into the maps. No method calls out of the package while it holds
// this lock.
type Local struct {
	mu sync.Mutex

	stopped     map[string]StopMark
	shown       map[string]panebind.ShownPane
	compactions map[string]*CompactionCursor
	titles      map[string]*panebind.AgyTitleBook

	watchHashes   *localCache[string, WatchBaseline]
	parentSubs    *localCache[string, ParentSubagents]
	revisions     *localCache[string, agytranscript.AgyRevision]
	snapshots     *localCache[string, *paneSnapshot]
	snapshotBytes int64
	metas         *localCache[string, *metaEntry]
	metaFolds     *agytranscript.MetaFoldCache
	screenErrs    ScreenErrorBook
	reads         readLock
}

// NoteStop records a user-stop mark for conversation.
func (l *Local) NoteStop(conversation, row string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	NoteStopMark(&l.stopped, conversation, row, now)
}

// ClearStop forgets a stop mark recorded at or before at.
func (l *Local) ClearStop(id string, at time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return ClearStopMark(l.stopped, id, at)
}

// ApplyStops lists stopped conversations on list and forgets ones that run again.
func (l *Local) ApplyStops(list []proto.Session, live map[string]string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ApplyStopMarks(l.stopped, list, live, now)
}

// RememberShown updates the pane-to-conversation memory and returns the rows
// remembered but absent from this pass. A row in cleared keeps what it was
// remembered with: its conversation was left behind in its pane.
func (l *Local) RememberShown(panes map[string]string, cleared map[string]bool, now time.Time) map[string][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var earlier map[string][]string
	l.shown, earlier = panebind.RememberPanes(l.shown, panes, cleared, now, panebind.DefaultShownLimit)
	return earlier
}

// Shown returns the conversation last shown for id.
func (l *Local) Shown(id string) (panebind.ShownPane, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.shown[id]
	return v, ok
}

// MarkShown records the conversation a pane is showing after a taken settle.
func (l *Local) MarkShown(id, conversation string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.shown == nil {
		l.shown = map[string]panebind.ShownPane{}
	}
	l.shown[id] = panebind.NewShownPane(conversation, now)
}

// DeleteShown forgets a pane's shown conversation.
func (l *Local) DeleteShown(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.shown, id)
}

// ObserveCompaction initializes or advances the compaction cursor for id and
// reports whether an unanticipated native compaction requires recovery.
func (l *Local) ObserveCompaction(id string, startedNew, readable bool, checkpoints []agytranscript.AgyCheckpoint, lastInput string) (*CompactionCursor, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cursor := l.compactions[id]
	known := cursor != nil
	if !known && (readable || startedNew) {
		cursor = NewCompactionCursor(len(checkpoints))
		if l.compactions == nil {
			l.compactions = map[string]*CompactionCursor{}
		}
		l.compactions[id] = cursor
	}
	if !readable {
		return cursor, false
	}
	return cursor, cursor.Observe(checkpoints, lastInput, known)
}

// TitleBook returns the cached native-title book for a metadata path.
func (l *Local) TitleBook(path string) *panebind.AgyTitleBook {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.titles[path]
}

// PutTitleBook caches a parsed native-title book.
func (l *Local) PutTitleBook(path string, book *panebind.AgyTitleBook) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.titles == nil {
		l.titles = map[string]*panebind.AgyTitleBook{}
	}
	l.titles[path] = book
}
