package sessionlist

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
)

// workingRowDropLog throttles the "a working row was dropped" line to one per conversation a minute (session id -> last log).
var workingRowDropLog sync.Map

// LiveRows holds this pass's pane observations and their CLI-specific renderers.
type LiveRows interface {
	Prepare(string, host.Agent, bool)
	Start(time.Time)
	Row(context.Context, int) (row proto.Session, id, covers, dialog string)
	Prune()
	LinkedCursorPanes() map[string]string
}

type Presentation[P any] interface {
	AssistantSessionsIn(P) []proto.Session
	MarkStoppedIn(*proto.Session, P)
}

type RuntimeRows[P any] interface {
	BoundQuietAgyAssistantsIn([]proto.Session, time.Time, P) []proto.Session
	HiddenRuntime(*proto.Session, P) bool
	AgyClaimedByRuntime(*proto.Session, map[string]runtimewire.AgyClaim, map[string]runtimewire.AgyCompanionRow, P) bool
	RuntimeTranscript(*proto.Session, []proto.Session, time.Time, P, *Coverage)
	Origins
}
type ClaudeRows[P any] interface {
	Offline() Offline
	OutsideRows([]proto.Session, map[string]bool, map[string]bool, P) []proto.Session
}
type TraeRows[P any] interface {
	TraexRefreshHistory(string)
	TraexSessionsIn(map[string]bool, P) []proto.Session
}
type CodexRows[P any] interface {
	CodexSessionsIn(map[string]bool, P) []proto.Session
	CodexAssistantsAtRestIn(map[string]bool, P) []proto.Session
}

type OmpRows interface {
	OmpOfflineRows(map[string]bool) []proto.Session
}

// Merge is the one ordering of session sources. Each source sees only the rows
// already covered when it runs. The Codex source may also fill a runtime row.
func Merge[P any](ctx context.Context, pass *Round, facts P, agents map[string]host.Agent, onList map[string]bool, endedTraex []string,
	pub Publisher, policy *Book, home string,
	live LiveRows, starts func(map[string]bool) []proto.Session, switches *switchflow.Book,
	runtime RuntimeRows[P], project Presentation[P], decorate func(*proto.Session, P), claude ClaudeRows[P], trae TraeRows[P], codex CodexRows[P], omp OmpRows,
	restart Restart, cursorSource *cursor.Local, settled *nodeassistant.SettledCompactions) ([]proto.Session, map[string]runtimewire.AgyClaim) {
	inventory, logger, runtimes := pub.inventory, pub.logger, pub.runtimes
	if pass != nil {
		pass.agentKinds = make(map[string]string, len(agents))
	}
	// One slice for the whole list, sized from the last one, filtered where it is (#2826): grown from nil and copied again
	// into the rows kept, with the runtimes' rows in a third, a list of 300 rows (1,520 bytes each) took about 4.8 MB.
	size := int(inventory.Rows())
	out := make([]proto.Session, 0, size+4) // room for a few new sessions; more regrow it once
	seen := make(map[string]bool, size)
	dialogs := map[string]bool{} // panes whose screens are read for a dialog

	// In id order, not the map's: the list is sorted by UpdatedAt with a stable sort, and rows that tie on it (live panes
	// with no transcript yet all have none) came out in a new order on every pass, each one a whole new list for the hub.

	for _, id := range slices.Sorted(maps.Keys(agents)) {
		live.Prepare(id, agents[id], onList[id])
		if pass != nil {
			pass.agentKinds[id] = agents[id].Agent
		}
	}
	now := time.Now()
	live.Start(now)
	for i := range len(agents) {
		s, id, covers, watched := live.Row(ctx, i)
		out = append(out, s)
		seen[id] = true
		if covers != "" {
			seen[covers] = true
		}
		if watched != "" {
			dialogs[watched] = true
		}
	}

	for _, s := range starts(seen) { // starting.go
		decorate(&s, facts)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	for _, s := range switches.Listed(seen) { // an agent moving to another launcher, between its two (sessionexec/switchflow/book.go)
		decorate(&s, facts)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	// Runtimes (runtimes.go): listed as they say, appended straight into the list and dropped there when already seen.
	from := len(out)
	if pass != nil {
		out, pass.runtimeSnap = runtimes.AppendSessionsWithState(out)
	} else {
		out = runtimes.AppendSessions(out)
	}
	out = out[:from+len(runtime.BoundQuietAgyAssistantsIn(out[from:], now, facts))] // filtered in place (agy_desktop_pids.go)
	if pass != nil {
		pass.runtimes = runtimes.CodexThreads() // conversations that are Codex threads here: listed once (runtimecodex.go)
	}
	agyClaims := runtimes.AgyConversations() // conversations that are Antigravity CLI runs here: listed once (runtimeagy.go)
	var agyCompanion map[string]runtimewire.AgyCompanionRow
	if len(agyClaims) > 0 {
		agyCompanion = runtimes.AgyCompanionRows()
	}
	peak := len(out)
	j := from
	coverage := Coverage{rows: out[from:], seen: seen, origins: runtime, runtimes: runtimes}
	for i := from; i < len(out); i++ {
		s := &out[i]
		if runtime.HiddenRuntime(s, facts) {
			continue
		}
		if seen[s.SessionID] {
			continue
		}
		if runtime.AgyClaimedByRuntime(s, agyClaims, agyCompanion, facts) {
			seen[s.SessionID] = true
			continue
		}
		// A conversation in a Claude transcript here (runtimetranscript.go): what it says, and its own row goes. Under
		// an id of its own, the ids it went by go too, named on the row for the manager's archive (runtimeunlisted.go).
		runtime.RuntimeTranscript(s, out[from:], now, facts, &coverage)
		seen[s.SessionID] = true
		if j != i {
			out[j] = *s
		}
		j++
	}
	clear(out[j:])
	out = out[:j]
	for _, s := range project.AssistantSessionsIn(facts) {
		if !seen[s.SessionID] {
			out = append(out, s)
			seen[s.SessionID] = true
		} else if s.Status == proto.StatusWorking && logger != nil { // a live process' working row hid behind an earlier same-id row (#31323)
			if last, ok := workingRowDropLog.Load(s.SessionID); !ok || time.Since(last.(time.Time)) > time.Minute {
				workingRowDropLog.Store(s.SessionID, time.Now())
				logger.Printf("sessions: %s: a working assistant row was dropped: an earlier row already carries this id", s.SessionID)
			}
		}
	}
	for _, s := range claude.OutsideRows(out, seen, dialogs, facts) { // claudes outside Persona's panes (claudebg.go)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	for _, id := range endedTraex {
		if !seen[id] {
			trae.TraexRefreshHistory(id)
		}
	}
	for _, s := range trae.TraexSessionsIn(seen, facts) {
		out = append(out, s)
		seen[s.SessionID] = true
	}
	policy.ForgetDialogs(dialogs) // after every row that reads a pane's dialog, the tmux claudes' too
	live.Prune()
	if pass != nil && len(pass.runtimes) > 0 {
		pass.runtimeRows = make(map[string]*proto.Session, len(pass.runtimes))
		for i := from; i < j; i++ {
			pass.runtimeRows[out[i].SessionID] = &out[i]
		}
	}
	codexRows := codex.CodexSessionsIn(seen, facts)
	if pass != nil {
		pass.runtimeRows = nil
	}
	out = append(out, codexRows...)
	for _, s := range codex.CodexAssistantsAtRestIn(seen, facts) {
		out = append(out, s)
		seen[s.SessionID] = true
	}
	from = len(out)
	out = claude.Offline().AppendOffline(out, seen)
	restart.coverOffline(out[from:], seen)
	// omp's stopped sessions (omp_history.go)
	out = append(out, omp.OmpOfflineRows(seen)...)
	// Cursor CLI's conversations, once Cursor is on for this computer (cursor_history.go); a running companion's rows
	// and the ones a Cursor pane runs are seen already.
	cursorSource.SetLinkedPanes(live.LinkedCursorPanes())
	out = append(out, cursorSource.OfflineRows(home, seen)...)
	for i := from; i < len(out); i++ {
		decorate(&out[i], facts)
		project.MarkStoppedIn(&out[i], facts) // read-only (stopped.go, #4754)
	}
	// Fileless compaction-done snapshots are the last-resort rows: the first-turn overflow heal removed the only
	// JSONL and started no replacement process, so at settle time no real source has a row for the id and the
	// snapshot publishes the settled Compaction=Done state (attached from the session record by decorateIn) so clients waiting
	// on the compaction receive done and can resend. It is appended only AFTER every real source — live panes and
	// agents, starting/switching rows, runtimes, assistant rows, external Claude processes, TRAE/Codex rows and the
	// offline JSONL scan — has run and marked its ids seen. If a real transcript or process reappears for the id
	// inside the 30-minute TTL (a resend wrote a fresh JSONL and the process exited), that real row wins with its
	// status, last reply and revision; inserting the idle snapshot first would mark the id seen and shadow the real
	// offline record's state, reply and version (#24951).
	for _, s := range settled.Rows(now) {
		if seen[s.SessionID] {
			continue
		}
		decorate(&s, facts)
		out = append(out, s)
		seen[s.SessionID] = true
	}
	inventory.SetRows(int32(max(peak, len(out))))

	return out, agyClaims
}

type Origins interface {
	AliasesOf(string, string, []string, func(string) bool) []string
}

// Coverage accounts for the local transcript and all of a conversation's earlier ids before applying runtime controls.
type Coverage struct {
	rows         []proto.Session
	seen, rowIDs map[string]bool
	runtimes     *runtimeowner.Directory
	origins      Origins
}

func (c *Coverage) Cover(s *proto.Session, t string) {
	if t != "" {
		c.seen[t] = true
		if t != s.SessionID {
			if c.rowIDs == nil {
				c.rowIDs = make(map[string]bool, len(c.rows))
				for k := range c.rows {
					c.rowIDs[c.rows[k].SessionID] = true
				}
			}
			aliases := c.origins.AliasesOf(s.SessionID, t, c.runtimes.EarlierOf(s.SessionID), func(id string) bool { return c.rowIDs[id] })
			for _, a := range aliases {
				c.seen[a] = true
			}
			s.SetAliases(aliases)
		}
	}
}

// Only live observations can rule out an interruption. Claim the offline
// identifiers afterwards so a settled compaction cannot replace a real row.
func (restart Restart) coverOffline(rows []proto.Session, seen map[string]bool) {
	restart.MarkInterrupted(rows, seen)
	for _, row := range rows {
		seen[row.SessionID] = true
	}
}
