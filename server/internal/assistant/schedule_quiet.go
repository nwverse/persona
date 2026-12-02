package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a scheduled run that has nothing to report (docs/assistant/assistant.md "Nothing to report (#20495)") ----
//
// A task often says when it is worth telling the user ("tell me only if CI fails"). Most of its runs find nothing, yet
// each still pushed its answer ("push": "every") or, with "push": "asked", left its conversation unread and read "Ran"
// in the history like a run that did report. The run is the one that knows the condition was not met, so it says so:
// it calls schedule_run_quiet with a one-line summary, inside its own round. When that turn ends normally, Persona
// sends no finished push and no channel mirror (quietTaskTurn), the conversation does not turn unread for it
// (applyQuietRunUnread), and the run stays in the history as quiet with the summary (ScheduleRun.Quiet).
//
// It never hides what the user needs: the turn must be the run's own round with nothing else come into it (roundTurn),
// end normally on an agent that reports its failures (assistantwire.QuietTaskFinish: no error, cut-off or stop), not
// wait for the user (a card, a question, a reply it asks for), and not also call notify_user, ask_user or inbox_post.
// The main conversation, a briefing and a dashboard routine are never quiet. Anything Persona cannot read or verify
// is told as ever.

const scheduleRunQuietTool = "schedule_run_quiet"

// quietSummaryMax is the longest summary a quiet run keeps in its history.
const quietSummaryMax = 300

// errNotQuietRound: the tool was called outside a scheduled run's own round.
var errNotQuietRound = errors.New("schedule_run_quiet only ends a scheduled run's own turn, and this turn is not one " +
	"(a message from the user or another conversation, or a run something else came into): answer as usual")

// quietRunCall is a scheduled run's call of schedule_run_quiet: its task, the round it was made in and its summary.
type quietRunCall struct {
	task, label, summary string
	round                time.Time
}

// quietRunBook holds the calls made in rounds under way, by conversation, and the conversations whose latest turn was
// a quiet run's, at that turn (rowAt), by conversation. Assistant conversation ids are unique, so the conversation
// alone keys them (as quietTaskConversation). mu is a leaf: nothing else is locked, and no I/O done, while it is held.
// The calls are in memory only (a manager restart loses the turn's round too, and the turn is told as ever); the
// marks are rebuilt from the run history when the schedule loads (restoreQuietRuns).
type quietRunBook struct {
	mu    sync.Mutex
	calls map[string]quietRunCall
	marks map[string]rowAt
}

// noteCall records call in session, dropping calls older than a round lasts.
func (b *quietRunBook) noteCall(session string, call quietRunCall, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls == nil {
		b.calls = map[string]quietRunCall{}
	}
	for k, c := range b.calls {
		if now.Sub(c.round) > roundTTL {
			delete(b.calls, k)
		}
	}
	b.calls[session] = call
}

// call is the latest call noted in session.
func (b *quietRunBook) call(session string) (quietRunCall, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.calls[session]
	return c, ok
}

// mark notes that session's latest turn, at row, was a quiet run's.
func (b *quietRunBook) mark(session string, row rowAt) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.marks == nil {
		b.marks = map[string]rowAt{}
	}
	b.marks[session] = row
}

// restore rebuilds the marks from the run history (oldest first): the latest run of each conversation decides, so a
// run that was not quiet ends the mark of one that was.
func (b *quietRunBook) restore(runs []ScheduleRun) {
	marks := map[string]rowAt{}
	for _, r := range runs {
		if r.SessionID == "" {
			continue
		}
		if !r.Quiet || r.QuietRev == 0 && r.QuietAt.IsZero() {
			delete(marks, r.SessionID)
			continue
		}
		marks[r.SessionID] = rowAt{rev: r.QuietRev, seen: r.QuietAt} // no words kept: textKnown false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks = marks
}

// holds: row's conversation is still at the quiet run's turn it was marked at.
func (b *quietRunBook) holds(row proto.Session) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.marks[row.SessionID]
	return ok && m.holds(row)
}

// any: some conversation is marked (the decoration's fast path).
func (b *quietRunBook) any() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.marks) > 0
}

// toolScheduleRunQuiet is schedule_run_quiet: the scheduled run whose turn this is ends with nothing to report.
func (s *Service) toolScheduleRunQuiet(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	a.Summary = oneLine(strings.TrimSpace(a.Summary))
	if a.Summary == "" || utf8.RuneCountInString(a.Summary) > quietSummaryMax {
		return "", errors.New("summary: one line saying what this run checked and found, 1-300 characters")
	}
	t, ok := s.scheduledRoundOf(ctx, machine, self)
	if !ok {
		return "", errNotQuietRound
	}
	r, ok := s.liveRound(machine, self, time.Now())
	if !ok || r.task != t.ID {
		return "", errNotQuietRound
	}
	if !t.mayEndQuiet() {
		return "", errors.New("a briefing or a dashboard routine always reports: answer as usual")
	}
	if s.mayBeMain(ctx, self) {
		return "", errors.New("a run in the main conversation is never quiet: answer briefly instead")
	}
	s.quietRuns.noteCall(self, quietRunCall{task: t.ID, label: t.label(), summary: a.Summary, round: r.at}, time.Now())
	out, err := json.Marshal(map[string]any{"quiet": true, "summary": a.Summary})
	return string(out), err
}

// mayEndQuiet: a run of t may end as nothing to report. A briefing (facts, report) always reports, and a dashboard
// routine never pushes anyway.
func (t Task) mayEndQuiet() bool { return !t.Facts && !t.Report && t.PageID == "" }

// quietRunTurn: sess's turn that just ended is a scheduled run's that called schedule_run_quiet and ended normally
// with nothing for the user (see the top of this file); the call it made. Only conversations a call was noted in are
// read, and a session that changed during the read is not judged.
func (s *Service) quietRunTurn(ctx context.Context, machine string, sess proto.Session) (quietRunCall, bool) {
	call, ok := s.quietRuns.call(sess.SessionID)
	if !ok || !sess.Assistant || !quietRunSession(sess) {
		return quietRunCall{}, false
	}
	main, known := s.knownMain(ctx)
	if !known || !assistantwire.QuietTaskFinish(sess, main) {
		return quietRunCall{}, false
	}
	items, read := s.lastTurnItems(ctx, machine, sess.SessionID)
	if !read {
		return quietRunCall{}, false
	}
	if _, turn := splitLastTurn(items); !quietRunItems(turn, call) {
		return quietRunCall{}, false
	}
	current, ok := s.session(ctx, machine, sess.SessionID)
	if !ok || current.Status != sess.Status || current.Rev != sess.Rev || !current.UpdatedAt.Equal(sess.UpdatedAt) {
		return quietRunCall{}, false
	}
	return call, true
}

// quietRunSession: the conversation, as listed, finished its turn normally (no error, cut-off or blocked work) and
// waits for nothing from the user.
func quietRunSession(sess proto.Session) bool {
	return sess.Status == proto.StatusDone && sess.State != proto.StateNeedsYou && sess.PendingInteractions == 0 &&
		!sess.AwaitsReply && assistantwire.NormalFinish(sess)
}

// quietRunItems: turn (its items, prompt first) is call's round with nothing else come into it (roundTurn), it called
// schedule_run_quiet successfully, and it told the user nothing (notify_user, ask_user, inbox_post).
func quietRunItems(turn []proto.Item, call quietRunCall) bool {
	if !roundTurn(turn, call.round, call.label) {
		return false
	}
	uses := map[string]string{}
	quiet := false
	for _, it := range turn {
		switch it.Kind {
		case proto.KindToolUse:
			uses[it.ToolUseID] = personaTool(it.ToolName)
		case proto.KindToolResult:
			name, ok := uses[it.ToolUseID]
			if !ok {
				continue
			}
			switch {
			case slices.Contains(quietRunReports, name):
				return false // the run told the user something, or asked: not quiet, even when the call failed
			case name == scheduleRunQuietTool && !it.IsError:
				quiet = true
			}
		}
	}
	return quiet
}

// quietRunReports are Persona's tools that put something in front of the user.
var quietRunReports = []string{"notify_user", "ask_user", "inbox_post"}

// personaTool is a Persona tool's own name from the name a transcript records its call under ("" for another MCP
// server's tool of the same name).
func personaTool(name string) string {
	name = compat.CanonicalMCPToolName(name)
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	i := strings.LastIndex(rest, "__")
	if i <= 0 || !compat.IsMCPServer(strings.TrimPrefix(rest[:i], "plugin_")) {
		return ""
	}
	return compat.Tool(rest[i+2:])
}

// recordQuietRun marks run, whose turn ended as sess, as quiet with call's summary in the history, and keeps sess's
// conversation from reading unread at that turn.
func (s *Service) recordQuietRun(run ScheduleRun, call quietRunCall, machine string, sess proto.Session) {
	sc, err := s.lockedSchedule(context.Background())
	if err != nil {
		return
	}
	i := slices.IndexFunc(sc.runs, func(x ScheduleRun) bool { return x.ID == run.ID })
	if i < 0 || sc.runs[i].Status != runOK {
		sc.mu.Unlock()
		return
	}
	sc.runs[i].Quiet, sc.runs[i].Summary = true, call.summary
	sc.runs[i].QuietRev, sc.runs[i].QuietAt = sess.Rev, sess.UpdatedAt.UTC()
	if st := s.store(); st != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := st.PutSetting(ctx, runsKey, sc.runs); err != nil {
			s.logf("save schedule runs: %v", err)
		}
		cancel()
	}
	s.quietRuns.mark(sess.SessionID, rowOf(sess))
	sc.mu.Unlock()
	s.logf("task %s run %s: nothing to report: %s", run.RefID, run.ID, call.summary)
	s.broadcastSchedule()
	s.publishSessions(machine) // the row reads the mark (applyQuietRunUnread)
}

// applyQuietRunUnread keeps a conversation whose latest turn was a quiet run's out of Unread, while it is still at
// that turn. Needs you, a waiting card, a question or an error are left as they are.
func (s *Service) applyQuietRunUnread(list []proto.Session) {
	if len(list) == 0 || !s.quietRuns.any() {
		return
	}
	for i := range list {
		row := &list[i]
		if !row.Assistant || row.State != proto.StateUnread || !quietRunSession(*row) {
			continue
		}
		if s.quietRuns.holds(*row) {
			row.State = proto.StateIdle
		}
	}
}
