package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestArchiveAndCloseRetiresAndArchives(t *testing.T) {
	ft, row := closeFixture(t, nil)
	res, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
	if err != nil || !res.Closed() || res.Outcome() != CloseClosed || res.ReasonKey() != "" {
		t.Fatalf("archive and close: %+v %v", res, err)
	}
	if got := ft.retired; len(got) != 1 || got[0] != row.SessionID {
		t.Fatalf("retired: %v", got)
	}
	if !archivedIDs(t, ft.o)[row.SessionID] {
		t.Fatal("closed agent not archived")
	}
	// Closing it may stamp its transcript (an exit line): that is not new work and must not restore it.
	closed := row
	closed.Status, closed.State, closed.PaneID = proto.StatusOffline, proto.StateOffline, ""
	closed.UpdatedAt = time.Now().UTC().Add(-time.Second)
	ft.list([]proto.Session{closed})
	if !archivedIDs(t, ft.o)[row.SessionID] {
		t.Fatal("activity written while closing restored the archive")
	}
	// A message after that resumes it: new activity restores it as for any archive.
	closed.UpdatedAt = time.Now().UTC().Add(time.Minute)
	ft.list([]proto.Session{closed})
	if archivedIDs(t, ft.o)[row.SessionID] {
		t.Fatal("new activity after the close did not restore the archive")
	}
}

func TestArchiveAndCloseRefusesBusyAgents(t *testing.T) {
	for name, edit := range map[string]func(*proto.Session){
		"working":    func(s *proto.Session) { s.Status, s.State = proto.StatusWorking, proto.StateWorking },
		"needs you":  func(s *proto.Session) { s.Status, s.PendingInteractions = proto.StatusBlocked, 1 },
		"background": func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "b1"}} },
		"subagent":   func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} },
		"loop":       func(s *proto.Session) { s.Loop = &proto.LoopInfo{} },
		"queued":     func(s *proto.Session) { s.Queued = []string{"next"} },
		"server":     func(s *proto.Session) { s.Ports = []proto.Port{{Port: 5173}} },
		"starting":   func(s *proto.Session) { s.Starting = true },
	} {
		t.Run(name, func(t *testing.T) {
			ft, row := closeFixture(t, edit)
			_, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
			var refusal *agentArchiveError
			if !errors.As(err, &refusal) || refusal.status != http.StatusConflict || refusal.code != "agent_busy" {
				t.Fatalf("busy agent accepted: %v", err)
			}
			if len(ft.retired) != 0 || len(archivedIDs(t, ft.o)) != 0 {
				t.Fatal("a refused archive and close changed something")
			}
		})
	}
}

func TestArchiveAndCloseKeepsArchiveWhenTheCloseFails(t *testing.T) {
	for _, c := range []struct {
		name, outcome, key string
		err                error
	}{
		{"other tool", CloseRefused, "hub-agent_archives.close_engine", &rpc.Error{Code: "not_retirable", Message: "this session belongs to another tool"}},
		{"not resumable", CloseRefused, "hub-agent_archives.close_not_resumable", &rpc.Error{Code: "not_retirable", Message: "not started by Persona: its launcher is not known"}},
		{"node working", CloseRefused, "hub-agent_archives.close_busy", &rpc.Error{Code: "not_retirable", Message: "the agent is working"}},
		{"old node", CloseRefused, "hub-agent_archives.close_node_old", &rpc.Error{Message: "unknown method session.retire"}},
		{"offline", CloseOffline, "hub-agent_archives.close_offline", fmt.Errorf("mac: %w", apierr.ErrOffline)},
		{"failed", CloseFailed, "hub-agent_archives.close_failed", &rpc.Error{Message: "herdr: no such pane"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ft, row := closeFixture(t, nil)

			ft.retireErr = c.err

			res, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
			if err != nil || res.Closed() || res.Outcome() != c.outcome || res.ReasonKey() != c.key {
				t.Fatalf("close outcome: %+v %v", res, err)
			}
			if !archivedIDs(t, ft.o)[row.SessionID] {
				t.Fatal("a failed close undid the archive")
			}
		})
	}
	t.Run("machine gone", func(t *testing.T) {
		ft, row := closeFixture(t, nil)

		ft.retireErr = assistantwire.ErrNoDevice // the fake hub answers ErrNoDevice

		res, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
		if err != nil || res.Outcome() != CloseOffline || !archivedIDs(t, ft.o)[row.SessionID] {
			t.Fatalf("offline: %+v %v", res, err)
		}
	})
}

func TestArchiveAndCloseUsesRuntimeCloseCapability(t *testing.T) {
	closeAllowed := true
	ft, row := closeFixture(t, func(s *proto.Session) {
		s.SessionID, s.Agent, s.PaneID = "agy-session", "agy", ""
		s.SourceKind = proto.SourceRuntime
		s.Capabilities = &proto.SessionCapabilities{Close: &closeAllowed}
	})

	ft.retireErr = &rpc.Error{Code: "not_retirable", Message: "this session belongs to another tool"}

	var closed []string
	ft.answerNode("session.close", func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]string
		_ = json.Unmarshal(raw, &params)
		closed = append(closed, params["session_id"])
		return map[string]any{"ok": true}, nil
	})
	res, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
	if err != nil || !res.Closed() || res.Outcome() != CloseClosed {
		t.Fatalf("runtime close: %+v %v", res, err)
	}
	if len(closed) != 1 || closed[0] != row.SessionID || len(ft.retired) != 0 {
		t.Fatalf("close calls %v, retire calls %v", closed, ft.retired)
	}
	if !archivedIDs(t, ft.o)[row.SessionID] {
		t.Fatal("runtime session not archived")
	}
}

func TestArchiveAndCloseOfflineAgentOnlyArchives(t *testing.T) {
	ft, row := closeFixture(t, func(s *proto.Session) {
		s.Status, s.State, s.PaneID = proto.StatusOffline, proto.StateOffline, ""
	})
	res, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID)
	if err != nil || res.Closed() || res.Outcome() != CloseNotRunning || res.ReasonKey() != "" {
		t.Fatalf("offline agent: %+v %v", res, err)
	}
	if len(ft.retired) != 0 {
		t.Fatal("asked the node to close an agent that is not running")
	}
	if !archivedIDs(t, ft.o)[row.SessionID] {
		t.Fatal("not archived")
	}
}

// An explicit Archive and close of a terminal agent also asks the node for the shell an Agent that quit meanwhile
// left (after_exit), so that pane is not stranded at its prompt; a guarded idle close never does.
func TestArchiveAndCloseAsksForTheShellLeftAfterExit(t *testing.T) {
	ft, row := closeFixture(t, nil)
	if _, err := ft.o.ArchiveAndClose(context.Background(), "mac", row.SessionID); err != nil {
		t.Fatal(err)
	}

	args := append([]map[string]any(nil), ft.retireArgs...)

	if len(args) != 1 || args[0]["method"] != "session.retire" || args[0]["close_terminal"] != true || args[0]["after_exit"] != true {
		t.Fatalf("retire args %v", args)
	}

	ft2, row2 := closeFixture(t, nil)
	ft2.o.RetireGuarded(context.Background(), row2, ActivityGuard(0, false, time.Time{}, row2.PaneID))

	args = append([]map[string]any(nil), ft2.retireArgs...)

	if len(args) != 1 || args[0]["method"] != "session.retire_guarded" || args[0]["after_exit"] != nil {
		t.Fatalf("guarded retire args %v", args)
	}
}
