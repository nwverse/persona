// Package conversationhistory extends the assistant.conversations read with the node's full session-history
// window (runtime coverage audit B4, wave 1). The root assistant package's live inventory is bounded by the
// node's 7-day / 100-quiet-conversation offline caps (and Codex's archived_sessions were hard-skipped), so an
// extension scanning an older period or asking for archived conversations could not see them. This package asks
// each assistant machine's node for sessions.history with assistant:true (the node's uncapped Claude/Codex
// assistant scans and the assistant-classified rows of history-capable runtimes), merges those rows with the
// decorated live inventory by canonical machine + session id (live rows win, they carry the manager's titles and
// archive/origin marks), and applies the same window, ordering and offset pagination the RPC always had.
//
// The package is pure orchestration over injected callbacks so the root package's line ratchet stays closed: no
// new state or Service field lives here.
//
//persona:layer library
package conversationhistory

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
)

// LiveWindow mirrors the node's offlineWindow (server/internal/node/sessions_offline.go): the live assistant
// list guarantees only the last seven days of quiet conversations (plus the newest maxAssistantOffline=100 and
// the kept sessions). A since older than that, or any request for archived records, needs the history scan.
const LiveWindow = 7 * 24 * time.Hour

// maxHistoryPages bounds how many cursor pages one machine's assistant history is read for one RPC.
const maxHistoryPages = 20

// DefaultOrigin is what the wire reports when neither the session nor the manager's origin book knows the
// origin (the root RPC used the same OriginUser constant, "user").
const DefaultOrigin = "user"

// CallFunc is the assistant Service's node call (Service.call), injected to keep this package independent of
// the root package.
type CallFunc func(ctx context.Context, machine, method string, params, out any) error

// Options are the request window, the machines to scan and the root-provided evidence callbacks.
type Options struct {
	Since           time.Time
	Until           time.Time
	IncludeArchived bool
	Limit           int
	Offset          int
	Main            string
	// Machines are the assistant's own machine and its assistant machines, as ownConversations iterates them.
	Machines []string
	// Canonical maps a machine id to its canonical form for dedup keys (Service.canonical).
	Canonical func(machine string) string
	Call      CallFunc
	Now       func() time.Time

	// IsGuest reports a guest conversation on the machine (Service.isGuest).
	IsGuest func(ctx context.Context, machine, sessionID string) bool
	// Hidden reports a conversation the reading extension may not see (Service.extensionHidesConversation).
	Hidden func(ctx context.Context, c proto.Session) bool
	// Origins overlays the manager's rich origin book (Service.conversationOrigins).
	Origins func(sessionID string) (origin string, ok bool)
	// StartedAt returns when the manager knows the conversation began (Service.titleOf's started time).
	StartedAt func(sessionID string) (time.Time, bool)
}

// Result is the paged assistant.conversations answer.
type Result struct {
	Items      []assistantwire.AssistantConversation
	Total      int
	NextOffset *int
}

// NeedsScan reports whether the request can reach beyond the live inventory's guarantees.
func NeedsScan(since time.Time, includeArchived bool, now time.Time) bool {
	if includeArchived {
		return true // the live Codex assistant scan hard-skips archived_sessions
	}
	if now.IsZero() {
		now = time.Now()
	}
	return since.Before(now.Add(-LiveWindow))
}

// Run merges the live list with the node history window when needed and returns the paged wire result. The live
// slice is never modified.
func Run(ctx context.Context, o Options, live []proto.Session) Result {
	merged := make([]proto.Session, 0, len(live))
	merged = append(merged, live...)
	canon := o.Canonical
	if canon == nil {
		canon = func(m string) string { return m }
	}
	seen := make(map[string]bool, len(merged))
	keyOf := func(machine, id string) string { return canon(machine) + "\x00" + id }
	for _, c := range merged {
		seen[keyOf(c.MachineID, c.SessionID)] = true
	}
	if o.Call != nil && NeedsScan(o.Since, o.IncludeArchived, nowOr(o.Now)) {
		for _, machine := range o.Machines {
			rows, err := FetchMachine(ctx, o.Call, machine, o.Since, o.Until)
			if err != nil {
				// A machine's history failure must not fail the whole conversations read: the decorated live
				// list still answers, and the node marks its sources incomplete for callers that query history
				// directly. The extension retries on its daily/backfill cadence.
				continue
			}
			for _, r := range rows {
				c := r.Session
				c.MachineID = machine
				if c.IsDeleted() {
					continue
				}
				if o.IsGuest != nil && o.IsGuest(ctx, machine, c.SessionID) {
					continue
				}
				if o.Hidden != nil && o.Hidden(ctx, c) {
					continue
				}
				key := keyOf(machine, c.SessionID)
				if seen[key] {
					continue // the decorated live row wins (titles, archive and origin marks)
				}
				seen[key] = true
				merged = append(merged, c)
			}
		}
	}
	return Page(o, merged)
}

// FetchMachine pages one machine's assistant history (sessions.history with assistant:true) until the cursor is
// exhausted or maxHistoryPages is reached.
func FetchMachine(ctx context.Context, call CallFunc, machine string, since, until time.Time) ([]sessionhistory.Row, error) {
	var rows []sessionhistory.Row
	cursor := ""
	for range maxHistoryPages {
		params := map[string]any{
			"since":     since.UTC().Format(time.RFC3339Nano),
			"limit":     sessionhistory.MaxLimit,
			"assistant": true,
		}
		if !until.IsZero() {
			params["until"] = until.UTC().Format(time.RFC3339Nano)
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var ans sessionhistory.Answer
		if err := call(ctx, machine, "sessions.history", params, &ans); err != nil {
			return rows, err
		}
		rows = append(rows, ans.Rows...)
		if ans.NextCursor == "" || ans.NextCursor == cursor {
			break
		}
		cursor = ans.NextCursor
	}
	return rows, nil
}

// Page applies the conversation window filters, maps sessions to the extension wire shape, sorts newest first
// and applies offset/limit exactly as the root RPC did before the logic moved here.
func Page(o Options, list []proto.Session) Result {
	var hits []assistantwire.AssistantConversation
	for _, c := range list {
		if c.UpdatedAt.Before(o.Since) {
			continue
		}
		var started time.Time
		hasStarted := false
		if o.StartedAt != nil {
			started, hasStarted = o.StartedAt(c.SessionID)
		}
		if !o.Until.IsZero() && hasStarted && !started.IsZero() && !started.Before(o.Until) {
			continue
		}
		e := assistantwire.AssistantConversation{
			ID:       c.SessionID,
			Title:    OwnTitle(c),
			Main:     c.SessionID == o.Main,
			Archived: c.Archived,
			Origin:   c.Origin,
			Updated:  c.UpdatedAt,
		}
		if o.Origins != nil {
			if origin, ok := o.Origins(c.SessionID); ok && e.Origin == "" {
				e.Origin = origin
			}
		}
		if e.Origin == "" {
			e.Origin = DefaultOrigin // what the hub cannot tell is the user's (origins.go)
		}
		if hasStarted && !started.IsZero() {
			t := started
			e.Started = &t
		}
		hits = append(hits, e)
	}
	slices.SortStableFunc(hits, func(a, b assistantwire.AssistantConversation) int {
		return b.Updated.Compare(a.Updated)
	})
	res := Result{Items: []assistantwire.AssistantConversation{}, Total: len(hits)}
	if o.Offset < len(hits) {
		end := min(o.Offset+o.Limit, len(hits))
		res.Items = hits[o.Offset:end]
		if end < len(hits) {
			next := end
			res.NextOffset = &next
		}
	}
	return res
}

// OwnTitle is the conversation title an extension sees: the manager's own title unless it is empty, Claude
// Code's default or the directory name (the node then gives the directory's name or Claude Code's default).
func OwnTitle(c proto.Session) string {
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

func nowOr(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
