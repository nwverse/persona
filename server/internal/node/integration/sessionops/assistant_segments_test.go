package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSegmentCheckResolvesDiscoveredShellWrappersAndFailsClosed(t *testing.T) {
	n := segmentNode(t)
	now := time.Now()

	discover := func(context.Context) (mprobe.DiscoveryScan, error) {
		return mprobe.NewDiscoveryScan([]proto.Launcher{
			{Name: "shell-claude-wrap", Source: "zshrc"},
			{Name: "shell-codex-wrap", Source: "zshrc", Agent: "codex"},
			{Name: "shell-pi-wrap", Source: "zshrc", Agent: "pi"},
		}, nil, nil).WithCodex(map[string][]string{"shell-codex-wrap": {"codex", "--profile", "work"}}, nil), nil
	}
	if _, err := mprobe.DefaultDiscovery.Refresh(t.Context(), true, discover, func() string { return "rc:" }, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mprobe.DefaultDiscovery.Invalidate)
	probeNames := []string{"shell-claude-wrap", "shell-codex-wrap", "shell-pi-wrap", "shell-cursor-probed", "unregistered-unknown"}
	restoreProbe := map[string]func(){}
	for _, name := range probeNames {
		restoreProbe[name] = mprobe.DefaultLauncherCache.ForTestSet(name, now, &proto.LauncherDetail{Error: "probe failed"})
	}
	restoreCursor := mprobe.DefaultLauncherCache.ForTestSet("shell-cursor-probed", now, &proto.LauncherDetail{Agent: "cursor"})
	t.Cleanup(func() {
		for _, restore := range restoreProbe {
			restore()
		}
		restoreCursor()
	})

	for _, tc := range []struct {
		name       string
		launcher   string
		wantEngine string
		wantPolicy bool
		wantErr    bool
	}{
		{name: "discovered claude shell wrapper with failed probe", launcher: "shell-claude-wrap", wantEngine: "claude", wantPolicy: true},
		{name: "discovered codex shell alias with failed probe", launcher: "shell-codex-wrap", wantEngine: "codex", wantPolicy: true},
		{name: "discovered unsupported agent wrapper stays refused", launcher: "shell-pi-wrap", wantErr: true},
		{name: "probed unsupported agent stays refused", launcher: "shell-cursor-probed", wantErr: true},
		{name: "unrecognized launcher fails closed", launcher: "unregistered-unknown", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := nodeCall(t, n, "assistant.segment.check", map[string]any{"launcher": tc.launcher})
			if tc.wantErr {
				var refused *rpc.Error
				if !errors.As(err, &refused) || refused.Code != "unknown_engine" {
					t.Fatalf("assistant.segment.check(%q) = %s, %v; want unknown_engine", tc.launcher, raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("assistant.segment.check(%q): %v", tc.launcher, err)
			}
			var target struct {
				Engine      string `json:"engine"`
				Registered  bool   `json:"registered"`
				Supervision bool   `json:"supervision_policy"`
				Prepare     bool   `json:"prepare"`
			}
			if err := json.Unmarshal(raw, &target); err != nil {
				t.Fatalf("decode target: %s: %v", raw, err)
			}
			if target.Engine != tc.wantEngine || !target.Registered || target.Supervision != tc.wantPolicy || !target.Prepare {
				t.Fatalf("target = %+v, want engine=%q registered=true supervision=%v prepare=true", target, tc.wantEngine, tc.wantPolicy)
			}
		})
	}
}

// TestSegmentRestoreSendOrder covers the wire half of TestSegmentRestoreActivePassesWhileSendAndLifeHeld.
func TestSegmentRestoreSendOrder(t *testing.T) {
	n := segmentNode(t)
	host, id := n.assistantOn("dsh", true, func(method string) (any, error) { return map[string]bool{"queued": true}, nil })
	initial := len(host.asked("session.send"))
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	host.mu.Lock()
	host.holds = map[string]chan struct{}{"session.send": hold}
	host.mu.Unlock()
	restore := func() error {
		_, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 2})
		return err
	}
	send := func(text string, afterRestore bool) <-chan error {
		done := make(chan error, 1)
		go func() {
			if afterRestore {
				if err := restore(); err != nil {
					done <- err
					return
				}
			}
			_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": text, "client_msg_id": "active-send-" + text, "segment_epoch": 2})
			done <- err
		}()
		return done
	}
	first := send("first", false)
	n.until("first runtime send", func() bool { return len(host.asked("session.send")) == initial+1 })
	saves := len(n.events("state.put"))
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			if err := restore(); err != nil {
				t.Errorf("restore during send: %v", err)
			}
		})
	}
	group.Wait()
	if delta := len(n.events("state.put")) - saves; delta != 0 {
		t.Fatalf("restore persisted %d writes", delta)
	}
	second := send("second", true)
	n.until("second send queued behind first", func() bool { return goroutineAt("", "sessionexec.(*Directory).Begin(") })
	release()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	var delivered []string
	for _, raw := range host.asked("session.send")[initial:] {
		var r struct{ Text string }
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		delivered = append(delivered, r.Text)
	}
	if !slices.Equal(delivered, []string{"first", "second"}) {
		t.Fatalf("delivered order = %v, want [first second]", delivered)
	}
}

func TestPreLoadSegmentInputFlushesOnFetchState(t *testing.T) {
	n, rowsn := new(sessionassistant.Sessions), recordtest.New(nil)
	sid := "pre-load-session"
	var mu sync.Mutex
	var persisted []recordtest.Row
	recordtest.OnSave(rowsn, func(id string, v recordtest.Row) {
		if id != sid {
			return
		}
		mu.Lock()
		persisted = append(persisted, v)
		mu.Unlock()
	})

	// Receipt accepted before state.load returns has no state record yet.
	n.RecordSegmentInput(rowsn, sid, "segment-input:pre-load")

	// A local hook bound a pane before the saved state arrived. Restoring
	// the missing bindings must leave that live grant intact.
	var book panes.PaneBook
	var holder readonlyreport.Holder
	grants := readonlyreport.NewPaneGrants(&holder)
	book.Bind(grants, "w1:p1", "live")
	token, err := holder.Make().Issue("test")
	if err != nil {
		t.Fatal(err)
	}
	book.BindGrant(grants, token, "w1:p1", "live", 0)
	recordtest.Load(rowsn, map[string]recordtest.Row{"old": {Pane: "w1:p1"}, "free": {Pane: "w1:p2"}, sid: {Launcher: "agy", Cwd: t.TempDir(), SegmentInputs: []string{"segment-once:from-hub"}}})
	n.FlushSegmentInputs(rowsn)
	book.RestoreMissing(rowsn.Panes())
	if book.View().Session("w1:p1") != "live" || book.View().Session("w1:p2") != "free" || !holder.Make().Has(token) {
		t.Fatal("the restore took a live pane, missed a free one, or ended a grant")
	}
	if !n.SegmentInputAccepted(rowsn, sid, "segment-once:from-hub") || !n.SegmentInputAccepted(rowsn, sid, "segment-input:pre-load") {
		t.Fatal("fetchState did not keep both hub and pre-load receipts")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(persisted) == 0 {
		t.Fatal("fetchState did not flush pre-load segment receipt through state.put")
	}
	last := persisted[len(persisted)-1]
	if !slices.Contains(last.SegmentInputs, "segment-once:from-hub") || !slices.Contains(last.SegmentInputs, "segment-input:pre-load") {
		t.Fatalf("flushed state.put SegmentInputs = %v, want both hub and pre-load receipts", last.SegmentInputs)
	}
}

// A process that ended and is still registered cannot be made from outside: nothing says its turn is over.
func TestSegmentTurnOfAnEndedProcessStillHeld(t *testing.T) {
	const testThread = "019a0000-2000-7000-8000-333333333311"
	n := startNodeWith(t, nil, map[string]any{testThread: recordtest.Row{Launcher: "claude"}})
	n.configure()
	proc := testProc(agentexec.ProcessStart{ID: testThread, Agent: "claude"})
	proc.WaitedFor()
	n.node.Assistants().Register(testThread, "", proc)
	data, err := nodeCall(t, n, "assistant.segment.turn", map[string]any{"session_id": testThread})
	var got struct{ Status, Reason string }
	if err != nil || json.Unmarshal(data, &got) != nil || got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
		t.Fatalf("got %s, %v; want unknown and unverified", data, err)
	}
}
