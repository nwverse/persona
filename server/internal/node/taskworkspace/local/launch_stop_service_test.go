package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type launchTestSession struct {
	row             proto.Session
	rowOK           bool
	listed          bool
	closed          bool
	stopCause       proto.StopCause
	hasStopCause    bool
	confirmClosed   bool
	confirmNotFound bool
	confirmOwner    bool
	confirmListed   bool
	confirmRow      proto.Session
	confirmHeld     bool
	confirmErr      error
	confirmCalls    int
}

func (s *launchTestSession) StopFacts(string) (proto.Session, bool, bool, bool, proto.StopCause, bool) {
	return s.row, s.rowOK, s.listed, s.closed, s.stopCause, s.hasStopCause
}
func (s *launchTestSession) ConfirmClosed(context.Context, string) (bool, bool, bool, bool, proto.Session, bool, error) {
	s.confirmCalls++
	return s.confirmClosed, s.confirmNotFound, s.confirmOwner, s.confirmListed, s.confirmRow, s.confirmHeld, s.confirmErr
}

type launchTestRuntime struct {
	route      RuntimeSession
	known      bool
	runtimeID  bool
	owners     []RuntimeSession
	refreshErr error
	held       bool
	agentLive  bool
	starting   bool
	pending    bool
	routeCalls int
}

func (r *launchTestRuntime) Route(string) (RuntimeSession, bool, bool) {
	r.routeCalls++
	return r.route, r.known, r.runtimeID
}
func (r *launchTestRuntime) OwnersByPrefix(string) []RuntimeSession { return r.owners }
func (r *launchTestRuntime) Held(string) bool                       { return r.held }
func (r *launchTestRuntime) AgentLive(string) bool                  { return r.agentLive }
func (r *launchTestRuntime) CompanionStarting(string) bool          { return r.starting }
func (r *launchTestRuntime) PendingByPrefix(string) bool            { return r.pending }

type launchTestRecords struct {
	noopLaunchRecords
	refreshErr         error
	refreshCalls       int
	stamp              LaunchStateStamp
	sessionRows        []proto.Session
	unlistedLoaded     bool
	unlistedStarting   bool
	unlistedTranscript string
	unlistedDesktop    bool
	unlistedCalls      int
	fileCwd            string
	fileErr            error
	fileCalls          int
}

func (r *launchTestRecords) RefreshForLaunch(context.Context) error {
	r.refreshCalls++
	return r.refreshErr
}
func (r *launchTestRecords) StateStamp(string) LaunchStateStamp { return r.stamp }
func (r *launchTestRecords) UnlistedSession(string) (bool, bool, string, bool) {
	r.unlistedCalls++
	return r.unlistedLoaded, r.unlistedStarting, r.unlistedTranscript, r.unlistedDesktop
}
func (r *launchTestRecords) SessionFileCwd(string) (string, error) {
	r.fileCalls++
	return r.fileCwd, r.fileErr
}

type launchTestCodex struct{}

func (*launchTestCodex) CodexLoaded(string) bool     { return false }
func (*launchTestCodex) AppServerActive(string) bool { return false }
func (*launchTestCodex) StopProof(context.Context, string, bool, int64, bool) bool {
	return false
}
func (*launchTestCodex) UnlistedCodex(string) (bool, string, bool) { return false, "", false }

type launchTestHost struct {
	testHost
	sessionRows  []proto.Session
	sessionCalls int
}

func (h *launchTestHost) Sessions(context.Context, bool) []proto.Session {
	h.sessionCalls++
	return h.sessionRows
}

func newLaunchTestService(t *testing.T, runtime RuntimeLaunchSource, records LaunchRecordSource, codex CodexStopSource) *Service {
	t.Helper()
	home := t.TempDir()
	host := &launchTestHost{}
	if r, ok := records.(*launchTestRecords); ok {
		host.sessionRows = r.sessionRows
	}
	svc := newTestService(new(State), home, filepath.Join(home, ".persona"), nil, false, host)
	return svc.WithLaunchEvidence(runtime, records, codex, "readonly")
}

func TestLaunchStoppedRequiresAllLocalPorts(t *testing.T) {
	runtime := &launchTestRuntime{}
	records := &launchTestRecords{}
	codex := &launchTestCodex{}
	for _, tc := range []struct {
		name   string
		launch *launchPorts
	}{
		{name: "no launch evidence"},
		{name: "missing runtime", launch: &launchPorts{records: records, codex: codex}},
		{name: "missing records", launch: &launchPorts{runtime: runtime, codex: codex}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{launch: tc.launch, sessions: &launchTestHost{}}
			if svc.LaunchStopped(t.Context(), t.TempDir(), "session-1", true, true) {
				t.Fatal("missing launch evidence reported stopped")
			}
		})
	}

	t.Run("missing host", func(t *testing.T) {
		svc := &Service{launch: &launchPorts{runtime: runtime, records: records, codex: codex}}
		if svc.LaunchStopped(t.Context(), t.TempDir(), "session-1", true, true) {
			t.Fatal("missing workspace host reported stopped")
		}
	})
}

func TestLaunchStoppedRoutesRuntimeEvidence(t *testing.T) {
	root := t.TempDir()
	t.Run("known session without connection is nil and fails closed", func(t *testing.T) {
		runtime := &launchTestRuntime{known: true, runtimeID: true}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.LaunchStopped(t.Context(), root, "known-away", true, true) {
			t.Fatal("known session with no runtime connection reported stopped")
		}
		if runtime.routeCalls != 1 || records.refreshCalls != 1 {
			t.Fatalf("route calls=%d refresh calls=%d", runtime.routeCalls, records.refreshCalls)
		}
	})

	t.Run("known runtime row decides stop", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
		runtime := &launchTestRuntime{known: true, runtimeID: true, route: session}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "known-live", true, true) {
			t.Fatal("interrupted runtime row was not recognized as stopped")
		}
	})

	t.Run("live agent fails before runtime evaluation", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
		runtime := &launchTestRuntime{known: true, runtimeID: true, route: session, agentLive: true}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.LaunchStopped(t.Context(), root, "known-live", true, true) {
			t.Fatal("live agent reported stopped")
		}
		if records.refreshCalls != 1 || session.confirmCalls != 0 {
			t.Fatalf("refresh calls=%d confirmations=%d", records.refreshCalls, session.confirmCalls)
		}
	})

	t.Run("local hold fails before runtime evaluation", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
		runtime := &launchTestRuntime{known: true, runtimeID: true, route: session, held: true}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.LaunchStopped(t.Context(), root, "known-held", true, true) {
			t.Fatal("locally held session reported stopped")
		}
		if session.confirmCalls != 0 {
			t.Fatalf("row evaluation made %d peer confirmations", session.confirmCalls)
		}
	})

	t.Run("record stop provenance stops an offline row", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusOffline, Cwd: root}}
		runtime := &launchTestRuntime{known: true, runtimeID: true, route: session}
		records := &launchTestRecords{stamp: NewLaunchStateStamp(true, root, time.Time{}, proto.StopUser, 12)}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "known-stopped", true, true) {
			t.Fatal("saved stop provenance was ignored")
		}
		if session.confirmCalls != 0 {
			t.Fatalf("stop provenance made %d peer confirmations", session.confirmCalls)
		}
	})

	t.Run("unregistered runtime confirms every listed owner", func(t *testing.T) {
		session := &launchTestSession{confirmClosed: true}
		runtime := &launchTestRuntime{runtimeID: true, owners: []RuntimeSession{session}}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "runtime-unlisted", true, true) {
			t.Fatal("unregistered runtime session with closed confirmation did not stop")
		}
		if session.confirmCalls != 1 {
			t.Fatalf("ConfirmClosed calls=%d, want 1", session.confirmCalls)
		}
	})

	t.Run("nil unregistered owner fails closed", func(t *testing.T) {
		runtime := &launchTestRuntime{runtimeID: true, owners: []RuntimeSession{nil}}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.LaunchStopped(t.Context(), root, "runtime-unlisted", true, true) {
			t.Fatal("nil runtime owner reported stopped")
		}
	})

	for _, tc := range []struct {
		name     string
		starting bool
		pending  bool
	}{
		{name: "companion start", starting: true},
		{name: "pending prefix", pending: true},
	} {
		t.Run(tc.name+" blocks unregistered routing", func(t *testing.T) {
			session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
			runtime := &launchTestRuntime{runtimeID: true, owners: []RuntimeSession{session}, starting: tc.starting, pending: tc.pending}
			svc := newLaunchTestService(t, runtime, &launchTestRecords{}, &launchTestCodex{})
			if svc.LaunchStopped(t.Context(), root, "runtime-unlisted", true, true) {
				t.Fatal("starting or pending runtime prefix reported stopped")
			}
			if session.confirmCalls != 0 {
				t.Fatalf("blocked prefix made %d peer confirmations", session.confirmCalls)
			}
		})
	}

	t.Run("unregistered record stop provenance needs no owner", func(t *testing.T) {
		runtime := &launchTestRuntime{runtimeID: true}
		records := &launchTestRecords{stamp: NewLaunchStateStamp(true, root, time.Time{}, proto.StopUser, 12)}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "runtime-unlisted", true, true) {
			t.Fatal("unregistered saved stop provenance was ignored")
		}
	})

	t.Run("unregistered owner row uses runtime stop evaluation", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
		runtime := &launchTestRuntime{runtimeID: true, owners: []RuntimeSession{session}}
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "runtime-unlisted", true, true) {
			t.Fatal("interrupted row on an unregistered runtime owner was not stopped")
		}
		if session.confirmCalls != 0 {
			t.Fatalf("row evaluation made %d peer confirmations", session.confirmCalls)
		}
	})

	t.Run("record refresh error fails closed", func(t *testing.T) {
		session := &launchTestSession{rowOK: true, row: proto.Session{Status: proto.StatusInterrupted, Cwd: root}}
		runtime := &launchTestRuntime{known: true, route: session}
		records := &launchTestRecords{refreshErr: errors.New("records unavailable")}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.LaunchStopped(t.Context(), root, "known-live", true, true) {
			t.Fatal("record refresh error reported stopped")
		}
	})

	t.Run("terminal session uses terminal evidence", func(t *testing.T) {
		runtime := &launchTestRuntime{}
		records := &launchTestRecords{sessionRows: []proto.Session{{
			SessionID: "terminal-1", Status: proto.StatusInterrupted, Cwd: root,
		}}}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if !svc.LaunchStopped(t.Context(), root, "terminal-1", true, true) {
			t.Fatal("interrupted terminal session was not recognized as stopped")
		}
	})
}

func TestConfirmRuntimeStopped(t *testing.T) {
	svc := new(Service)
	if svc.confirmRuntimeStopped(t.Context(), nil, "session-1", nil) {
		t.Fatal("nil runtime confirmed stopped")
	}
	for _, tc := range []struct {
		name    string
		session launchTestSession
		want    bool
	}{
		{name: "closed and unlisted", session: launchTestSession{confirmClosed: true}, want: true},
		{name: "not found and unlisted", session: launchTestSession{confirmNotFound: true}, want: true},
		{name: "closed but listed", session: launchTestSession{confirmClosed: true, confirmListed: true}},
		{name: "not found but listed", session: launchTestSession{confirmNotFound: true, confirmListed: true}},
		{name: "transport error despite closed bit", session: launchTestSession{confirmClosed: true, confirmErr: errors.New("socket failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := tc.session
			if got := svc.confirmRuntimeStopped(t.Context(), &session, "session-1", nil); got != tc.want {
				t.Fatalf("confirmRuntimeStopped=%t, want %t", got, tc.want)
			}
		})
	}

	updatedAt := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	stale := &proto.Session{Status: proto.StatusIdle, Cwd: "/workspace", Rev: 7, UpdatedAt: updatedAt}
	row := *stale
	t.Run("unchanged stale row and same owner close", func(t *testing.T) {
		session := launchTestSession{confirmClosed: true, confirmOwner: true, confirmListed: true, confirmRow: row}
		if !svc.confirmRuntimeStopped(t.Context(), &session, "session-1", stale) {
			t.Fatal("matching stale row was not accepted after same-owner close")
		}
	})
	t.Run("close error rejects stale row", func(t *testing.T) {
		session := launchTestSession{confirmClosed: true, confirmOwner: true, confirmListed: true, confirmRow: row, confirmErr: errors.New("socket failed")}
		if svc.confirmRuntimeStopped(t.Context(), &session, "session-1", stale) {
			t.Fatal("close error accepted a stale row")
		}
	})
	t.Run("locally held session rejects stale row", func(t *testing.T) {
		session := launchTestSession{confirmClosed: true, confirmOwner: true, confirmListed: true, confirmRow: row, confirmHeld: true}
		if svc.confirmRuntimeStopped(t.Context(), &session, "session-1", stale) {
			t.Fatal("locally held session accepted a stale row")
		}
	})
}

func TestTerminalLaunchStoppedRequiresCodexAndConfirmedUnlistedStart(t *testing.T) {
	runtime := &launchTestRuntime{}
	for _, tc := range []struct {
		name    string
		records LaunchRecordSource
		codex   CodexStopSource
	}{
		{name: "nil ports", records: nil, codex: nil},
		{name: "nil records", records: nil, codex: &launchTestCodex{}},
		{name: "nil codex", records: &launchTestRecords{}, codex: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newLaunchTestService(t, runtime, tc.records, tc.codex)
			if svc.LaunchStopped(t.Context(), t.TempDir(), "terminal-1", true, true) {
				t.Fatal("incomplete terminal evidence reported stopped")
			}
		})
	}

	t.Run("unconfirmed start skips unlisted transcript and desktop lookup", func(t *testing.T) {
		records := &launchTestRecords{}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.terminalLaunchStopped(t.Context(), t.TempDir(), "terminal-1", false, true) {
			t.Fatal("unconfirmed terminal start reported stopped")
		}
		if records.unlistedCalls != 0 || records.fileCalls != 0 {
			t.Fatalf("unlisted calls=%d file calls=%d", records.unlistedCalls, records.fileCalls)
		}
	})

	t.Run("records not loaded reject unlisted eligibility", func(t *testing.T) {
		records := &launchTestRecords{fileErr: errors.New("no transcript")}
		svc := newLaunchTestService(t, runtime, records, &launchTestCodex{})
		if svc.terminalLaunchStopped(t.Context(), t.TempDir(), "terminal-1", true, true) {
			t.Fatal("unloaded records reported an unlisted session stopped")
		}
		if records.unlistedCalls != 1 || records.fileCalls != 0 {
			t.Fatalf("unlisted calls=%d file calls=%d", records.unlistedCalls, records.fileCalls)
		}
	})
}

type workspaceEvidenceHost struct {
	testHost
	panes     []string
	agentID   string
	agentName string
}

func (h *workspaceEvidenceHost) WorkspacePaneCwds() []string { return h.panes }
func (h *workspaceEvidenceHost) WorkspaceAgent(string) (string, string) {
	return h.agentID, h.agentName
}

func TestWorkspaceObservationsAndOrcaIndex(t *testing.T) {
	home := workspaceTemp(t)
	svc, _ := newCreateService(t, home)
	host := &workspaceEvidenceHost{}
	bindTestHost(svc, host)
	root := filepath.Join(home, "workspace")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	host.panes = []string{"", filepath.Join(root, "sub")}
	if !svc.WorkspaceTerminalIn(root) {
		t.Fatal("terminal inside workspace was not attributed")
	}
	host.panes = []string{filepath.Join(home, "other")}
	if svc.WorkspaceTerminalIn(root) {
		t.Fatal("terminal outside workspace was attributed")
	}

	host.agentID, host.agentName = "session-1", "Example Agent"
	if got := svc.CheckoutOwner(root); got != "Example Agent (session-1)" {
		t.Fatalf("CheckoutOwner=%q", got)
	}
	host.agentName = ""
	if got := svc.CheckoutOwner(root); got != "session-1" {
		t.Fatalf("CheckoutOwner without name=%q", got)
	}

	workRoot := filepath.Join(home, "work-root")
	svc.WithWorkDirResolved(workRoot, nil, false, false)
	index, err := svc.BackendSessionIndex("orca-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(index), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte(`"workspace-1"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !svc.BackendOrcaStart("orca-1", "orca:tab-1") {
		t.Fatal("regular Orca session index was not recognized")
	}
	if svc.BackendOrcaStart("orca-1", "herdr:tab-1") {
		t.Fatal("non-Orca pane used the Orca index")
	}
	if svc.BackendOrcaStart("missing", "orca:tab-1") {
		t.Fatal("missing Orca index reported a backend start")
	}

	directoryIndex, err := svc.BackendSessionIndex("orca-directory")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directoryIndex, 0o700); err != nil {
		t.Fatal(err)
	}
	if svc.BackendOrcaStart("orca-directory", "orca:tab-1") {
		t.Fatal("directory at the session index reported a backend start")
	}
}

func TestWorktreeReclaimRPCPassesPathAndBranch(t *testing.T) {
	fixture := reclaimFixture(t)
	added := taskWorktree(t, fixture, "todo_rpc")
	result, err := fixture.svc.WorktreeReclaimRPC(t.Context(), worktreeReclaimParams{
		Path: added.Path, Branch: "task/todo_rpc",
	})
	if err != nil || !result.Removed || result.Path != added.Path || result.Branch != "task/todo_rpc" {
		t.Fatalf("WorktreeReclaimRPC result=%+v err=%v", result, err)
	}
}

type noopLaunchRecords struct{}

func (noopLaunchRecords) RefreshForLaunch(context.Context) error { return nil }
func (noopLaunchRecords) SwitchingUnderWay(string) bool          { return false }
func (noopLaunchRecords) StateStamp(string) LaunchStateStamp     { return LaunchStateStamp{} }
func (noopLaunchRecords) StartingHoldAfter(string, int64) bool   { return false }
func (noopLaunchRecords) WithinStartWindow(string, int64) bool   { return false }
func (noopLaunchRecords) UnlistedSession(string) (bool, bool, string, bool) {
	return true, false, "", false
}
func (noopLaunchRecords) SessionFileCwd(string) (string, error) { return "", nil }
func (noopLaunchRecords) NotFoundReason(string, error) string   { return "" }
