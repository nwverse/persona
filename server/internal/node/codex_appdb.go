package node

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

// The Codex App keeps its threads in <CODEX_HOME>/state_<n>.sqlite (table threads). The
// selection, schema fallback, row decoding and archived-id rules live in appdb; this file
// binds the per-home caches to the node's sqlite3 program, App sidebar snapshot and
// registry registration.

// codexAppDBGlob is what codexAppDBPath globs with (a test counts the globs).
var codexAppDBGlob = filepath.Glob

func codexAppDBPath(home string) string {
	return appdb.StateDBPath(home, codexAppDBGlob)
}

// codexAppThreads: the database's unarchived rows of the chats the Codex App's sidebar lists, by thread id; nil without
// the App's state or its database. The list is rebuilt every second and asks for each row: within appdb.Refresh the
// last answer is given without touching a file. A read that fails keeps the last rows read.
func codexAppThreads(home string) map[string]appdb.Thread {
	rows, _ := codexAppThreadsWithCursor(home, false)
	return rows
}

func codexAppThreadsWithCursor(home string, pending bool) (map[string]appdb.Thread, appdb.Cursor) {
	before := appdb.StateRows.Begin(home, time.Now(), false, false)
	if before.Fresh() {
		return before.Rows(), before.Cursor()
	}

	app := codexdesktop.LoadSidebar(home, codexDesktopProjectSnapshot)
	db := ""
	if app != nil || pending { // a cold archive check needs no sidebar (#50470)
		db = codexAppDBPath(home)
	}
	stamp, files := "", ""
	if db != "" {
		files = fileStamp(db) + fileStamp(db+"-wal")
		stamp = files + "archive-only"
		if app != nil {
			stamp = files + "sidebar:" + strings.Join(app.Threads(), ",")
		}
	}
	if stamp == before.Stamp() {
		return before.Rows(), before.Cursor()
	}
	var rows map[string]appdb.Thread
	var archived map[string]bool
	var questions *codexdesktop.QuestionArchives
	if db != "" && app != nil {
		var err error
		if rows, err = readCodexAppThreads(context.Background(), db, app.Threads()); err != nil {
			return before.Rows(), before.Cursor()
		}
	}
	if db != "" {
		archived, questions = codexdesktop.ReadArchives(context.Background(), home, db, files, querySQLite)
	}
	realHome := realPath(home)
	cursor, _ := appdb.StateRows.FinishIfCurrent(home, before.Cursor(), stamp, realHome, archived, rows, questions)
	return rows, cursor
}

func readCodexArchivedIDs(ctx context.Context, db string) map[string]bool {
	return codexdesktop.ReadArchivedIDs(ctx, db, querySQLite)
}

// cachedCodexArchivedInDBMaps returns the immutable cached archived-id sets for home across both SQLite caches.
func cachedCodexArchivedInDBMaps(home string) [2]map[string]bool {
	if home == "" {
		return [2]map[string]bool{}
	}
	real := sync.OnceValue(func() string { return realPath(home) })
	return [2]map[string]bool{
		appdb.StateRows.CachedArchived(home, real),
		appdb.PagedRows.CachedArchived(home, real),
	}
}

// cachedCodexArchivedInDB reports whether the cached state_*.sqlite snapshot for home marks thread archived.
func cachedCodexArchivedInDB(home, thread string) bool {
	if home == "" || thread == "" {
		return false
	}
	maps := cachedCodexArchivedInDBMaps(home)
	return maps[0][thread] || maps[1][thread]
}

func fileStamp(path string) string { return codexdesktop.FileStamp(path) }

// readCodexAppThreads reads the unarchived rows of ids (validID only: they are put in the query as they are), plus
// the migrated App's sidebar chats and their subagents, which have no legacy sidebar key (#6388). Exec runs are not
// sidebar chats; subagent rows must stay available so their origin and guardian filters still work once the rollout
// is gone (#8191). Shared app-server chats can carry the paired persona/vscode stamp (#10438).
func readCodexAppThreads(ctx context.Context, db string, ids []string) (map[string]appdb.Thread, error) {
	rows, err := codexdesktop.ReadDiscoverableAppThreads(ctx, db, ids, codexhistory.SQLiteProgram)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]appdb.Thread, len(rows))
	for id, r := range rows {
		row := appdb.Thread{
			ID:             r.ID(),
			RolloutPath:    r.RolloutPath(),
			Title:          r.Title(),
			Cwd:            r.Cwd(),
			Source:         r.Source(),
			Originator:     r.Originator(),
			UpdatedAtMs:    r.UpdatedAtMs(),
			AttachedParent: r.AttachedParent(),
			ThreadSource:   r.ThreadSource(),
			Model:          r.Model(),
			Effort:         r.Effort(),
			IncludeRunning: r.Running(),
		}
		row.MarkDiscoverable()
		byID[id] = row
	}
	return byID, nil
}

func readCodexThreads(ctx context.Context, db, where string) (map[string]appdb.Thread, error) {
	rows, err := appdb.ReadThreads(ctx, db, where, codexhistory.SQLiteProgram)
	if err != nil {
		return nil, err
	}
	byID := map[string]appdb.Thread{}
	for id, r := range rows {
		r.IncludeRunning = r.Originator == "codex-tui" || strings.TrimSpace(r.Source) == "cli"
		byID[id] = r
	}
	return byID, nil
}

func (n *Node) linkCodexSidesIn(list []proto.Session, pass *rolloutRound) {
	if n.codexPool == nil || len(list) == 0 {
		return
	}
	cfg := n.codexPool.Inventory()
	deadline := time.Now().Add(n.CodexHomeListBudget())
	var parents map[string]string
	for _, home := range cfg.Homes {
		if pass.reads().HomeUnavailable(home) {
			continue
		}
		ok, absent, failure := n.codexListHomeStatus(home, deadline, pass)
		if !ok {
			pass.reads().MarkHomeUnavailable(home, failure)
			continue
		}
		if absent {
			continue
		}
		for id, row := range appdb.StateRows.Snapshot(home) {
			if !validID(row.AttachedParent) || row.AttachedParent == id {
				continue
			}
			if parents == nil {
				parents = make(map[string]string)
			}
			parents[codexhome.SourceID(home, id, cfg.LegacyHome)] = codexhome.SourceID(home, row.AttachedParent, cfg.LegacyHome)
		}
	}
	desktop.LinkSideSessions(list, parents)
	n.codexPool.PendingRows(list)
}

// querySQLite runs q against a SQLite database with the system sqlite3 and decodes the json rows into into
// (read-only, as readCodexThreads; a WAL database nobody has open is read as it is on disk, codexDBTarget): the Codex
// App's state database, opencode's (usage_opencode.go).
func querySQLite(ctx context.Context, db, q string, into any) error {
	return readSQLiteJSON(ctx, db, nil, into, q)
}

// Queries containing terminal titles can use stdin to keep user text out of the process list.
func readSQLiteJSON(ctx context.Context, db string, input io.Reader, into any, query ...string) error {
	sqlite, err := codexhistory.SQLiteProgram()
	if err != nil {
		return err
	}
	return sqlitecli.ReadJSON(ctx, sqlite, db, input, into, query...)
}

func codexAppThreadOfIn(src codexdaemon.Source, pass *rolloutRound) (appdb.Thread, bool) {
	if src.Path() != "" {
		return appdb.Thread{}, false
	}
	t, ok := pass.appThreads(src.Home())[src.Thread()]
	return t, ok
}

// registerCodexAppThreads registers the chats the Codex App's sidebar lists, which rollouts misses when their rollout is
// older than its two weeks or gone: with the rollout the App's database names while it exists (including .jsonl.zst
// when Codex compressed a rollout whose SQLite row still points to .jsonl), else with none.
func (n *Node) registerCodexAppThreads(home string, pass *sessionlist.Files) {
	threads, cursor := codexAppThreadsWithCursor(home, n.pendingIxSessions.Load() != nil)
	if archives, ok := appdb.StateRows.Extra(home).(*codexdesktop.QuestionArchives); ok && archives != nil {
		archives.Verify()
	}
	if len(threads) == 0 || n.codexPool == nil {
		return
	}
	canonical := canonicalCodexHome(home, n.home)
	if canonical == "" || (n.sessionScope != nil && !nodeassistant.SameScopePath(canonical, n.sessionScope.codex)) {
		return
	}
	n.codexPool.RegisterAppThreads(home, canonical, threads, cursor, func(path string) (string, error) { return resolveCodexRolloutPath(path, pass) })
}
