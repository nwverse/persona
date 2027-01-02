package node

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex App chat whose rollout is gone (codex_appdb.go) keeps its history in <CODEX_HOME>/thread_history_<n>.sqlite:
// thread_turns, and thread_items holding the app-server's ThreadItems (v2: userMessage, agentMessage, commandExecution…).
// Its transcript is that history written back as rollout lines — session_meta, then per finished turn task_started, an
// item_completed per item, and task_complete (with its error when it failed) or turn_aborted — so the transcript reader,
// the clients and every check on a rollout read it as any other (#3305). The file is
// <state dir>/codex-app-history/<home hash>-<thread>.jsonl. It grows as a rollout does: new finished turns — and for
// paginated histories, completed items and eventual completion of a trailing inProgress turn — are appended in place
// (a turn that never finished but has turns after it is written as interrupted), so a reader goes on where it was.
// <file>.mark records what was written (including the open-turn prefix cursor); a file unlike its mark, or whose
// boundary or open-turn prefix changed in the database, is written again from the start (and removed when no turn is
// left finished for non-paginated chats). It is brought up to date when the transcript is read (file) and, while the chat
// is watched, about once a second (pumpWatch), never by the list; one writer at a time, across processes too
// (<file>.lock: the others wait for its write). The database is read while the App has it closed too (codexDBTarget).
// Without sqlite3 or the history database there is none, as before.

// codexAppHistoryWait bounds one read of the history database; a long chat's turns stream in well under it.
const codexAppHistoryWait = 30 * time.Second

// codexAppHistoryLockWait bounds the wait for another writer of a chat's transcript (a variable: tests shorten it).
var codexAppHistoryLockWait = codexAppHistoryWait

// codexAppHistoryRetrySoon shortens the retry after the history DB changed; tests adjust this root timing seam.
var codexAppHistoryRetrySoon = 10 * time.Second

// codexNumberedDBGlob is what history database selection globs with; tests count history/log Globs.
var codexNumberedDBGlob = filepath.Glob

// codexAppHistoryEnabled reports whether the node can store App history in its state directory.
func (n *Node) codexAppHistoryEnabled() bool {
	return n.dir != "" && n.sessionScope == nil
}

// codexAppHistoryDir is where the transcripts of App chats with no rollout are written ("" without a state directory, or
// in a scoped node, which reads transcripts only from its own directories).
func (n *Node) CodexAppHistoryDir() string {
	if !n.codexAppHistoryEnabled() {
		return ""
	}
	return filepath.Join(n.dir, "codex-app-history")
}

// codexAppHistoryWritable reports whether src can have an App history file on this node.
func (n *Node) codexAppHistoryWritable(src codexdaemon.Source) bool {
	return n.codexAppHistoryEnabled() && validID(src.Thread())
}

// codexAppHistoryFile is where the transcript of src, an App chat with no rollout, is written ("" when none can be).
func (n *Node) codexAppHistoryFile(src codexdaemon.Source) string {
	if !n.codexAppHistoryWritable(src) {
		return ""
	}
	return filepath.Join(n.CodexAppHistoryDir(), codexhome.CodexHomeTag(src.Home())+"-"+src.Thread()+".jsonl")
}

// withoutGoneRollout clears a source's rollout when the file is gone: the registry keeps a path once known (the App
// deletes a rollout after moving its history into the database), as listedCodexSource does for the list.
func withoutGoneRollout(src codexdaemon.Source, pass *sessionlist.Files) codexdaemon.Source {
	src = src.WithPath(codexhistory.KeepExistingRollout(src.Path(), func(path string) (string, error) {
		return resolveCodexRolloutPath(path, pass)
	}))
	return src
}

// codexAppHistoryPath returns the existing projection for a rolloutless App chat or a paginated continuation.
// Ordinary chats keep their rollout as the transcript. The list's shared existence check avoids extra work (#5970).
func (n *Node) codexAppHistoryPath(src codexdaemon.Source, pass *rolloutRound) string {
	if !n.codexAppHistoryWritable(src) {
		return ""
	}
	rolloutless := func() bool { // an App chat whose rollout is gone, as the App still lists it
		src := withoutGoneRollout(src, pass.files())
		if src.Path() != "" {
			return false
		}
		_, ok := codexAppThreadOfIn(src, pass)
		return ok
	}
	t, paginated := pass.paginatedThreadOf(src)
	if !paginated && !rolloutless() {
		return ""
	}
	p := n.codexAppHistoryFile(src)
	if _, err := pass.files().PathPresence(p); err != nil {
		return ""
	}
	if paginated && !codexdesktop.IsContinuationPath(t.RolloutPath) && !rolloutless() {
		if mark, _ := codexhistory.ReadMark(p); !codexdesktop.IsContinuationPath(mark.Lineage) {
			return ""
		}
	}
	return p
}

// codexAppHistoryChat: session id is an App chat with no rollout, whose transcript comes from the App's database.
func (n *Node) CodexAppHistoryChat(id string) (codexdaemon.Source, appdb.Thread, bool) {
	if t, ok := n.traexThread(id); ok {
		return codexdaemon.NewSource(n.traexHome(), id, ""), t, true
	}
	src, ok := n.codexPool.Source(id)
	if !ok || n.CodexBlocked(id) || n.ownedAssistantSource(id) { // as findTranscriptPath: no transcript of these here
		return codexdaemon.Source{}, appdb.Thread{}, false
	}
	t, paginated := codexPaginatedThreadOf(src)
	if paginated {
		if _, thread, err := n.codexPool.Owner(id); err == nil && thread.Path() != "" {
			t.RolloutPath = thread.Path()
		}
		if codexdesktop.IsContinuationPath(t.RolloutPath) {
			return src, t, true
		}
	}
	src = withoutGoneRollout(src, nil)
	if src.Path() != "" || codexhistory.RolloutPath(src.Home(), src.Thread()) != "" {
		return codexdaemon.Source{}, appdb.Thread{}, false // a rollout is there: it is the transcript
	}
	app, ok := codexAppThreadOfIn(src, nil)
	if !ok {
		return codexdaemon.Source{}, appdb.Thread{}, false
	}
	if paginated {
		return src, t, true
	}
	return src, app, true
}

// refreshCodexAppHistory updates the App's transcript after database changes. Only one writer may update the file at
// a time across processes. Use refreshCodexAppHistoryCtx to bound the read by a caller's own context.
func (n *Node) RefreshCodexAppHistory(id string) error {
	return n.RefreshCodexAppHistoryCtx(context.Background(), id)
}
func (p handoffCatalog) RefreshHistory(id string) error {
	return p.n.RefreshCodexAppHistoryCtx(context.Background(), id)
}

func pruneCodexAppHistory(dir, tag string, live map[string]appdb.Thread) {
	codexdesktop.PruneHistory(dir, tag, func(thread string) bool {
		_, ok := live[thread]
		return live == nil || ok
	})
}

// writeCodexAppHistory adapts codexhistory.Write with the node's sqlite/zstd/projection deps.
func writeCodexAppHistory(ctx context.Context, db string, t appdb.Thread, path string, mark codexhistory.Mark, grow bool) (codexhistory.WriteResult, error) {
	return codexhistory.Write(ctx, db, codexhistory.Thread{
		ID: t.ID, Paginated: t.Paginated, RolloutPath: t.RolloutPath,
		Cwd: t.Cwd, Source: t.Source, UpdatedAtMs: t.UpdatedAtMs, IncludeRunning: t.IncludeRunning,
	}, path, mark, grow, codexhistory.WriteDeps{
		ResolveProgram: codexhistory.SQLiteProgram,
		OpenRollout:    transcript.OpenRollout,
		ProjectItem:    transcript.ProjectCodexAppItem,
	})
}

func (n *Node) PollCodexHistoryReply(w *stream.Watch[watchCLI], historyReady bool) {
	if w.Context().Err() != nil || n.codexHistoryHasLiveSource(w.ID()) {
		w.Local().historyReply = codexdesktop.HistoryReply{}
		return
	}
	src, thread, ok := n.CodexAppHistoryChat(w.ID())
	if !ok || thread.IncludeRunning || !n.codexAppHistoryWritable(src) {
		return
	}
	leaf := ""
	if running, _ := n.codexPool.DesktopProcessRunning(src.Home()); running {
		leaf = codexHistoryPreviewThread(src, thread)
	}
	reply, changed := w.Local().historyReply.Poll(w.Context(), codexhistory.HistoryDBPath(src.Home(), codexNumberedDBGlob), leaf, time.Now(), historyReady, querySQLite)
	if !changed {
		return
	}

	n.deltaOrder.Lock()
	defer n.deltaOrder.Unlock()
	// The app-server may have taken over while SQLite was reading. Give it the live-text channel.
	if w.Context().Err() != nil || n.codexHistoryHasLiveSource(w.ID()) {
		w.Local().historyReply = codexdesktop.HistoryReply{}
		return
	}
	n.notifyDelta(w.ID(), reply)
}

func (n *Node) codexHistoryHasLiveSource(id string) bool {
	_, thread, err := n.codexPool.Owner(id)
	return thread.Joined() || err != nil && !errors.Is(err, codexdaemon.ErrNoOwner)
}
