package node

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// One transient snapshot per watch. The rollout reader and SQLite stamp are used
// by the single in-flight poll. Nothing is written into paged conversation history.
type toolWatch struct {
	reading atomic.Bool
	reader  codexlivetools.Reader
	dbKey   string
	dbState storedToolState
	retry   codexdaemon.RetryReader
	last    proto.LiveToolState
	sent    bool
}

func (n *Node) PumpTools(w *stream.Watch[watchCLI]) {
	path := ""
	if w.File() != nil {
		path = w.File().Where()
	}
	rollout := strings.HasPrefix(filepath.Base(path), "rollout-") && filepath.Ext(path) == ".jsonl"
	if (!rollout && !w.Database()) || !w.Local().tools.reading.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer w.Local().tools.reading.Store(false)
		var state proto.LiveToolState
		var err error
		var position codexdaemon.ActivityPosition
		var home string
		if !rollout && n.sessionScope == nil {
			// History may come from the database while the active segment is still
			// writing live call/output records. Prefer that segment when it exists.
			if src, ok := n.codexPool.Source(w.ID()); ok && src.Path() != "" && fileExists(src.Path()) && !n.CodexBlocked(w.ID()) && !n.ownedAssistantSource(w.ID()) {
				path, rollout = src.Path(), true
			}
		}
		if rollout && n.scopedTranscriptAllows(path) {
			w.Local().tools.dbKey = ""
			state, err = w.Local().tools.reader.Read(path)
			if n.sessionScope == nil {
				if src, ok := n.codexPool.Source(w.ID()); ok {
					home = src.Home()
					position = codexdaemon.ActivityPosition{Thread: src.Thread(), Turn: w.Local().tools.reader.Turn(), After: w.Local().tools.reader.LastModelActivity()}
				}
			}
		} else if n.sessionScope == nil {
			if src, t, ok := n.CodexAppHistoryChat(w.ID()); ok {
				db := codexhistory.HistoryDBPath(src.Home(), codexNumberedDBGlob)
				if db != "" {
					key := db + "|" + t.ID + "|" + t.RolloutPath + "|" + fileStamp(db) + fileStamp(db+"-wal")
					if key != w.Local().tools.dbKey {
						w.Local().tools.dbState, err = storedLiveTools(w.Context(), db, t)
						if err == nil {
							w.Local().tools.dbKey = key
						}
					}
					state = w.Local().tools.dbState.LiveToolState
					position = w.Local().tools.dbState.position
					home = src.Home()
				}
			}
		}
		if err != nil || w.Context().Err() != nil {
			return
		}
		w.Local().tools.retry.Apply(w.Context(), codexdaemon.RetryPorts{
			NumberedDB: func(home, prefix string) string {
				return codexhistory.NumberedDB(home, prefix, codexNumberedDBGlob)
			},
			FileStamp: fileStamp,
			Query:     querySQLite,
			ValidID:   validID,
		}, home, position, time.Now(), &state)
		// An old read must not clear a replacement watch's snapshot.
		mu := n.output().Lock(w.ID())
		mu.Lock()
		defer mu.Unlock()
		n.mu.Lock()
		active := n.watchBook.ActiveMatchesOrWaiting(w.ID(), w)
		n.mu.Unlock()
		if !active || w.Context().Err() != nil || (w.Local().tools.sent && (w.Local().tools.last.Compacting == state.Compacting && w.Local().tools.last.Active == state.Active && w.Local().tools.last.Thinking == state.Thinking && w.Local().tools.last.Summary == state.Summary && w.Local().tools.last.RetryAttempt == state.RetryAttempt && w.Local().tools.last.RetryMax == state.RetryMax && slices.Equal(w.Local().tools.last.Tools, state.Tools))) {
			return
		}
		if state.Tools == nil {
			state.Tools = []proto.LiveTool{}
		}
		if n.peer != nil {
			if err := n.peer.Notify("session.live_tools", struct {
				SessionID string `json:"session_id"`
				proto.LiveToolState
			}{w.ID(), state}); err != nil {
				w.Local().tools.dbKey = ""
				return
			}
		}
		w.Local().tools.sent = true
		w.Local().tools.last = state
		w.Local().tools.last.Tools = slices.Clone(state.Tools)
	}()
}

// Read only tool identity from the most recent turn in the active SQLite lineage.
// Earlier abandoned turns can remain marked inProgress after the App restarts.
type storedToolState struct {
	proto.LiveToolState
	position codexdaemon.ActivityPosition
}

func storedLiveTools(ctx context.Context, db string, thread appdb.Thread) (storedToolState, error) {
	var state storedToolState
	if !validID(thread.ID) {
		return state, nil
	}
	cte, err := codexhistory.TurnsSQL(filepath.Dir(db), codexhistory.Thread{
		ID: thread.ID, Paginated: thread.Paginated, RolloutPath: thread.RolloutPath,
	}, transcript.OpenRollout)
	if err != nil {
		return state, err
	}
	// LEFT JOIN leaves a row even between tools. A currently open turn alone
	// does not identify reasoning; only an explicitly in-progress reasoning item does.
	const sql = `, latest AS (SELECT thread_id,turn_id,status FROM history ORDER BY history_ordinal DESC LIMIT 1)
	SELECT t.thread_id AS thread, t.turn_id AS turn, (SELECT max(a.created_at_ms) FROM thread_items a
	WHERE a.thread_id=t.thread_id AND a.turn_id=t.turn_id AND a.item_type IN ('reasoning','agentMessage')) AS activity_ms,
	json_extract(i.item_json,'$.id') AS id, i.item_type AS kind,
	CASE i.item_type WHEN 'commandExecution' THEN 'Bash' WHEN 'fileChange' THEN 'Edit'
	WHEN 'webSearch' THEN 'WebSearch' WHEN 'imageGeneration' THEN 'image_generation'
	WHEN 'mcpToolCall' THEN 'mcp__' || COALESCE(json_extract(i.item_json,'$.server'),'') || '__' || COALESCE(json_extract(i.item_json,'$.tool'),'')
	ELSE json_extract(i.item_json,'$.tool') END AS name
	FROM latest t LEFT JOIN thread_items i ON i.thread_id=t.thread_id AND i.turn_id=t.turn_id
	AND json_valid(i.item_json) AND json_extract(i.item_json,'$.status')='inProgress'
	AND i.item_type IN ('commandExecution','fileChange','reasoning','contextCompaction','webSearch','imageGeneration','mcpToolCall','dynamicToolCall')
	WHERE t.status='inProgress' ORDER BY i.rollout_ordinal LIMIT 128`
	var rows []struct {
		ID, Kind, Name, Thread, Turn string
		ActivityMS                   int64 `json:"activity_ms"`
	}
	if err := querySQLite(ctx, db, cte+sql, &rows); err != nil {
		return state, err
	}
	state.Active = len(rows) > 0
	if state.Active {
		row := rows[0]
		state.position = codexdaemon.ActivityPosition{Thread: row.Thread, Turn: row.Turn, After: time.UnixMilli(row.ActivityMS)}
	}
	for _, r := range rows {
		if r.Kind == "contextCompaction" {
			state.Compacting = true
		} else if r.Kind == "reasoning" {
			state.Thinking = true
		} else if r.ID != "" && r.Name != "" {
			state.Tools = append(state.Tools, proto.LiveTool{ID: r.ID, Name: r.Name})
		}
	}
	return state, nil
}
