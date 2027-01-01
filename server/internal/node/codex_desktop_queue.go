package node

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sqlitecli"
)

func withSendQueued(ctx context.Context) (context.Context, *bool) {
	return sessionexec.WithQueuedFlag(ctx)
}

func markSendQueued(ctx context.Context) { sessionexec.MarkQueued(ctx, false) }

var codexHistoryLastTurnsCache = codexdesktop.NewLastTurnCache()

func codexHistoryLastTurnsIn(home string, pass *listFS) map[string]string {
	var names []string
	var hasNames bool
	if pass != nil {
		if dir, err := pass.dirNames(home); err == nil {
			names, hasNames = dir, true
		}
	}
	return codexHistoryLastTurnsCache.ReadHome(home, names, hasNames, codexNumberedDBGlob, codexhistory.SQLiteStamp(), appdb.Refresh, querySQLite)
}

func codexHistoryTurnKey(src codexdaemon.Source, pass *rolloutRound) string {
	if pass != nil {
		if app, ok := pass.appThreads(src.Home())[src.Thread()]; ok {
			return codexdesktop.HistoryThreadKey(src.Thread(), app.RolloutPath)
		}
	} else if app, ok := codexAppThreadOfIn(src, nil); ok {
		return codexdesktop.HistoryThreadKey(src.Thread(), app.RolloutPath)
	}
	return src.Thread()
}

// codexDesktopQueuePausedIn reports whether src's latest turn ended as interrupted, which causes
// Codex's native queue dispatcher to pause automatic draining until a new turn starts in the App.
func (n *Node) codexDesktopQueuePausedIn(src codexdaemon.Source, pass *codexRound) bool {
	if t, ok := pass.rolloutFacts().paginatedThreadOf(src); ok {
		if status := pass.historyLastTurns(src.Home())[codexdesktop.HistoryThreadKey(src.Thread(), t.RolloutPath)]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, pass.rolloutFacts().files()); s.Path() != "" {
		_, interrupted, _ := codexdesktop.TurnInfo(s.Path())
		return interrupted
	}
	return pass.historyLastTurns(src.Home())[codexHistoryTurnKey(src, pass.rolloutFacts())] == "interrupted"
}

func (n *Node) QueuePaused(ctx context.Context, source codexdesktop.Source) bool {
	src := codexdaemon.NewSource(source.Home(), source.Thread(), source.Path())
	if t, ok := codexPaginatedThreadOf(src); ok {
		key := codexdesktop.HistoryThreadKey(src.Thread(), t.RolloutPath)
		if _, status, found := codexHistoryLastTurn(ctx, codexdaemon.NewSource(src.Home(), key, "")); found {
			return status == "interrupted"
		}
		if status := codexHistoryLastTurnsIn(src.Home(), nil)[key]; status != "" {
			return status == "interrupted"
		}
	}
	if s := withoutGoneRollout(src, nil); s.Path() != "" {
		_, interrupted, _ := codexdesktop.TurnInfo(s.Path())
		return interrupted
	}
	key := codexHistoryTurnKey(src, nil)
	if _, status, ok := codexHistoryLastTurn(ctx, codexdaemon.NewSource(src.Home(), key, "")); ok {
		return status == "interrupted"
	}
	return codexHistoryLastTurnsIn(src.Home(), nil)[key] == "interrupted"
}

// codexDesktopTurnState: whether the App runs a turn in src's thread now, and a mark that changes whenever the App
// writes to its turns (the rollout's size, or the history database's last turn). Not working when neither can be read.
func (n *Node) TurnState(ctx context.Context, source codexdesktop.Source) (bool, string) {
	src := codexdaemon.NewSource(source.Home(), source.Thread(), source.Path())
	if s := withoutGoneRollout(src, nil); s.Path() != "" {
		status, _, size := codexdesktop.TurnInfo(s.Path())
		if status == proto.StatusUnknown {
			return false, ""
		}
		return status == proto.StatusWorking, fmt.Sprintf("rollout:%d", size)
	}
	id, status, ok := codexHistoryLastTurn(ctx, src)
	if !ok {
		return false, ""
	}
	return status == "inProgress", "history:" + id + ":" + status
}

// codexHistoryLastTurn reads the last turn of src's thread in the App's history database (chats whose rollout the App
// deleted, codex_apphistory.go): its id and status ("inProgress" while it runs).
var codexHistoryLastTurn = func(ctx context.Context, src codexdaemon.Source) (id, status string, ok bool) {
	db := codexhistory.HistoryDBPath(src.Home(), codexNumberedDBGlob)
	sqlite, err := exec.LookPath("sqlite3")
	if db == "" || err != nil || !validID(src.Thread()) {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT turn_id, status FROM thread_turns WHERE thread_id = '%s' ORDER BY rollout_ordinal DESC LIMIT 1", src.Thread())
	out, err := exec.CommandContext(ctx, sqlite, "-readonly", "-bail", "-noheader", "-list", "-separator", "\x1f", "-cmd", ".timeout 2000", sqlitecli.Target(db), q).Output()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "\x1f", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}
