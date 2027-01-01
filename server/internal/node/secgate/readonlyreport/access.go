package readonlyreport

import (
	"context"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Source looks up a public Codex identity and the installed binary. Both
// operations run outside the pane book's critical section.
type Source interface {
	CodexSessionOf(string, host.Agent) string
	ReportBinary() string
	ReissueReadonlyGrant(token, pane, session string, grace time.Duration) bool
}

// Access uses the same holder for the lifetime of a connection, including
// all the pane bind, wait, release, scan and reporting RPC paths.
type Access struct {
	holder  *Holder
	panes   *panes.PaneBook
	source  Source
	hosts   *host.Registry
	life    Life
	records *record.Store
	ready   <-chan struct{}
}

func (h *Holder) Access(book *panes.PaneBook, source Source, hosts *host.Registry) Access {
	return Access{holder: h, panes: book, source: source, hosts: hosts}
}
func (a Access) OnConnection(life Life, records *record.Store, ready <-chan struct{}) Access {
	a.life, a.records, a.ready = life, records, ready
	return a
}

// Sweeping is what a sweep or a check of the grants knows besides the panes; resolved is ResolveCodexRows' answer. A
// connection that has ended sweeps nothing: its view is old, and its successor shares the grants (carry.go).
func (n Access) Sweeping(resolved CodexSessions) Sweeping {
	return NewSweeping(n.life, resolved, n.records != nil && n.records.IsLoading(), n.ready, n.hosts)
}

// SweepingGrants is paneGrants for an operation that sweeps.
func (n Access) SweepingGrants(resolved CodexSessions) panes.GrantSweep {
	return NewSweepingGrants(n.holder, n.Sweeping(resolved))
}

// ResolveCodexRows resolves the rows a sweep or a check is about to judge grants by, before the panes' lock is taken. rows
// nil is the live ones.
func (n Access) ResolveCodexRows(rows map[string]host.Agent) CodexSessions {
	if rows == nil {
		rows = n.panes.View().AgentsSnapshot()
	}
	return n.holder.Get().ResolveCodex(rows, n.source.CodexSessionOf)
}

// Issue sweeps, then issues a grant with no lock held: that identifies and opens the node's binary.
func (n Access) Issue() (string, error) {
	n.panes.SweepGrants(n.SweepingGrants(n.ResolveCodexRows(nil)))
	bin := n.source.ReportBinary()
	return n.holder.Make().Issue(bin)
}

// Reissue resolves the stored launch after the socket has verified the caller.
// A failed bind revokes only the grant minted by this request.
func (n Access) Reissue(session, pane string, launch Launch, argvOf func(string) ([]string, bool)) map[string]any {
	var st record.View
	var ok bool
	if n.records != nil {
		st, ok = n.records.Get(session)
	}
	argv, _ := argvOf(st.Launcher())
	reason := launch.UnavailableReason(runtime.GOOS, st.Launcher(), argv, st.AppMode(), st.DispatchReadonly())
	target := NewReissueTarget(st.Pane(), st.Visitor(), reason, launch.bin)
	return HandleHerdrReissue(session, pane, ok, target, n.Issue, n.source.ReissueReadonlyGrant, func(token string) { n.holder.Make().Revoke(token) })
}

// Check looks token up for an RPC of kind. A Codex row that changed after it was resolved says nothing of the
// grant, so the rows are resolved again, until the check meets the rows it was given.
func (n Access) Check(token, kind string) (view GrantView, status, refusal string) {
	reg := n.holder.Get()
	if reg == nil {
		return GrantView{}, StatusMissing, "invalid read-only report grant"
	}
	for {
		check := NewPaneCheck(reg, token, kind, n.Sweeping(n.ResolveCodexRows(nil)))
		n.panes.CheckGrant(check)
		if view, status, refusal = check.Answer(); status != StatusUnresolved {
			return view, status, refusal
		}
	}
}

func (n Access) SocketRPC(ctx context.Context, req nodeclient.Request, peerPID int, peer Peer, tools ReportTools) any {
	bin := n.source.ReportBinary()
	reg := n.holder.Get()
	if reg == nil || !reg.PeerTrusted(req.ReadonlyReportToken, peerPID, bin, peer) {
		return FailureResult(req.Kind, PeerRefusalMessage)
	}
	return n.RPC(ctx, req, tools)
}

type verifiedTools struct {
	Access
	ReportTools
}

func (t verifiedTools) MarkVerified(token string) { t.holder.Make().MarkVerified(token) }
func (n Access) RPC(ctx context.Context, req nodeclient.Request, tools ReportTools) any {
	return HandleRPC(ctx, NewRPCRequest(req.Kind, req.Name, req.ReadonlyReportToken, req.Args, req.Input, req.Guest, req.OpID), verifiedTools{n, tools})
}
