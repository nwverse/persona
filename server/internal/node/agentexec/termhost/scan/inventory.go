package scan

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inventory reads the active hosts and writes to the same book that fences
// identity commits and evictions. It holds no second copy of the rows.
type Inventory struct {
	hosts *host.Registry
	panes *panes.PaneBook
}

func New(hosts *host.Registry, book *panes.PaneBook) Inventory {
	return Inventory{hosts, book}
}

// ErrHostGone: the host a refresh asked is no longer the one registered for its kind (a module switch took it out, or
// put a fresh one in, #20028); its answer is dropped, so a removed host's agents and layout do not come back.
var ErrHostGone = errors.New("the host left the registry during the refresh")

// hostCurrent reports whether h is still the host registered for its kind. A node without a registry (tests building
// a bare Node) has nothing to compare and takes h as current. A removal that follows advances the engine generation
// (detachHostViews): the pane book then refuses the answer, or drops it again if it was written first.
func (n Inventory) hostCurrent(h host.Host) bool {
	return n.hosts == nil || host.SameHost(n.hosts.Get(h.Kind()), h)
}

// ErrNoHost: the node has no terminal host to look at.
var ErrNoHost = errors.New("no terminal host")

// DrivenPanes returns only environment evidence from an interactive process.
func DrivenPanes(pid int, kind string, spare bool, refs func(int) []string) []string {
	if kind == "bg" || spare || pid <= 0 {
		return nil
	}
	return refs(pid)
}

// drivenAgentsWhileDown is the previous claude rows of kind to keep when that host answers that it is not
// running, while a live claude's environment still names the pane. The process is the proof the pane is still
// one Persona drives; a host that is simply not running, with no such process, has no agents. The rows keep the
// status the host last reported (a dialog's blocked), so a socket blip does not drop the session off the list.
func (n Inventory) drivenAgentsWhileDown(kind string, live iter.Seq[string]) []host.Agent {
	if live == nil || kind == "" {
		return nil
	}
	prev := slices.Collect(n.panes.View().HostAgentsOf(kind))
	if len(prev) == 0 {
		return nil
	}
	named := map[string]bool{}
	for ref := range live {
		if host.ParsePane(ref).Kind == kind {
			named[ref] = true
		}
	}
	if len(named) == 0 {
		return nil
	}
	kept := make([]host.Agent, 0, len(prev))
	for _, a := range prev {
		if a.Agent == "claude" && named[a.PaneID] {
			kept = append(kept, a)
		}
	}
	return kept
}

// Snapshot reads the host and adds the CLI-specific observations to its rows.
type Snapshot func(context.Context, host.Host, uint64, uint64, bool, string) ([]host.Agent, map[string]string, bool, error)

// Merge carries the accepted answers and the precise generation they belong to.
// Only the placement owner decides which sessions may claim those rows.
type Merge struct {
	epoch, gen uint64
	rows       []host.Agent
	heard      map[string]bool
	snapped    bool
	strict     bool
	proof      func() bool
}

func (m *Merge) Rows() []host.Agent { return m.rows }
func (m *Merge) HasLayout() bool    { return m.snapped }

func (m *Merge) Commit(place func([]host.Agent, uint64, uint64, map[string]bool) (bool, bool), proof *func() bool) (bool, error) {
	committed, epochChanged := place(m.rows, m.epoch, m.gen, m.heard)
	if epochChanged {
		return false, panes.ErrEngineChanged
	}
	if !committed {
		if m.strict {
			return false, panes.ErrMergeSuperseded
		}
		return false, nil
	}
	if proof != nil {
		*proof = m.proof
	}
	return true, nil
}

type outcome struct {
	host   host.Host
	kind   string
	seq    uint64
	agents []host.Agent
	agyRaw map[string]string
	full   bool
	err    error
	absent bool // the idle check found that no server runs
}

// Survey gathers the hosts concurrently. An unavailable host retains its previous
// rows. A stopped host answers with no rows except those proved by a live process.
// The registry is checked again before accepting any answer.
func (n Inventory) Survey(ctx context.Context, strict, proof bool, only []host.Host, read Snapshot, live iter.Seq[string], failed map[string]bool) (*Merge, error) {
	all := n.hosts.All()
	if len(all) == 0 {
		return nil, ErrNoHost
	}
	targets := only
	if len(targets) == 0 {
		targets = all
	} else if strict && !n.hosts.SameHostSet(targets) {
		return nil, panes.ErrHostSetChanged
	}
	kinds := make([]string, len(targets))
	for i, h := range targets {
		kinds[i] = h.Kind()
	}
	epoch, seqs := n.panes.BeginRefresh(kinds...) // fence against engine switch and older snapshots (#2133)
	outs := make([]outcome, len(targets))
	var wg sync.WaitGroup
	for i, h := range targets {
		wg.Add(1)
		go func(i int, h host.Host, seq uint64) {
			defer wg.Done()
			o := &outs[i]
			o.host, o.kind, o.seq = h, h.Kind(), seq
			o.agents, o.agyRaw, o.full, o.err = read(ctx, h, epoch, seq, strict, "")
			o.absent = proof && NoServer(ctx, h, o.err)
		}(i, h, seqs[i])
	}
	wg.Wait()
	keptDown := map[string][]host.Agent{}
	if !strict {
		for _, o := range outs {
			if errors.Is(o.err, host.ErrNotRunning) {
				if kept := n.drivenAgentsWhileDown(o.kind, live); len(kept) > 0 {
					keptDown[o.kind] = kept
				}
			}
		}
	}
	if strict {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, o := range outs {
			if err := StrictAnswer(o.kind, o.agents, o.full, o.err, proof); err != nil && !o.absent {
				return nil, err
			}
		}
	}
	v := n.panes.View()
	if strict {
		if err := panes.CheckStrictInventory(v, epoch, n.hosts.SameHostSet(targets), n.hosts.SameInventory(targets, seqs, v.SnapSeq)); err != nil {
			return nil, err
		}
	} else if v.Epoch() != epoch {
		return nil, panes.ErrEngineChanged
	}
	var answers []panes.HostAnswer
	answered, snapped, firstErr := false, false, error(nil)
	heard := map[string]bool{}
	for _, o := range outs {
		if errors.Is(o.err, ErrHostGone) || !n.hostCurrent(o.host) {
			if strict {
				return nil, panes.ErrHostSetChanged
			}
			continue // the host left the registry meanwhile: its answer is not written back (#20028)
		}
		if o.absent {
			answered = true
			continue // the check only looks: the rows, and what they say of a session cut off, stay as they are
		}
		if o.err != nil && errors.Is(o.err, host.ErrNotRunning) {
			o.err, o.agents = nil, keptDown[o.kind]
		}
		if o.err != nil {
			if firstErr == nil {
				firstErr = o.err
			}
			if failed != nil {
				failed[o.kind] = true
			}
			continue
		}
		answered, snapped = true, snapped || o.full
		heard[o.kind] = true
		answers = append(answers, panes.NewHostAnswer(o.kind, o.seq, o.agents, panebind.PaneRows(o.agents), o.agyRaw))
	}
	if !answered {
		return nil, firstErr
	}
	// Merge even when superseded so callers see newer snapshots (#17826).
	gen, union, err := n.panes.AcceptAnswers(epoch, answers, strict)
	if errors.Is(err, panes.ErrSuperseded) {
		return nil, panes.ErrInventorySuperseded
	} else if err != nil {
		return nil, err
	}

	m := &Merge{epoch: epoch, gen: gen, rows: union, heard: heard, snapped: snapped, strict: strict}
	if proof {
		m.proof = func() bool {
			v := n.panes.View()
			return v.Epoch() == epoch && v.MergeGen() == gen && v.CommittedGen() == gen && n.hosts.SameInventory(targets, seqs, v.SnapSeq)
		}
	}
	return m, nil
}

type paneStrictSnapshotter interface {
	SnapshotForPaneStrict(context.Context, string) (*host.Layout, error)
}

type allStrictSnapshotter interface {
	SnapshotStrictAll(context.Context) (*host.Layout, error)
}

// StrictPane requires a fresh, complete snapshot of the server owning paneID.
// It still accepts an intervening newer answer for that same host.
func (n Inventory) StrictPane(ctx context.Context, h host.Host, paneID string, read Snapshot) (*Merge, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	epoch, seqs := n.panes.BeginRefresh(h.Kind())
	agents, agyRaw, full, err := read(ctx, h, epoch, seqs[0], true, paneID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err != nil {
		if !errors.Is(err, host.ErrNotRunning) {
			return nil, fmt.Errorf("incomplete host inventory %s: %w", h.Kind(), err)
		}
		agents, agyRaw, full, err = nil, nil, true, nil
	}
	if !full {
		return nil, fmt.Errorf("incomplete host inventory %s: full snapshot unavailable", h.Kind())
	}
	if n.panes.View().Epoch() != epoch {
		return nil, panes.ErrEngineChanged
	}
	if !n.hostCurrent(h) {
		return nil, ErrHostGone
	}
	// A newer snapshot of this host already kept stays (#2133); the merge below still runs, so the caller reads
	// agents at least as new as this snapshot (refreshHostInventoryWithFailures, #17826).
	gen, union, err := n.panes.AcceptAnswers(epoch, []panes.HostAnswer{panes.NewHostAnswer(h.Kind(), seqs[0], agents, panebind.PaneRows(agents), agyRaw)}, false)
	if err != nil {
		return nil, err
	}
	return &Merge{epoch: epoch, gen: gen, rows: union, heard: map[string]bool{h.Kind(): true}, snapped: true}, nil
}

// Read takes the raw snapshot. A fallback list cannot change the stored layout.
func (n Inventory) Read(ctx context.Context, h host.Host, epoch, seq uint64, strict bool, targetPane string) (agents, observed []host.Agent, full bool, err error) {
	var (
		snap *host.Layout
		serr error
	)
	if strict {
		if targetPane != "" {
			if ps, ok := h.(paneStrictSnapshotter); ok {
				snap, serr = ps.SnapshotForPaneStrict(ctx, targetPane)
			} else {
				snap, serr = h.Snapshot(ctx)
			}
		} else if as, ok := h.(allStrictSnapshotter); ok {
			snap, serr = as.SnapshotStrictAll(ctx)
		} else {
			snap, serr = h.Snapshot(ctx)
		}
		if serr != nil {
			return nil, nil, false, serr
		}
	} else {
		snap, serr = h.Snapshot(ctx)
		if serr != nil {
			agents, aerr := h.Agents(ctx)
			if aerr != nil {
				return nil, nil, false, serr
			}
			return agents, nil, false, nil
		}
	}
	snapshotPanes := snap.Panes
	failedRestore := func(p host.Agent) bool { return p.RestoreFailed }
	if slices.ContainsFunc(snapshotPanes, failedRestore) {
		snapshotPanes = slices.DeleteFunc(slices.Clone(snapshotPanes), failedRestore)
	}
	spaces := map[string]host.Space{}
	for _, w := range snap.Spaces {
		spaces[w.ID] = w
	}
	slots := map[string]host.Slot{}
	for _, t := range snap.Slots {
		slots[t.ID] = t
	}
	l := panes.NewLayout(spaces, slots, snapshotPanes, snap.PaneIndex, time.Now())
	if n.panes.View().Epoch() != epoch {
		return nil, nil, false, panes.ErrEngineChanged
	}
	if !n.hostCurrent(h) {
		return nil, nil, false, ErrHostGone
	}
	if err := n.panes.AcceptLayout(epoch, h.Kind(), seq, l); err != nil {
		return nil, nil, false, err
	}
	return snap.Agents, snapshotPanes, true, nil
}

// ClaudeGraceAgents recovers live Claude agents whose terminal panes are still open in snap.Panes
// but were temporarily omitted from snap.Agents because the host's foreground process detection
// flapped to a child tool process or subshell (#1641).
func (n Inventory) ClaudeGraceAgents(panes, agents []host.Agent, live iter.Seq2[string, string]) []host.Agent {
	if len(panes) == 0 {
		return nil
	}
	hasAgent := make(map[string]bool, len(agents))
	claimedSessions := make(map[string]bool, len(agents))
	for _, a := range agents {
		if a.PaneID != "" {
			hasAgent[a.PaneID] = true
		}
		if id := a.SessionID(); id != "" {
			claimedSessions[id] = true
		}
	}

	panesByID := make(map[string]host.Agent, len(panes))
	for _, p := range panes {
		if p.PaneID != "" {
			panesByID[p.PaneID] = p
		}
	}

	liveSessions := map[string]bool{}
	for id, kind := range live {
		if id != "" && kind != "bg" {
			liveSessions[id] = true
		}
	}
	if len(liveSessions) == 0 {
		return nil
	}

	var out []host.Agent
	for id, prev := range n.panes.View().Agents() {
		if prev.Agent != "claude" || prev.PaneID == "" {
			continue
		}
		if hasAgent[prev.PaneID] || claimedSessions[id] {
			continue
		}
		if !liveSessions[id] {
			continue
		}
		p, ok := panesByID[prev.PaneID]
		if !ok {
			continue
		}
		retained := prev
		retained.WorkspaceID = p.WorkspaceID
		retained.TabID = p.TabID
		if p.Cwd != "" {
			retained.Cwd = p.Cwd
		}
		if p.Title != "" {
			retained.Title = p.Title
			retained.RawTitle = p.RawTitle
		}
		if p.Tokens != nil {
			retained.Tokens = p.Tokens
		}
		if retained.AgentSession == nil {
			retained.AgentSession = &host.AgentSession{Kind: "id", Value: id}
		}
		if retained.AgentStatus == "" {
			retained.AgentStatus = proto.StatusWorking
		}
		out = append(out, retained)
		hasAgent[prev.PaneID] = true
		claimedSessions[id] = true
	}
	return out
}

// Evict removes the named server cache entry before retiring a vanished pane.
// For a surviving shell only the agent is gone. Both paths advance the book's
// snapshot and merge generations before any wait completion or notification.
func (n Inventory) Evict(pane string, herdrOnly bool, grants panes.GrantStore) (*panes.Wait, bool) {
	h, _ := n.hosts.Pane(pane)
	if hh, ok := h.(interface{ NamedSessions() *classic.Sessions }); ok {
		hh.NamedSessions().EvictPane(pane)
		return n.panes.EvictPane(grants, pane), true
	}
	if herdrOnly {
		return nil, false
	}
	return n.panes.EvictAgent(grants, pane), true
}

// TerminalBlocksSwitch checks the host observation before the display merge.
// A new pane can already be working while it waits for a session binding.
func TerminalBlocksSwitch(a host.Agent) bool {
	quiet := func(status string) bool {
		return status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusOffline
	}
	if a.Agent == "" || a.PaneID == "" || a.RestoreFailed || a.Attention != "" || !quiet(a.AgentStatus) ||
		(a.TurnStatus != "" && !quiet(a.TurnStatus)) {
		return true
	}
	p := a.OSC7501
	return p != nil && p.State != dialogwire.OSC7501Idle && p.State != dialogwire.OSC7501Done
}

// NoServerHost is a terminal host that can tell "its server does not run" from "it cannot be asked", by the error its
// strict snapshot gave.
type NoServerHost interface {
	NoServer(ctx context.Context, err error) bool
}

// NoServer reports whether err, h's strict answer, means that h has no terminals because no server of its runs. Only
// the idle check asks: what cleans up after a session refuses such an answer, as a wrong yes there deletes files.
func NoServer(ctx context.Context, h host.Host, err error) bool {
	s, ok := h.(NoServerHost)
	return ok && err != nil && s.NoServer(ctx, err)
}

// StrictAnswer is why the answer of the terminal host kind is no evidence of what runs in it; nil: it is. A host that
// is not running answered: it has no terminals. For the idle check an agent at work, or perhaps at work, is a no too.
func StrictAnswer(kind string, agents []host.Agent, full bool, err error, idle bool) error {
	switch {
	case err != nil && !errors.Is(err, host.ErrNotRunning):
		return fmt.Errorf("incomplete host inventory %s: %w", kind, err)
	case idle && slices.ContainsFunc(agents, TerminalBlocksSwitch):
		return fmt.Errorf("terminal host %s has active or uncertain work", kind)
	case err == nil && !full:
		return fmt.Errorf("incomplete host inventory %s: full snapshot unavailable", kind)
	}
	return nil
}
