package sessionlist

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

type CodexHistory interface {
	CodexHistory(context.Context, historywire.Query, bool) ([]sessionhistory.Item[historywire.Row], error)
	CodexAssistantHistory(context.Context, historywire.Query, bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error)
}
type ClaudeHistory interface {
	ClaudeHistory(context.Context, historywire.Query, bool) ([]sessionhistory.Item[historywire.Row], error)
	ClaudeAssistantHistory(context.Context, historywire.Query, bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState, error)
}
type TraexHistory interface {
	TraexHistory(historywire.Query, bool) []sessionhistory.Item[historywire.Row]
}
type CursorHistory interface {
	CursorHistory(historywire.Query, bool, map[string]bool) []sessionhistory.Item[historywire.Row]
}
type OmpHistory interface {
	OmpHistory(historywire.Query, bool, map[string]bool) []sessionhistory.Item[historywire.Row]
}
type RuntimeHistory interface {
	NormalizeRuntimeRowsWithForkDenied(*runtimeowner.Conn, []proto.Session, func(string, string) string, map[string]bool) ([]proto.Session, runtimeowner.RowNotes)
}
type RuntimeAssistants interface {
	Carries(string) bool
}
type History struct {
	gate
	cursor     *cursor.Local
	srcCodex   CodexHistory
	srcClaude  ClaudeHistory
	srcTraex   TraexHistory
	srcCursor  CursorHistory
	srcOmp     OmpHistory
	runtime    RuntimeHistory
	assistants RuntimeAssistants
	blocked    func(string, string) bool
}

func (p Publisher) History(c *cursor.Local, codex CodexHistory, claude ClaudeHistory, traex TraexHistory, cursor CursorHistory, omp OmpHistory, runtime RuntimeHistory, assistants RuntimeAssistants, blocked func(string, string) bool) History {
	return History{p.gate, c, codex, claude, traex, cursor, omp, runtime, assistants, blocked}
}

// Sessions active in a time window, archived, finished and offline ones too (sessions.history; docs/protocol/protocol.md
// "Session history"). The live list keeps only the recent: Claude transcripts of the last 7 days (the 80 newest),
// Codex rollouts of the last 14, and what each runtime chooses to push (the SDK's rt.recent: 7 days, 80). An
// extension reading the user's past sessions sees nothing older that way, so this lists by the window instead: the
// node reads its own Claude Code and Codex records with no age or count limit, and asks every runtime that declares
// caps.history. History rows are only read: they never enter the live list.

// runtimeHistoryTimeout bounds one runtime's answer to one sessions.history page.
const runtimeHistoryTimeout = 30 * time.Second

// Page answers sessions.history: one page of every source's sessions in the window (or of the one source
// asked), merged newest first, and how each source answered.
func (n History) Page(ctx context.Context, raw json.RawMessage) (historywire.Answer, error) {
	p, err := sessionexec.ParseHistoryParams(raw)
	if err != nil {
		return historywire.Answer{}, err
	}
	q, err := historywire.Parse(p.Since, p.Until, p.Cursor, p.Limit, time.Now())
	if err != nil {
		return historywire.Answer{}, err
	}
	if !sessionexec.ValidHistorySource(p.Source) {
		return historywire.Answer{}, sessionexec.UnknownHistorySourceError(p.Source)
	}
	after := historyread.CursorKey(q)
	wants := func(source string) bool { return p.Source == "" || p.Source == source }
	if err := n.AwaitConfig(ctx); err != nil {
		return historywire.Answer{}, err
	}
	ownedOnly := n.personaStartedSessionsOnly.Load()
	// History is one-shot, unlike the live list which publishes again when the launch state arrives. Wait for the
	// initial copy even without the Persona-only filter: the rows assembled below restore their origin from it.
	if err := n.state.Loaded(ctx); err != nil {
		return historywire.Answer{}, err
	}
	linkedCursor := n.cursor.LinkedPanes()
	exclude := func(s *proto.Session) bool {
		return linkedCursor[s.SessionID] || (ownedOnly && !n.StartedByPersona(s)) || n.blocked(s.SessionID, s.Cwd)
	}
	if p.Assistant {
		return n.assistantPage(ctx, q, after, ownedOnly, exclude)
	}
	var sources []historywire.SourceState
	var parts []sessionhistory.Part[historywire.Row]
	local := func(source string, items []sessionhistory.Item[historywire.Row]) {
		parts = append(parts, sessionhistory.After(items, after))
		sources = append(sources, historywire.SourceState{Source: source, Honored: true, Complete: true})
	}
	if wants(historywire.SourceClaude) {
		if items, err := n.srcClaude.ClaudeHistory(ctx, q, ownedOnly); err != nil {
			return historywire.Answer{}, err
		} else {
			local(historywire.SourceClaude, items)
		}
	}
	if wants(historywire.SourceCodex) {
		if items, err := n.srcCodex.CodexHistory(ctx, q, ownedOnly); err != nil {
			return historywire.Answer{}, err
		} else {
			local(historywire.SourceCodex, items)
		}
	}
	if wants(historywire.SourceRuntime) && n.runtimes != nil {
		asked := slices.DeleteFunc(n.runtimes.Ready(), func(h *runtimeowner.Conn) bool { return p.Runtime != "" && p.Runtime != h.ID() })
		read, states := n.runtimesHistory(ctx, asked, q, exclude, nil)
		parts, sources = append(parts, read...), append(sources, states...)
	}
	// The connected omp extension runs as an omp-<pid> runtime and already serves its full catalog through
	// listHistory; the built-in omp disk scan covers stopped sessions with no extension connection. Dedup by id so
	// the same file is not listed twice when both sources answer.
	runtimeHistoryIDs := map[string]bool{}
	for _, part := range parts {
		for _, it := range part.Items {
			if it.V.Source == historywire.SourceRuntime {
				runtimeHistoryIDs[it.V.Session.SessionID] = true
			}
		}
	}
	if wants(sessionexec.HistorySourceTraex) {
		local(sessionexec.HistorySourceTraex, n.srcTraex.TraexHistory(q, ownedOnly))
	}
	if wants(sessionexec.HistorySourceOmp) {
		local(sessionexec.HistorySourceOmp, n.srcOmp.OmpHistory(q, ownedOnly, runtimeHistoryIDs))
	}
	if wants(sessionexec.HistorySourceCursor) && n.cursor.HistoryEnabled() {
		local(sessionexec.HistorySourceCursor, n.srcCursor.CursorHistory(q, ownedOnly, runtimeHistoryIDs))
	}
	ans := historyread.Answer(parts, sources, q.Limit)
	return sessionexec.FinalizeHistoryAnswer(ans), nil
}

// HistoryItem is the shared assembly point for the node's own history rows. It restores launch provenance before the
// row enters a page, so ended and archived sessions use the live Persona-only filter's ownership decision instead
// of defaulting to false.
func (n Publisher) HistoryItem(r historywire.Row) sessionhistory.Item[historywire.Row] {
	n.restoreHistoryOrigin(&r.Session)
	return sessionhistory.NewItem(sessionhistory.NewKey(r.At().UnixMilli(), r.NodeKey()), r)
}

// restoreHistoryOrigin applies the live Persona-only filter's launch-origin decision without recomputing a history
// row's ordering key. Normalizing a runtime row can fill UpdatedAt with the current time, which must not move a row
// that only had started_at out of its requested window.
func (n gate) restoreHistoryOrigin(s *proto.Session) {
	s.StartedByPersona = n.StartedByPersona(s)
}

// runtimesHistory asks the runtimes for the page side by side, so it waits for the slowest and not for their sum.
func (n History) runtimesHistory(ctx context.Context, asked []*runtimeowner.Conn, q historywire.Query, exclude, keep func(*proto.Session) bool) ([]sessionhistory.Part[historywire.Row], []historywire.SourceState) {
	return historyread.SideBySide(asked, func(h *runtimeowner.Conn) (sessionhistory.Part[historywire.Row], historywire.SourceState) {
		return n.RuntimePage(ctx, h, q, exclude, keep)
	})
}

// RuntimePage asks one runtime for the page: not at all when it does not declare caps.history. A session the live
// list would exclude is dropped before paging, so a page stays full. keep, when non-nil, further filters the
// normalized rows (the assistant history window keeps only assistant conversations); the raw row's assistant mark
// is restored before keep runs.
func (n History) RuntimePage(ctx context.Context, h *runtimeowner.Conn, q historywire.Query, exclude func(*proto.Session) bool, keep func(*proto.Session) bool) (sessionhistory.Part[historywire.Row], historywire.SourceState) {
	at := h.Facts()
	hello := at.Hello()
	id, supported := hello.Runtime, hello.Caps.History
	var empty sessionhistory.Part[historywire.Row]
	state := historywire.SourceState{Source: historywire.SourceRuntime, Runtime: id}
	if !supported {
		state.Reason = historywire.ReasonUnsupported
		return empty, state
	}
	fetch := func(ctx context.Context, sub historywire.Query, cursor string) (historyread.Page[historywire.Row], error) {
		cctx, cancel := context.WithTimeout(ctx, runtimeHistoryTimeout)
		defer cancel()
		var res struct {
			Rows       []json.RawMessage `json:"rows"`
			NextCursor string            `json:"next_cursor"`
			Complete   bool              `json:"complete"`
		}
		if err := h.Peer().Call(cctx, "sessions.history", sub.Params(cursor), &res); err != nil {
			return historyread.Page[historywire.Row]{}, err
		}
		page := historyread.NewPage[historywire.Row](res.NextCursor, res.Complete)
		// Keyed by the runtime's own ids and times, before normalizing: its order goes by them. A deleted session is
		// in no history; a row that does not read is dropped, as a list drops it.
		rows := map[string]historywire.Row{}
		var sessions []proto.Session
		for _, raw := range res.Rows {
			r, deleted, err := historywire.RuntimeRow(raw)
			if err != nil || deleted || r.Session.SessionID == "" {
				continue
			}
			r.Session.PaneID = "" // a pane is the live list's (runtimes_events.go), never a past session's
			r.Source, r.Runtime = historywire.SourceRuntime, id
			if _, dup := rows[r.Session.SessionID]; dup {
				continue
			}
			rows[r.Session.SessionID] = r
			sessions = append(sessions, r.Session)
		}
		// This snapshot can predate the live list, so only its own text belongs in the page.
		preview := func(_ string, text string) string { return transcript.WithoutBotmuxSentinel(text) }
		listed, notes := n.runtime.NormalizeRuntimeRowsWithForkDenied(h, sessions, preview, nil)
		h.Note(notes)
		for _, s := range listed {
			r := rows[s.SessionID]
			key := sessionhistory.NewKey(r.At().UnixMilli(), r.NodeKey())
			page.Reach(key) // even a filtered row advances the page
			if exclude(&s) {
				continue
			}
			s.Archived = r.Session.Archived
			if keep != nil {
				s.Assistant = r.Session.Assistant
				if !keep(&s) {
					continue
				}
			}
			r.Session = s
			n.restoreHistoryOrigin(&r.Session)
			page.Add(key, r)
		}
		return page, nil
	}
	part, complete, err := historyread.Collect(ctx, fetch, q)
	if err != nil {
		state.Reason = historywire.ReasonFailed
		return empty, state
	}
	state.Honored, state.Complete = true, complete
	return part, state
}

// assistantRuntimesTimeout bounds what the runtimes together add to one assistant page. It ends before the caller that
// waits least (20 s, durablehistory's quietScanTimeout): a stuck runtime costs its own rows, not the whole page.
const assistantRuntimesTimeout = 12 * time.Second

// assistantPage answers sessions.history with assistant:true across Claude, Codex and history runtimes.
func (n History) assistantPage(ctx context.Context, q historywire.Query, after *sessionhistory.Key, ownedOnly bool, exclude func(*proto.Session) bool) (historywire.Answer, error) {
	claudeItems, claudeState, err := n.srcClaude.ClaudeAssistantHistory(ctx, q, ownedOnly)
	if err != nil {
		return historywire.Answer{}, err
	}
	codexItems, codexState, err := n.srcCodex.CodexAssistantHistory(ctx, q, ownedOnly)
	if err != nil {
		return historywire.Answer{}, err
	}
	parts := []sessionhistory.Part[historywire.Row]{sessionhistory.After(claudeItems, after), sessionhistory.After(codexItems, after)}
	sources := []historywire.SourceState{claudeState, codexState}
	if n.runtimes != nil {
		ctx, cancel := context.WithTimeout(ctx, assistantRuntimesTimeout)
		defer cancel()
		keep := func(s *proto.Session) bool {
			return sessionexec.AssistantHistoryRuntimeKeep(s, n.assistants.Carries)
		}
		read, states := n.runtimesHistory(ctx, n.runtimes.Ready(), q, exclude, keep)
		parts, sources = append(parts, read...), append(sources, states...)
	}
	return sessionexec.FinalizeAssistantHistoryAnswer(historyread.Answer(parts, sources, q.Limit)), nil
}
