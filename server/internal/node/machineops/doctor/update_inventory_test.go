package doctor_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const testThreadID = "11111111-2222-3333-4444-555555555555"

func TestUpdateRemoteResumeRequiresExplicitUnambiguousArguments(t *testing.T) {
	endpoint := "unix:///tmp/synthetic-control.sock"
	for _, args := range [][]string{
		{"/usr/bin/codex", "resume", "--remote", endpoint, testThreadID},
		{"codex", "--config=check_for_update_on_startup=false", "--remote", endpoint, "resume", testThreadID},
		{"codex", "--remote", endpoint, "resume", testThreadID},
		{"/usr/bin/codex", "--remote", endpoint, "--no-alt-screen", "resume", testThreadID},
	} {
		got, thread := doctor.UpdateRemoteResume(args)
		if got != endpoint || thread != testThreadID {
			t.Fatalf("explicit remote resume %v: %q %q", args, got, thread)
		}
	}
	for _, args := range [][]string{
		{"codex", "resume", "--remote", endpoint, "--last"},
		{"codex", "--remote", endpoint, "resume", "--last"},
		{"codex", "resume", "--remote", endpoint, "not-an-id"},
		{"codex", "resume", "--remote", "wss://example.com", testThreadID},
		{"claude", "resume", "--remote", endpoint, testThreadID},
		{"codex", "--remote", "wss://example.com", "resume", testThreadID},
		{"claude", "--remote", endpoint, "resume", testThreadID},
	} {
		if ep, id := doctor.UpdateRemoteResume(args); ep != "" || id != "" {
			t.Fatalf("ambiguous command bound a source: %+v", args)
		}
	}
}

func TestClassifyUpdateProcesses(t *testing.T) {
	endpoint := "unix:///tmp/synthetic-control.sock"
	argvTable := map[int][]string{
		10: {"/bin/bash"},
		20: {"/usr/local/bin/claude", "--print"},
		30: {"node", "/opt/node_modules/@anthropic-ai/claude-code/cli.js"},
		40: {"/usr/bin/codex", "resume", "--remote", endpoint, testThreadID},
		50: {"/usr/bin/codex", "app-server", "--listen", endpoint},
	}
	procs, err := doctor.ClassifyUpdateProcesses(context.Background(), argvTable, func(pid int) ([]string, error) {
		if a, ok := argvTable[pid]; ok {
			return a, nil
		}
		return nil, errors.New("missing")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 4 {
		t.Fatalf("got %d processes, want 4: %+v", len(procs), procs)
	}
	if procs[0].PID != 20 || procs[1].PID != 30 || procs[2].PID != 40 || procs[3].PID != 50 {
		t.Fatalf("unexpected PIDs/order: %+v", procs)
	}
	if procs[2].RemoteEndpoint != endpoint || procs[2].RemoteThread != testThreadID || !doctor.ValidUpdateRevision(procs[2].Signature) {
		t.Fatalf("codex remote resume not resolved: %+v", procs[2])
	}
	if procs[3].Endpoint != endpoint {
		t.Fatalf("codex app-server endpoint lost: %+v", procs[3])
	}

	// Unreadable kernel argv for a codex client fails closed.
	_, err = doctor.ClassifyUpdateProcesses(context.Background(), map[int][]string{40: {"codex", "resume"}}, func(int) ([]string, error) {
		return nil, errors.New("permission denied")
	})
	if err == nil {
		t.Fatal("unreadable codex kernel argv must fail closed")
	}
}

func TestUpdateDigestValidRevisionAndThreadStatus(t *testing.T) {
	if d := doctor.UpdateDigest(map[string]int{"a": 1}); !doctor.ValidUpdateRevision(d) {
		t.Fatalf("invalid digest %q", d)
	}
	if d := doctor.UpdateDigest(func() {}); d != "" {
		t.Fatalf("unmarshalable digest = %q, want empty", d)
	}
	if doctor.ValidUpdateRevision("") || doctor.ValidUpdateRevision("abcd") || doctor.ValidUpdateRevision(strings.Repeat("z", 64)) {
		t.Fatal("invalid revision accepted")
	}
	if a, b := doctor.UpdateInventoryInstance(), doctor.UpdateInventoryInstance(); a == "" || a != b {
		t.Fatalf("unstable instance UUID: %q vs %q", a, b)
	}
	if got := doctor.ClassifyCodexThreadStatus("idle", nil, nil); got != proto.StatusIdle {
		t.Fatalf("idle status = %q", got)
	}
	if got := doctor.ClassifyCodexThreadStatus("idle", nil, []string{"inProgress"}); got != proto.StatusWorking {
		t.Fatalf("inProgress turn = %q", got)
	}
	if got := doctor.ClassifyCodexThreadStatus("idle", []string{"flag"}, nil); got != proto.StatusBlocked {
		t.Fatalf("activeFlags = %q", got)
	}
	if got := doctor.ClassifyCodexThreadStatus("mystery", nil, nil); got != proto.StatusUnknown {
		t.Fatalf("unknown status = %q", got)
	}
}

func TestCheckUnobservedAgentProcessesAndFinalize(t *testing.T) {
	census := []doctor.UpdateProcess{
		{PID: 10},
		{PID: 20},
		{PID: 30, Endpoint: "unix:///tmp/c.sock"},
	}
	if err := doctor.CheckUnobservedAgentProcesses(census, map[int]bool{10: true}, map[int]bool{20: true}, map[string]bool{"unix:///tmp/c.sock": true}); err != nil {
		t.Fatalf("covered processes rejected: %v", err)
	}
	if err := doctor.CheckUnobservedAgentProcesses([]doctor.UpdateProcess{{PID: 99, Endpoint: "stdio://"}}, nil, nil, nil); err == nil {
		t.Fatal("unobserved stdio agent process accepted")
	}

	out := nodeclient.UpdateInventory{
		Schema:  1,
		Sources: map[string]string{"retained-state": strings.Repeat("a", 64)},
		Rows: []nodeclient.UpdateActivity{
			{Source: "z-source", Session: "s2", Status: proto.StatusIdle},
			{Source: "a-source", Session: "s1", Status: proto.StatusIdle},
		},
	}
	if err := doctor.FinalizeUpdateInventory(&out, testThreadID, strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if !out.Complete || !doctor.ValidUpdateRevision(out.Revision) || len(out.Rows) != 3 {
		t.Fatalf("finalized inventory unexpected: %+v", out)
	}
	if out.Rows[0].Source != "a-source" || out.Rows[1].Source != "not-loaded" || out.Rows[1].Session != testThreadID || out.Rows[2].Source != "z-source" {
		t.Fatalf("rows not sorted / main not covered: %+v", out.Rows)
	}
}

type fakeHostBase struct {
	host.Host
	kind string
}

func (f fakeHostBase) Kind() string { return f.kind }

type fakeFreshHost struct {
	fakeHostBase
	layout     *host.Layout
	snapErr    error
	pids       []int
	processErr error
}

func (f *fakeFreshHost) SnapshotForUpdate(context.Context) (*host.Layout, error) {
	return f.layout, f.snapErr
}

func (f *fakeFreshHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return f.pids, f.processErr
}

func TestObserveUpdateHosts(t *testing.T) {
	rev := strings.Repeat("a", 64)
	sig := strings.Repeat("b", 64)
	ep := "unix:///tmp/c.sock"
	authorities := map[string]doctor.UpdateTerminalSource{
		ep: {
			Endpoint: ep,
			Activity: doctor.UpdateCodexObservation{
				Generation: "gen-1",
				Revision:   rev,
				Threads:    []doctor.UpdateCodexThread{{ID: testThreadID, Status: proto.StatusIdle}},
			},
		},
	}
	census := []doctor.UpdateProcess{{PID: 123, Signature: sig, RemoteEndpoint: ep, RemoteThread: testThreadID}}

	// Host without UpdateSnapshotSource fails closed.
	if _, err := doctor.ObserveUpdateHosts(context.Background(), []host.Host{fakeHostBase{kind: host.Herdr}}, census, authorities, map[string]string{}); err == nil {
		t.Fatal("host lacking UpdateSnapshotSource accepted")
	}

	// Host returning ErrNotRunning records "not-running" without error.
	sources := map[string]string{}
	notRunning := &fakeFreshHost{fakeHostBase: fakeHostBase{kind: host.Herdr}, snapErr: host.ErrNotRunning}
	if _, err := doctor.ObserveUpdateHosts(context.Background(), []host.Host{notRunning}, census, authorities, sources); err != nil || sources["host:"+host.Herdr] != "not-running" {
		t.Fatalf("not-running host: err=%v sources=%v", err, sources)
	}

	// Valid bound terminal host produces covered PID and valid digest.
	sources = map[string]string{}
	valid := &fakeFreshHost{
		fakeHostBase: fakeHostBase{kind: host.Herdr},
		layout: &host.Layout{Agents: []host.Agent{{
			Agent:        "codex",
			PaneID:       "w1:p1",
			AgentSession: &host.AgentSession{Kind: "id", Value: testThreadID},
		}}},
		pids: []int{123},
	}
	covered, err := doctor.ObserveUpdateHosts(context.Background(), []host.Host{valid}, census, authorities, sources)
	if err != nil || !covered[123] || !doctor.ValidUpdateRevision(sources["host:"+host.Herdr]) {
		t.Fatalf("valid bound host: covered=%v err=%v sources=%v", covered, err, sources)
	}
}
