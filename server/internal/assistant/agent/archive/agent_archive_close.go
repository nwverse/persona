package archive

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// "Archive and close" (docs/protocol/protocol.md "Agent session archives"): the session is archived, then its agent is
// closed on its computer the way a finished task's agent is (session.retire, node retire.go, tasks_close.go): its tab
// and process go, its transcript and how it was started stay, and the next message to it resumes it (claude --resume,
// codex resume). Restoring it from Archived reopens nothing.
//
// A busy agent is refused before anything changes (409 agent_busy): working, waiting for an answer, background work,
// running subagents or workflows (agentArchiveBusy), and also a /loop, queued messages or a server it runs (closing
// would stop what the user may be using). The archive comes first and is never undone by the close: when the node
// refuses (it cannot bring the agent back: another tool owns it, its engine continues sessions itself, its launcher is
// unknown…), the computer is offline, or the call fails, the session stays archived and still open, and the answer
// says so with the reason. The user can close it from the computer or restore it.

// Outcomes of the close in an "Archive and close" answer (stable: clients branch on them).
const (
	CloseClosed     = "closed"      // its tab and process are gone
	CloseNotRunning = "not_running" // it was not running: nothing to close
	CloseRefused    = "refused"     // the node would not close it (reason, detail)
	CloseOffline    = "offline"     // its computer is not connected
	CloseFailed     = "failed"      // the call failed (detail)
)

// CloseTimeout bounds the node's close (it interrupts the agent, waits and closes the tab).
const CloseTimeout = 20 * time.Second

// CloseResult is what "Archive and close" did beyond the archive: the outcome, an i18n key saying why it
// is still open (empty when closed or not running), and the node's own words when it gave any.
type CloseResult struct {
	outcome, reasonKey, detail string
	session                    string
}

func Closed(session string) CloseResult { return CloseResult{outcome: CloseClosed, session: session} }
func Refused() CloseResult              { return CloseResult{outcome: CloseRefused} }

// NewCloseResult constructs a CloseResult from its outcome, optional i18n reason key, and optional node detail.
func NewCloseResult(outcome, reasonKey, detail string) CloseResult {
	return CloseResult{outcome: outcome, reasonKey: reasonKey, detail: detail}
}

func (r CloseResult) Closed() bool      { return r.outcome == CloseClosed }
func (r CloseResult) Outcome() string   { return r.outcome }
func (r CloseResult) ReasonKey() string { return r.reasonKey }
func (r CloseResult) Detail() string    { return r.detail }

// ArchiveAndClose archives machine mid's session sid and closes its agent on its computer. The error is a
// refusal (nothing changed: unknown, assistant, busy) or a storage failure (nothing changed either); with no error the
// session is archived and the result says whether its agent was closed.
func (svc *Owner) ArchiveAndClose(ctx context.Context, mid, sid string) (CloseResult, error) {
	look, cancel := context.WithTimeout(ctx, Timeout)
	row, err := svc.agentArchiveTarget(look, mid, sid)
	cancel()
	if err != nil {
		return CloseResult{}, err
	}
	if archiveread.CloseBusy(row) {
		return CloseResult{}, Refuse(http.StatusConflict, "agent_busy", i18n.ErrEnglish("hub-agent_archives."+archiveread.BusyRefusalKey(row, true)))
	}
	if row, err = svc.Set(ctx, row.MachineID, row.SessionID, true); err != nil {
		return CloseResult{}, err
	}
	res := svc.RetireGuarded(ctx, row)
	res.session = archiveread.SessionIDOf(row)
	if res.Closed() {
		// What the agent wrote while it was closed must not bring the session back (archiveread.Record.activeAfter).
		if _, err := svc.CompleteClose(ctx, row, time.Now().UTC(), true); err != nil {
			svc.host.Logf("agent archive %s/%s: note close: %v", row.MachineID, row.SessionID, err)
			// The terminal is gone even when its secondary metadata could not be saved. Recheck the generation before
			// preserving the immediate retry, so a newer restore cannot be overwritten after a read/lock failure too.
			svc.RetryNativeArchiveClosed(ctx, row)
		}
		if !row.Assistant && row.Cwd != "" {
			svc.reclaimOnArchiveAsync(ctx, row.MachineID, res.session, row.Cwd)
		}
	}
	return res, nil
}

// retireActivityGuard carries the session activity version and pane observed before a guarded idle close so the node
// rejects concurrent activity version or pane changes before closing the terminal.
// Guard carries the session activity version and pane observed before an idle close. Its fields stay private: only
// the idle owner constructs one through ActivityGuard and only this package reads them.
type Guard struct {
	enabled   bool
	rev       int64
	hasRev    bool
	updatedAt time.Time
	pane      string
}

// ActivityGuard returns the fail-closed guard for a live session observed before an idle close.
func ActivityGuard(rev int64, hasRev bool, updatedAt time.Time, pane string) Guard {
	return Guard{enabled: true, rev: rev, hasRev: hasRev, updatedAt: updatedAt, pane: pane}
}

type sessionRetireParams struct {
	Session           wireids.SessionID `json:"session_id"`
	CloseTerminal     bool              `json:"close_terminal,omitempty"`
	AfterExit         bool              `json:"after_exit,omitempty"`
	ExpectedRev       int64             `json:"expected_rev,omitempty"`
	HasExpectedRev    bool              `json:"has_expected_rev,omitempty"`
	ExpectedUpdatedAt time.Time         `json:"expected_updated_at,omitzero"`
	ExpectedPane      string            `json:"expected_pane_id,omitempty"`
}

// retireArchived closes the archived session's agent through its node. A runtime with a declared close capability
// uses session.close; a terminal agent uses session.retire; guarded idle closes use session.retire_guarded and fail
// closed on older nodes or unconfirmed responses without degrading to unguarded close.
// RetireGuarded closes the archived session through its node, failing closed for a guarded idle close.
func (svc *Owner) RetireGuarded(ctx context.Context, row proto.Session, guards ...Guard) CloseResult {
	if row.Status == proto.StatusOffline {
		return CloseResult{outcome: CloseNotRunning}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CloseTimeout)
	defer cancel()
	var out struct {
		Closed        bool `json:"closed"`
		GuardVerified bool `json:"guard_verified"`
	}
	guarded := len(guards) > 0 && guards[0].enabled
	runtimeClose := row.Capabilities != nil && row.Capabilities.Close != nil && *row.Capabilities.Close
	if guarded && runtimeClose {
		return CloseResult{
			outcome:   CloseRefused,
			reasonKey: "hub-agent_archives.close_engine",
			detail:    "guarded idle close is not supported for runtime close",
		}
	}
	method := "session.retire"
	if guarded {
		method = "session.retire_guarded"
	} else if runtimeClose {
		method = "session.close"
	}
	// close_terminal: the user asked to close it (a node before #4754 closes it anyway).
	// For an explicit Archive and close (unguarded, terminal-backed), also pass after_exit so a pane whose Agent
	// exited between list and retire is still reclaimed instead of left stranded at its shell.
	params := sessionRetireParams{
		Session:       wireids.SessionID(row.SessionID),
		CloseTerminal: !runtimeClose,
		AfterExit:     !guarded && !runtimeClose,
	}
	if guarded {
		g := guards[0]
		params.ExpectedRev = g.rev
		params.HasExpectedRev = g.hasRev
		params.ExpectedUpdatedAt = g.updatedAt
		params.ExpectedPane = g.pane
	}
	err := svc.host.Call(ctx, row.MachineID, method, params, &out)
	var re *rpc.Error
	switch {
	case err == nil && guarded && !out.GuardVerified:
		return CloseResult{
			outcome:   CloseRefused,
			reasonKey: "hub-agent_archives.close_node_old",
			detail:    "node did not confirm guarded retire verification",
		}
	case err == nil && (runtimeClose || out.Closed):
		svc.host.Logf("agent archive %s/%s: closed its agent", row.MachineID, row.SessionID)
		return CloseResult{outcome: CloseClosed}
	case err == nil:
		return CloseResult{outcome: CloseNotRunning}
	case errors.As(err, &re) && re.Code == "not_retirable":
		why := strings.TrimSpace(re.Message)
		return CloseResult{outcome: CloseRefused, reasonKey: archiveread.RetireRefusalKey(why), detail: why}
	case errors.Is(err, assistantwire.ErrNoDevice) || apierr.NodeCode(err) == "node_unreachable":
		return CloseResult{outcome: CloseOffline, reasonKey: "hub-agent_archives.close_offline"}
	case archiveread.IsUnknownNodeMethod(err, method):
		detail := err.Error()
		if errors.As(err, &re) && strings.TrimSpace(re.Message) != "" {
			detail = re.Message
		}
		// a node from before session.retire or session.retire_guarded ("unknown method"): refuse fail-closed
		return CloseResult{outcome: CloseRefused, reasonKey: "hub-agent_archives.close_node_old", detail: detail}
	default:
		svc.host.Logf("agent archive %s/%s: close: %v", row.MachineID, row.SessionID, err)
		return CloseResult{outcome: CloseFailed, reasonKey: "hub-agent_archives.close_failed", detail: err.Error()}
	}
}

// CompleteClose marks the generation that started a close closed at `at`. It returns the archive read marker
// for the completion's publish, or zero when a restore/re-archive won and there is nothing to publish. When
// retryNative is set, the native retry is emitted under the archive gate only after this generation's close metadata
// is saved.
func (svc *Owner) CompleteClose(ctx context.Context, s proto.Session, at time.Time, retryNative bool) (uint64, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return 0, err
	}
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		b.unlock()
		return 0, err
	}
	sid := archiveread.SessionIDOf(s) // where RecordAt kept it
	key := archiveread.RuntimeListID(s.MachineID, sid)
	rec, ok := b.records[key]
	if !ok || !rec.Archived || s.ArchiveChangedAt == nil || !rec.ChangedAt.Equal(*s.ArchiveChangedAt) {
		b.unlock()
		return 0, nil
	}
	if err := b.snapshot.Close(ctx, svc.host.Store(), SettingKey, b.records, key, at, &b.writes); err != nil {
		b.unlock()
		return 0, err
	}
	if retryNative && !rec.PersonaOnly() && !idleclose.RequiresRetirementToken(rec.Session.Expand(), rec.Source) { // an automatic archive leaves the tool alone (#25036)
		svc.native.Wanted(proto.Session{MachineID: s.MachineID, SessionID: sid}, true) // its terminal is gone: the tool's archive goes through now
	}
	writes := b.writes.Load()
	b.unlock()
	svc.host.EndDepartedCodexQuestions(s.MachineID)
	svc.host.MarkRead(ctx, s)
	return writes, nil
}

// retryNativeArchiveClosed preserves the immediate retry after a close metadata error only if the close's generation
// is still current. In particular, a read failure after a newer restore must not put back the old native archive wish.
// RetryNativeArchiveClosed preserves the immediate native retry only for the same close generation.
func (svc *Owner) RetryNativeArchiveClosed(ctx context.Context, s proto.Session) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), Timeout)
	defer cancel()
	b := &svc.ledger
	if err := b.lock(ctx); err != nil {
		return
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return
	}
	sid := archiveread.SessionIDOf(s)
	rec, ok := b.records[archiveread.RuntimeListID(s.MachineID, sid)]
	if !ok || !rec.Archived || s.ArchiveChangedAt == nil || !rec.ChangedAt.Equal(*s.ArchiveChangedAt) || rec.PersonaOnly() || idleclose.RequiresRetirementToken(rec.Session.Expand(), rec.Source) {
		return
	}
	svc.native.Wanted(proto.Session{MachineID: s.MachineID, SessionID: sid}, true)
}

// archiveAndCloseHTTP is POST /api/v1/sessions/{mid}/{sid}/archive?close=1: 200 once archived, with what the close
// did; refusals and storage failures are answered as a plain archive answers them.
func (svc *Owner) archiveAndCloseHTTP(w http.ResponseWriter, r *http.Request, mid string) {
	ctx := idleclose.WithArchiveSource(r.Context(), idleclose.RequestArchiveSource(r, proto.ArchiveSourceUser, proto.ArchiveActionArchiveClose, textfmt.Clip))
	res, err := svc.ArchiveAndClose(ctx, mid, r.PathValue("sid"))
	if err != nil {
		svc.WriteError(w, err)
		return
	}
	closeBody := map[string]any{"closed": res.Closed(), "outcome": res.outcome}
	if res.reasonKey != "" {
		closeBody["reason"] = i18n.T(i18n.OfWriter(w), res.reasonKey)
	}
	if res.detail != "" {
		closeBody["detail"] = res.detail
	}
	if m, ok := svc.host.Machine(mid); ok {
		mid = m
	}
	apierr.WriteJSON(w, map[string]any{"ok": true, "archived": true, "close": closeBody,
		"native": svc.native.Awaited(r.Context(), mid, cmp.Or(res.session, r.PathValue("sid")))})
}

// PersistRetired saves a stopped agent and can retry its close metadata at the original generation.
func (s *Owner) PersistRetired(ctx context.Context, machineID string, c proto.Session, label string, changedAt time.Time) (time.Time, error) {
	c.MachineID = machineID
	if changedAt.IsZero() {
		var aerr error
		changedAt, aerr = s.RecordAt(ctx, c, true)
		if aerr != nil {
			s.host.Logf("%s %s/%s: archive: %v", label, machineID, textfmt.Short(c.SessionID), aerr)
			return time.Time{}, aerr
		}
	}
	c.ArchiveChangedAt = archiveread.ChangedAt(changedAt)
	pm, cerr := s.CompleteClose(ctx, c, time.Now().UTC(), false)
	if cerr != nil {
		s.host.Logf("%s %s/%s: archive close reason: %v", label, machineID, textfmt.Short(c.SessionID), cerr)
		s.host.PublishListAtArchiveMark(machineID)
		return changedAt, cerr
	}
	if pm != 0 {
		s.host.PublishListAtArchiveMark(machineID, pm)
	}
	return changedAt, nil
}

func (s *Owner) PersistAutomatic(ctx context.Context, machineID string, c proto.Session, tool string, changedAt time.Time) (time.Time, error) {
	actx := idleclose.WithArchiveSource(ctx, &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed, Action: proto.ArchiveActionAutoClosed, Tool: textfmt.FirstNonEmpty(tool, "auto_close")})
	return s.PersistRetired(actx, machineID, c, "auto-closed agent", changedAt)
}
