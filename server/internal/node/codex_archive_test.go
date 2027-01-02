//go:build !node_shard || node_codex

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexInventoryArchiveRestoreAndStaleRegistry(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	writeRollout(t, n.home, remoteRaw, "/work/project", time.Now(), time.Now())
	writeRollout(t, n.home, remoteOther, "/other/project", time.Now(), time.Now())
	codexapptest.CheckArchiveRestore(t, home, remoteRaw, remoteOther, codexhistory.RolloutPath, codexhistory.Expire, func() []proto.Session {
		return n.codexSessions(map[string]bool{})
	})
}

func TestCodexInventoryArchiveOverridesLoadedCache(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	writeRollout(t, n.home, remoteRaw, "/work/project", time.Now(), time.Now())
	active := codexhistory.RolloutPath(home, remoteRaw)
	_, c := connectRemoteFixture(t, n, home, "one", remoteRaw, remoteOther)
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 2 {
		t.Fatalf("history and live must deduplicate: %+v", rows)
	}
	for _, s := range rows {
		if s.SourceKind != "codex_app_server" {
			t.Fatalf("live source lost: %+v", s)
		}
	}
	codexapptest.MoveRollout(t, home, active, true)
	rows = n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != remoteOther {
		t.Fatalf("archived loaded cache revived: %+v", rows)
	}
	// A valid loaded thread without a rollout stays; after its owner disconnects it is not a ghost row.
	fixtureDisconnect(c)
	if rows = n.codexSessions(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("stale owner inventory: %+v", rows)
	}
	if rows = n.codexSessions(map[string]bool{remoteOther: true}); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestCodexArchivedChildDoesNotRemoveParent(t *testing.T) {
	n := remoteTestNode(t)
	home := n.codexHome()
	// Exercise source-scoped identities on every OS, including symlinked macOS temporary homes.
	n.codexPool.Configure(proto.CodexConfig{LegacyHome: filepath.Join(n.home, "other-codex")})
	writeRollout(t, n.home, remoteRaw, "/work/project", time.Now(), time.Now())
	p := filepath.Join(home, "archived_sessions", "rollout-test-"+remoteOther+".jsonl")
	writeFile(t, p, `{"type":"session_meta","payload":{"originator":"Codex Desktop","source":"vscode","parent_thread_id":"`+remoteRaw+`","cwd":"/work/project"}}`+"\n")
	n.codexPool.Register(home, remoteOther, p)
	n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != remoteRaw {
		t.Fatalf("valid parent lost: %+v", rows)
	}
	parentID := rows[0].SessionID
	activeChild := filepath.Join(filepath.Dir(codexhistory.RolloutPath(home, remoteRaw)), filepath.Base(p))
	if err := os.Rename(p, activeChild); err != nil {
		t.Fatal(err)
	}
	parent := codexhistory.RolloutPath(home, remoteRaw)
	if err := os.Rename(parent, filepath.Join(home, "archived_sessions", filepath.Base(parent))); err != nil {
		t.Fatal(err)
	}
	rows = n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SourceThreadID != remoteOther || rows[0].ParentSessionID != parentID {
		t.Fatalf("valid child of archived parent lost: %+v", rows)
	}
}

func TestCodexArchivedRolloutThroughHomeSymlink(t *testing.T) {
	n := remoteTestNode(t)
	home := canonicalCodexHome(t.TempDir(), n.home)
	alias := filepath.Join(t.TempDir(), "codex")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(alias, "archived_sessions", "rollout-test-"+remoteRaw+".jsonl")
	writeFile(t, p, "{}\n")
	n.codexPool.Register(alias, remoteRaw, p)
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("alias revived archive: %+v", rows)
	}
}

func TestCodexDesktopNativeQuestionArchive(t *testing.T) {
	n, id, _, path := appEffortChat(t)
	src, _ := n.codexPool.Source(id)
	appendLine(t, path, cxToday(cxAsyncItemLine))
	n.claudeDirs = newTestClaudeDirs(n)
	codexapptest.CheckNativeQuestionArchive(t, src.Home(), id, path, appArchived, n.claudeDirsOwner().SetBlockedClaude, func() {
		codexhistory.Expire(src.Home(), true)
		n.listing().List(t.Context(), false)
	}, archiveQuestionPublisher(t, n))
}

func TestCodexDesktopNativeQuestionArchiveColdStart(t *testing.T) {
	check := func(t *testing.T, n *Node, id string, through time.Time) {
		t.Helper()
		codexapptest.CheckColdQuestionArchive(t, id, appChat, appDeleted, through, n.setPendingInteractionSessions,
			func() { n.codexSessions(map[string]bool{}) }, archiveQuestionPublisher(t, n))
	}
	t.Run("rollout", func(t *testing.T) {
		n := remoteTestNode(t)
		through := codexapptest.ArchiveQuestionRollout(t, n.codexHome(), appChat, appArchived, cxToday(cxAsyncItemLine))
		check(t, n, appChat, through)
	})
	t.Run("scoped SQLite only", func(t *testing.T) {
		n := remoteTestNode(t)
		home, cwd := canonicalCodexHome(t.TempDir(), n.home), t.TempDir()
		n.codexPool.Configure(proto.CodexConfig{Homes: []string{home}})
		at := time.Now().Add(-time.Minute).Truncate(time.Second)
		sqliteWrite(t, filepath.Join(home, "state_5.sqlite"), codexAppSchema+codexAppRow(appChat, "", cwd, "Archived", at.Add(-time.Hour), 1)+
			codexAppRow(appArchived, "", cwd, "Unrelated", at, 1)+
			fmt.Sprintf("ALTER TABLE threads ADD COLUMN archived_at INTEGER; UPDATE threads SET archived_at = %d;", at.Unix()))
		check(t, n, codexhome.SourceID(home, appChat, n.identityReader().LegacyHome()), at)
	})
}

func archiveQuestionPublisher(t *testing.T, n *Node) func(string, int) proto.CodexInteractions {
	t.Helper()
	hub := newScriptHub(t, answerWith(proto.Resolution{}), notifyOK)
	n.peer = hub.n.peer
	return func(step string, index int) proto.CodexInteractions {
		n.codexQuestions().Publish(t.Context())
		waitFor(t, step, func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.codexLists) > index
		})
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.codexLists[index]
	}
}
