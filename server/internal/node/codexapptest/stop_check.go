package codexapptest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/resident/listpush"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// StopVetoEnv supplies the exported node components and minimal unexported hooks for stop-check verification.
type StopVetoEnv struct {
	ID            string
	Home          string
	ExtHome       string
	RawThread     string
	ServerHome    string
	Archived      bool
	ProbeMaxAge   time.Duration
	State         *record.Store
	Inventory     *listpush.Inventory
	Panes         *panes.PaneBook
	PaneGrants    panes.GrantStore
	Pool          func() *codexdaemon.Registry
	Exec          *sessionexec.Directory
	Handle        func(ctx context.Context, method string, args json.RawMessage) (any, error)
	SessionInfo   func(ctx context.Context, id string) (map[string]any, error)
	RPCCode       func(error) string
	NotFound      func(error) string
	SetWriter     func(mode string) // "", "arrive", "active"
	StartsBegun   func() func()
	LiveAgent     func(bool)
	LockHeld      func(bool)
	ExternalStart func() func()
	RuntimeKnown  func(bool)
	RuntimeLive   func(bool)
	RuntimeAway   func(bool)
	ResetPool     func(cfg proto.CodexConfig, handed bool)
	Reconnect     func() StopVetoEnv
	SetProcs      func(mode string) // "", "incomplete", "arrive"
	ConnectRemote func(otherRaw string) (setThreads func([]string))
}

func (e StopVetoEnv) checkID(t *testing.T, id string, want, wantHistory bool) {
	t.Helper()
	raw, err := e.Handle(t.Context(), "session.info", json.RawMessage(`{"session_id":"`+id+`","check_stopped":true}`))
	AssertStopCheckReply(t, raw, err, id, want, wantHistory)
}

func (e StopVetoEnv) assertNotFound(t *testing.T, err error, want string) {
	t.Helper()
	if e.RPCCode(err) != proto.CodeNotFound || e.NotFound(err) != want {
		t.Fatalf("got code %q reason %q (%v), want not_found/%s", e.RPCCode(err), e.NotFound(err), err, want)
	}
}

func (e StopVetoEnv) check(t *testing.T, want bool) {
	t.Helper()
	e.checkID(t, e.ID, want, want && e.Archived)
}

// CheckStopVetoes verifies every fail-closed guard on a session.info check_stopped proof.
func CheckStopVetoes(t *testing.T, e StopVetoEnv, withRuntimeKnown, withScanArrive bool) {
	t.Helper()
	cfg := e.Pool().Inventory()
	e.check(t, true)
	if !e.Archived {
		_, err := e.SessionInfo(t.Context(), e.ID)
		e.assertNotFound(t, err, proto.NotFoundNoTranscript)
	}
	e.Inventory.RememberProbe(nil, true, time.Now())
	e.check(t, e.Archived)
	alias := proto.Session{SessionID: "live"}
	alias.SetAliases([]string{e.ID})
	e.Inventory.RememberProbe([]proto.Session{alias}, false, time.Now())
	probe, _ := e.Inventory.Probe()
	e.Inventory.SetProbe(probe, time.Now().Add(-e.ProbeMaxAge-time.Second))
	e.check(t, false)
	CheckPartialStopVeto(alias, func(list []proto.Session, inc bool) { e.Inventory.RememberProbe(list, inc, time.Now()) }, func(w bool) { e.check(t, w) })
	e.State.BeginLoad()
	e.check(t, false)
	e.State.EndLoad()
	e.SetWriter("arrive")
	e.check(t, false)
	e.SetWriter("")
	drop := e.StartsBegun()
	e.check(t, false)
	drop()
	e.LiveAgent(true)
	e.check(t, false)
	e.LiveAgent(false)
	e.Panes.Bind(e.PaneGrants, "unmapped", e.ID)
	e.check(t, false)
	e.Panes.ReleaseIf(e.PaneGrants, "unmapped", e.ID)
	e.Panes.Claim("binding", e.ID)
	e.check(t, false)
	e.Panes.Unclaim(e.ID)
	e.LockHeld(true)
	e.check(t, false)
	e.LockHeld(false)
	finish := e.ExternalStart()
	e.check(t, false)
	finish()
	if withRuntimeKnown {
		e.RuntimeKnown(true)
		if _, err := e.Handle(t.Context(), "session.info", json.RawMessage(`{"session_id":"`+e.ID+`","check_stopped":true}`)); e.RPCCode(err) != "runtime_away" {
			t.Fatalf("expected runtime_away, got %v", err)
		}
		e.RuntimeKnown(false)
	}
	e.RuntimeLive(true)
	e.check(t, false)
	e.RuntimeLive(false)
	e.RuntimeAway(true)
	e.check(t, false)
	e.RuntimeAway(false)
	e.check(t, true)
	e.SetWriter("active")
	e.check(t, false)
	e.SetWriter("")
	offline := cfg
	offline.Servers = []proto.CodexServer{{ID: "offline", Home: e.ServerHome, Endpoint: "ws://127.0.0.1:1"}}
	e.Pool().Configure(offline)
	e.check(t, false)
	e.ResetPool(cfg, true)
	e.check(t, true)
	e.SetProcs("incomplete")
	e.check(t, false)
	if withScanArrive {
		e.SetProcs("arrive")
		e.check(t, false)
	}
}

// MalformedOpaqueIDs returns c0de- strings that must never be accepted as valid opaque Codex session IDs.
func MalformedOpaqueIDs() []string {
	return []string{
		"c0de-1234",
		"c0de-0000000000000000000000000000000",
		"c0de-000000000000000000000000000000000",
		"c0de-00000000-0000-0000-0000-00000000",
		"c0de-0000000000000000000000000000000A",
		"c0de-1111-2222-4333-8444-555555555555",
	}
}

// CheckOpaqueSuite runs the full unregistered opaque c0de- stop-check suite (saved valid launch +
// reconnect + vetoes, saved invalid launches, and unsaved NotFoundUnknownSession / malformed IDs).
func CheckOpaqueSuite(t *testing.T, makeEnv func(t *testing.T, saved bool) StopVetoEnv) {
	t.Helper()
	t.Run("saved valid launch", func(t *testing.T) { CheckOpaqueSavedStop(t, makeEnv(t, true)) })
	t.Run("saved invalid launch", func(t *testing.T) {
		CheckOpaqueInvalidLaunch(t, func() StopVetoEnv { return makeEnv(t, false) })
	})
	t.Run("unsaved and malformed", func(t *testing.T) { CheckOpaqueUnsavedAndMalformed(t, makeEnv(t, false)) })
}

// SeedSavedCodexLaunch records a completed historical codex launch for stop-check tests.
func SeedSavedCodexLaunch(state *record.Store, id, cwd string) {
	recordtest.Put(state, id, recordtest.Row{Launcher: "codex", Cwd: cwd, StartedAt: time.Now().Add(-8 * 24 * time.Hour), Pane: "gone", StopCause: proto.StopTaskCompleted})
}

// CheckOpaqueSavedStop verifies saved=true unregistered opaque c0de- confirmation and fail-closed guards.
func CheckOpaqueSavedStop(t *testing.T, e StopVetoEnv) {
	t.Helper()
	cfg := e.Pool().Inventory()
	e.check(t, true)
	_, err := e.SessionInfo(t.Context(), e.ID)
	e.assertNotFound(t, err, proto.NotFoundNoTranscript)
	CheckStopVetoes(t, e, false, false)
	e.SetProcs("")
	e.check(t, true)

	e.ResetPool(cfg, false)
	e.check(t, false)
	e.Pool().Handed()
	e.check(t, true)

	const otherRaw = "22222222-3333-4444-8555-666666666666"
	setThreads := e.ConnectRemote(otherRaw)
	e.check(t, true)
	setThreads([]string{otherRaw, e.RawThread})
	e.check(t, false)
	setThreads([]string{otherRaw})
	e.check(t, true)

	e.Pool().SetBlockedDirs([]string{filepath.Join(t.TempDir(), "blocked")})
	e.check(t, false)
	e.Pool().SetBlockedDirs(nil)
	e.check(t, true)

	if err := os.RemoveAll(e.ExtHome); err != nil {
		t.Fatal(err)
	}
	e.check(t, true)

	// Reconnect (brand-new Node + brand-new codexdaemon.Registry with empty prunedHomes and
	// without e.ExtHome in config.Homes) reusing the resident RuntimeHost must still match
	// live and away raw runtime threads and still verify retired disk rollouts read-only.
	e.RuntimeLive(true)
	if e.Reconnect != nil {
		n2 := e.Reconnect()
		n2.check(t, false)
		e.RuntimeLive(false)
		e.RuntimeAway(true)
		n3 := e.Reconnect()
		n3.check(t, false)
		e.RuntimeAway(false)
		n3.check(t, true)
		// Cross-reconnect still-on-disk home check: restoring a matching rollout in the retained
		// external home (absent from n3.Pool().Inventory().Homes) must still fail closed.
		dayDir := filepath.Join(e.ExtHome, "sessions", "2026", "01", "01")
		if err := os.MkdirAll(dayDir, 0o700); err != nil {
			t.Fatal(err)
		}
		rollout := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+e.RawThread+".jsonl")
		if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+e.RawThread+`","cwd":"/tmp"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n3.check(t, false)
		if err := os.RemoveAll(e.ExtHome); err != nil {
			t.Fatal(err)
		}
		n3.check(t, true)
	} else {
		e.ResetPool(proto.CodexConfig{}, true)
		e.check(t, false)
		e.RuntimeLive(false)
		e.RuntimeAway(true)
		e.ResetPool(proto.CodexConfig{}, true)
		e.check(t, false)
		e.RuntimeAway(false)
		e.check(t, true)
		e.ResetPool(cfg, true)
	}

	// Unreadable sessions subdirectory inside a stat-able external home fails closed.
	if err := os.MkdirAll(e.ExtHome, 0o700); err != nil {
		t.Fatal(err)
	}
	badSessions := filepath.Join(e.ExtHome, "sessions")
	if err := os.WriteFile(badSessions, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.check(t, false)
	if err := os.Remove(badSessions); err != nil {
		t.Fatal(err)
	}
	e.check(t, true)

	badHome := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badHome, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badCfg := e.Pool().Inventory()
	badCfg.Homes = append(badCfg.Homes, badHome)
	e.Pool().Configure(badCfg)
	e.check(t, false)
}

// CheckOpaqueInvalidLaunch verifies invalid saved launch records fail closed.
func CheckOpaqueInvalidLaunch(t *testing.T, makeEnv func() StopVetoEnv) {
	t.Helper()
	for _, row := range []recordtest.Row{
		{Launcher: "claude", StartedAt: time.Now().Add(-time.Hour)},
		{Launcher: "codex"},
	} {
		e := makeEnv()
		row.Cwd = e.Home
		recordtest.Put(e.State, e.ID, row)
		e.checkID(t, e.ID, false, false)
	}
}

// CheckOpaqueUnsavedAndMalformed verifies unsaved NotFoundUnknownSession, loading/inventory/offline guards, and malformed IDs.
func CheckOpaqueUnsavedAndMalformed(t *testing.T, e StopVetoEnv) {
	t.Helper()
	_, err := e.Handle(t.Context(), "session.info", json.RawMessage(`{"session_id":"`+e.ID+`","check_stopped":true}`))
	e.assertNotFound(t, err, proto.NotFoundUnknownSession)
	e.State.BeginLoad()
	e.checkID(t, e.ID, false, false)
	e.State.EndLoad()
	e.Inventory.RememberProbe(nil, true, time.Now())
	e.checkID(t, e.ID, false, false)
	e.Inventory.RememberProbe(nil, false, time.Now())
	cfg := e.Pool().Inventory()
	offline := cfg
	offline.Servers = []proto.CodexServer{{ID: "offline-ext", Home: e.ExtHome, Endpoint: "ws://127.0.0.1:1"}}
	e.Pool().Configure(offline)
	e.checkID(t, e.ID, false, false)
	e.ResetPool(cfg, true)
	for _, bad := range MalformedOpaqueIDs() {
		e.checkID(t, bad, false, false)
	}
}

// AssertStopCheckReply validates a session.info check_stopped reply.
func AssertStopCheckReply(t *testing.T, raw any, err error, id string, want, wantHistory bool) {
	t.Helper()
	out, ok := raw.(devicewire.SessionStopCheck)
	if err != nil || !ok || out.ConfirmedStopped != want || string(out.SessionID) != id || (out.History != nil) != wantHistory {
		t.Fatalf("stop proof = %+v, %v, want stopped=%t history=%t", raw, err, want, wantHistory)
	}
}

// CheckSavedStopCauses verifies session.info preserves every saved stop_cause value.
func CheckSavedStopCauses(t *testing.T, state *record.Store, id, cwd string, historyUnavailable bool,
	infoFn func(context.Context, string) (map[string]any, error), stopCauseFn func(string) proto.StopCause) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		cause proto.StopCause
		saved bool
	}{
		{"no saved state", proto.StopUnknown, false},
		{"completed", proto.StopTaskCompleted, true},
		{"idle", proto.StopIdle, true},
		{"restart", proto.StopRestart, true},
		{"user", proto.StopUser, true},
		{"unknown", proto.StopUnknown, true},
		{"unsupported", "future-cause", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.saved {
				recordtest.Put(state, id, recordtest.Row{Launcher: "codex", Cwd: cwd, StopCause: tc.cause})
			}
			info, err := infoFn(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if got, present := info["stop_cause"]; !present || got != tc.cause {
				t.Fatalf("stop_cause=%v present=%v, want saved %q", got, present, tc.cause)
			}
			if historyUnavailable && info["history_unavailable"] != true {
				t.Fatalf("did not exercise missing-history reply: %v", info)
			}
			if got := stopCauseFn(id); got != tc.cause {
				t.Fatalf("info changed saved provenance: %q", got)
			}
		})
	}
}
