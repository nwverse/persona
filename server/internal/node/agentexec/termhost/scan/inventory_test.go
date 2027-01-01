package scan

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

type inventoryHost struct {
	host.Host
	kind                 string
	rows                 []host.Agent
	snapshotErr, listErr error
}

func (h *inventoryHost) Kind() string { return h.kind }
func (h *inventoryHost) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Agents: h.rows, Panes: h.rows}, h.snapshotErr
}
func (h *inventoryHost) Agents(context.Context) ([]host.Agent, error) { return h.rows, h.listErr }
func (n Inventory) raw(ctx context.Context, h host.Host, epoch, seq uint64, strict bool, pane string) ([]host.Agent, map[string]string, bool, error) {
	rows, _, full, err := n.Read(ctx, h, epoch, seq, strict, pane)
	return rows, nil, full, err
}

func TestRefreshHostsWithFailuresReportsOnlyFailingHosts(t *testing.T) {
	var book panes.PaneBook
	failErr := fmt.Errorf("herdr socket unavailable")
	hFail := &inventoryHost{kind: host.Herdr, snapshotErr: failErr, listErr: failErr}
	hNotRunning := &inventoryHost{kind: host.HerdrCore, snapshotErr: host.ErrNotRunning, listErr: host.ErrNotRunning}
	hOK := &inventoryHost{kind: host.Orca}
	n := New(host.NewRegistry(hFail, hNotRunning, hOK), &book)

	failed := map[string]bool{}
	_, err := n.Survey(context.Background(), false, false, nil, n.raw, nil, failed)
	if err != nil {
		t.Fatalf("unexpected error when some hosts answered: %v", err)
	}
	if !failed[host.Herdr] {
		t.Fatalf("expected failing host to be marked failed: %v", failed)
	}
	if failed[host.HerdrCore] || failed[host.Orca] {
		t.Fatalf("answered or ErrNotRunning hosts must not be marked failed: %v", failed)
	}
}

func TestObservationValidity(t *testing.T) {
	var book panes.PaneBook
	a := host.Agent{Agent: "claude", PaneID: "w:p1"}
	b := host.Agent{Agent: "claude", PaneID: "herdr-core:p2"}
	old := &inventoryHost{kind: host.Herdr, rows: []host.Agent{a}}
	down := &inventoryHost{kind: host.HerdrCore, rows: []host.Agent{b}}
	healthy := &inventoryHost{kind: host.Orca}
	hosts := host.NewRegistry(old, down, healthy)
	n := New(hosts, &book)
	if _, err := n.Survey(t.Context(), false, false, nil, n.raw, nil, nil); err != nil {
		t.Fatal(err)
	}
	offline := errors.New("no response")
	old.snapshotErr, old.listErr = offline, offline
	down.snapshotErr, down.listErr = host.ErrNotRunning, host.ErrNotRunning
	m, err := n.Survey(t.Context(), false, false, nil, n.raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.rows) != 1 || m.rows[0].PaneID != a.PaneID || m.heard[old.kind] || !m.heard[down.kind] {
		t.Fatalf("unanswered rows must survive and stopped rows must clear: %+v", m)
	}
	next := &inventoryHost{kind: host.Herdr}
	hosts.Set(next, healthy)
	old.snapshotErr, old.listErr = nil, nil
	if _, err := n.StrictPane(t.Context(), old, a.PaneID, n.raw); !errors.Is(err, ErrHostGone) {
		t.Fatalf("replaced host: %v", err)
	}
	if m, err := n.Survey(t.Context(), false, false, []host.Host{old}, n.raw, nil, nil); err != nil || m != nil {
		t.Fatalf("removed host produced a merge: %v %v", m, err)
	}
}

type grants struct{ panes.GrantSweep }

func (grants) Save()             {}
func (grants) RevokePane(string) {}

func TestEvictionFencesPendingMerge(t *testing.T) {
	for _, kind := range []string{host.Herdr, host.Orca} {
		t.Run(kind, func(t *testing.T) {
			pane := host.PaneRef{Kind: kind, ID: "w:p1"}.String()
			rows := []host.Agent{{PaneID: pane, Agent: "claude"}}
			var h host.Host = &inventoryHost{kind: kind, rows: rows}
			if kind == host.Herdr {
				h = classic.NewHost(nil, nil)
			}
			var book panes.PaneBook
			n := New(host.NewRegistry(h), &book)
			epoch, seqs := book.BeginRefresh(kind)
			if err := book.AcceptLayout(epoch, kind, seqs[0], panes.NewLayout(nil, nil, rows, nil, time.Now())); err != nil {
				t.Fatal(err)
			}
			gen, _, err := book.AcceptAnswers(epoch, []panes.HostAnswer{panes.NewHostAnswer(kind, seqs[0], rows, nil, nil)}, false)
			if err != nil {
				t.Fatal(err)
			}
			plan := panes.NewScanPlan(book.View(), epoch, gen, map[string]host.Agent{"stale": rows[0]}, nil, panes.AgyScan{})
			if _, ok := n.Evict(pane, false, grants{}); !ok {
				t.Fatal("exit ignored")
			}
			v := book.View()
			l, _ := v.LayoutOf(kind)
			if v.CommittedGen() <= gen || v.CommittedGen() != v.MergeGen() || v.SnapSeq(kind) <= seqs[0] {
				t.Fatal("exit did not advance both fences")
			}
			if (l.PaneCount() > 0) != (kind == host.Orca) {
				t.Fatalf("remaining panes: %d", l.PaneCount())
			}
			if got := book.CommitScan(grants{}, plan); got != panes.ScanBehind {
				t.Fatalf("old scan completed after eviction: %v", got)
			}
		})
	}
}

func TestTerminalBlocksSwitchBeforeSessionBinding(t *testing.T) {
	a := host.Agent{PaneID: "p", Agent: "claude"}
	for _, status := range []string{"", proto.StatusUnknown, proto.StatusBlocked, proto.StatusWorking, proto.StatusInterrupted, "future"} {
		a.AgentStatus = status
		if !TerminalBlocksSwitch(a) {
			t.Errorf("unbound %q agent admitted", status)
		}
	}
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusOffline} {
		a.AgentStatus = status
		if TerminalBlocksSwitch(a) {
			t.Errorf("quiet %q pane blocked", status)
		}
	}
	a.AgentStatus = proto.StatusIdle
	for _, change := range []func(*host.Agent){
		func(b *host.Agent) { b.TurnStatus = proto.StatusWorking },
		func(b *host.Agent) { b.Attention = "approval" },
		func(b *host.Agent) { b.RestoreFailed = true },
		func(b *host.Agent) { b.PaneID = "" },
		func(b *host.Agent) { b.Agent = "" },
		func(b *host.Agent) { b.OSC7501 = &dialogwire.OSC7501Status{State: dialogwire.OSC7501Blocked} },
	} {
		b := a
		change(&b)
		if !TerminalBlocksSwitch(b) {
			t.Errorf("missing or contradictory observation: %+v", b)
		}
	}
}
