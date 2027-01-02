//go:build !node_shard || node_session

package node

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/node/resident/hosted"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func TestRunnerRuntimeOfCoversExternalAdapters(t *testing.T) {
	for name, want := range map[string]bool{
		runnerRuntimeClaude:               true,
		startflow.ExternalRuntime("acme"): true,
		startflow.ExternalRuntime(""):     false,
		agy.CompanionRuntime:              false, // a companion is restored by its bridge
		"codex-not-registered-for-runner": false,
	} {
		rt := runnerRuntimeOf(name)
		if (rt != nil) != want {
			t.Errorf("runnerRuntimeOf(%q) = %v, want handed over %v", name, rt, want)
		}
		if _, external := rt.(externalRunner); external != (want && name != runnerRuntimeClaude) {
			t.Errorf("runnerRuntimeOf(%q) = %T", name, rt)
		}
	}
}

// The companion runs in a runner of its own: at a hot exit it is handed over with its instance and runtime.sock
// registration, and keeps running after its bridge stops; the next node process's bridge takes it over under the same
// instance instead of launching another one, and releases it when it stops without a successor.
func TestAgyCompanionOutlivesTheNodeProcessAndIsTakenOver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "marks")
	data := agyCompanionTestDir(t)
	prog := testAgyProgram{}
	prog.probe = 10 * time.Millisecond
	prog.find = func() string { return "/opt/agent/bin/agy" }
	prog.command = func(context.Context, companions.Run, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	}

	host := prog.host("test", data, filepath.Join(dir, "runtime.sock"))
	enableAgy(host, true)
	stopped := false
	defer func() {
		if !stopped {
			enableAgy(host, false)
		}
	}()
	waitFor(t, "the companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })
	instance := host.companions.AgyStatus().Instance()
	var conv string
	waitFor(t, "the companion supervised", func() bool {
		pid := host.companions.AgyStatus().PID()
		hosted.Range(func(k string, c *hosted.Companion) bool {
			if c.Runner().Runtime() == agy.CompanionRuntime && c.Runner().Meta().ChildPID == pid && pid > 0 {
				conv = k
				return false
			}
			return true
		})
		return conv != ""
	})

	// The hot exit: the companion is handed over with the runners.
	listed, err := noderunner.List(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[sessionhost.ConvID]sessionhost.Hosted{}
	for _, h := range listed {
		onDisk[h.Conv] = h
	}
	entries, release := hosted.HandOffCompanions()(onDisk)
	if len(release) != 0 || len(entries) != 1 {
		t.Fatalf("handed over %v, released %v", entries, release)
	}
	e := entries[0]
	if string(e.Conv) != conv || !e.Companion || e.Runtime != agy.CompanionRuntime || e.ChildPID < 2 {
		t.Fatalf("companion entry %+v", e)
	}
	state, err := agy.DecodeCompanionState(e.AdapterBlob)
	if err != nil {
		t.Fatal(err)
	}
	if state.Instance != instance || state.Socket != host.dialPath() || state.AgyBin != "/opt/agent/bin/agy" {
		t.Fatalf("companion state %+v", state)
	}
	enableAgy(host, false)
	stopped = true
	if health, err := noderunner.Probe(t.Context(), data, conv); err != nil || !health.Alive {
		t.Fatalf("the companion after its bridge stopped: %+v %v", health, err)
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the companion was stopped at the hot exit: %v", got)
	}

	// The next node process takes over the generation that lists it.
	runnerHandover.Lock()
	savedPending, savedAdopting := runnerHandover.pending, runnerHandover.adopting
	runnerHandover.pending = &runnerPending{snap: sessionhost.Snapshot{Companions: entries}}
	runnerHandover.adopting = true
	runnerHandover.Unlock()
	t.Cleanup(func() {
		runnerHandover.Lock()
		runnerHandover.pending, runnerHandover.adopting = savedPending, savedAdopting
		runnerHandover.Unlock()
	})
	next := prog.host("test", data, filepath.Join(dir, "runtime.sock"))
	next.autoCompanions = true
	wake := make(chan struct{}, 1)
	next.ctx, next.socketCheck = t.Context(), wake
	enableAgy(next, true)
	defer enableAgy(next, false)
	expected, expectedInstance, expectedPID := next.companions.AgyStatus().Expected(), next.companions.AgyStatus().Instance(), next.companions.AgyStatus().PID()
	if expected != conv || expectedInstance != instance || expectedPID != e.ChildPID || !next.companions.ReconnectingAgy([]int{e.ChildPID}) {
		t.Fatalf("expected companion %q %q %d", expected, expectedInstance, expectedPID)
	}
	time.Sleep(10 * testProbe) // sleep-ok: proves no launch happens while the generation is being taken over
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the bridge launched a companion while the generation was being taken over: %v", got)
	}

	client, meta, err := noderunner.Attach(t.Context(), data, conv, e.OutSeq)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{runtimeHost: next}
	if err := n.runtimeHost.RestoreAgyCompanion(t.Context(), e, hosted.NewStream(client, meta)); err != nil {
		t.Fatal(err)
	}
	runnerHandover.Lock()
	runnerHandover.adopting = false
	runnerHandover.Unlock()
	waitFor(t, "the bridge supervises the companion taken over", func() bool {
		_, ok := hosted.Live(conv)
		return ok
	})
	gotInstance, gotPID, gotExpected := next.companions.AgyStatus().Instance(), next.companions.AgyStatus().PID(), next.companions.AgyStatus().Expected()
	if gotInstance != instance || gotPID != e.ChildPID || gotExpected != "" {
		t.Fatalf("supervising %q pid %d expected %q", gotInstance, gotPID, gotExpected)
	}
	select {
	case <-wake:
	case <-time.After(7 * time.Second):
		t.Fatal("the adopted companion did not request a socket check while waiting for hello")
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("the take over restarted the companion: %v", got)
	}

	// Without a successor, its bridge stopping releases it.
	enableAgy(next, false)
	waitFor(t, "the companion released", func() bool { return slices.Equal(starts(marks), []string{"start", "stopped"}) })
	if _, ok := hosted.Live(conv); ok {
		t.Fatal("a released companion is still listed for the next hot exit")
	}
}

// A take over that finds no bridge to give the companion to fails, and the caller releases it.
func TestRestoreAgyCompanionWithoutABridgeFails(t *testing.T) {
	blob, err := agy.CompanionState{Instance: "agy-node-1"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	e := sessionhost.Hosted{Conv: "agyc-00000000", Runtime: agy.CompanionRuntime, Companion: true, AdapterBlob: blob}
	if err := (*RuntimeHost)(nil).RestoreAgyCompanion(t.Context(), e, nil); err == nil {
		t.Fatal("restored without a runtime host")
	}
	host := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
	host.autoCompanions = true
	if err := host.RestoreAgyCompanion(t.Context(), e, &hosted.Stream{}); err == nil || err.Error() != "the Antigravity bridge is not running" {
		t.Fatalf("restore without a running bridge: %v", err)
	}
	e.AdapterBlob = []byte(`{"schema":"persona.agy-companion/v1"}`)
	if err := host.RestoreAgyCompanion(t.Context(), e, nil); err == nil {
		t.Fatal("restored a companion state naming no instance")
	}
}
