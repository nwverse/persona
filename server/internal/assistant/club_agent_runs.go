package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/clubagentread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Personal Agents (the club connector's club_agent_start / club_agent_send) as to-do external runs.
//
// A run handed to a personal Agent is followed on a Persona to-do as its external run (source "club_agent", run_id the
// session_key), so the to-do shows it as working and its supervisor is woken when the Agent replies (the run is done:
// review it) or stops on a confirmation (waiting). The connector's tools keep their arguments: Persona adds two optional
// ones (todo_id, todo_title) to the assistant's copy of the schema and takes them off before the connector sees the
// call. The connector does not push session state, so clubAgentRunLoop reads each followed session's latest turn, and keeps
// reading a finished one for a while in case the Agent answers again (an acknowledgement first, the result later).

const (
	clubAgentStartTool = "club_agent_start"
	clubAgentSendTool  = "club_agent_send"
	clubAgentReadTool  = "club_agent_read"
	clubAgentRunSource = "club_agent"
	// clubAgentNoTodo as todo_id: do not follow this run on any to-do.
	clubAgentNoTodo = "none"
)

// clubAgentPollEvery is how often followed personal Agent sessions are read; tests shorten it.
var clubAgentPollEvery = 30 * time.Second

const (
	// clubAgentFollowAfterDone is how long a finished run's session is still read for a later reply. A personal Agent
	// may answer first with a short acknowledgement and post its real result from a background job hours later: that
	// acknowledgement reads like any reply, so a finished run is not the end of what the session can say.
	clubAgentFollowAfterDone = 12 * time.Hour
	// clubAgentAfterDoneEvery is how often a finished run's session is read in that window: rarely, as nothing is
	// expected of it.
	clubAgentAfterDoneEvery = 5 * time.Minute
)

// clubAgentAfter is a finished run still read for a later reply: the latest message when it finished (unknown after a
// restart, when the run's summary and time stand in for it) and when the session was last read.
type clubAgentAfter struct {
	mark   string
	known  bool
	readAt time.Time
}

// clubAgentRuns is the poller's memory: when each followed session's current stretch started, what was last seen, and
// the finished runs still read for a later reply.
type clubAgentRuns struct {
	mu      sync.Mutex
	started map[string]time.Time
	seen    map[string]clubagentread.Turn
	after   map[string]clubAgentAfter
}

func (r *clubAgentRuns) init() {
	if r.started == nil {
		r.started, r.seen, r.after = map[string]time.Time{}, map[string]clubagentread.Turn{}, map[string]clubAgentAfter{}
	}
}

func isClubAgentWrite(name string) bool {
	return name == clubAgentStartTool || name == clubAgentSendTool
}

// clubAgentBinding is the optional to-do arguments of one club_agent_start / club_agent_send call.
type clubAgentBinding struct {
	todoID, todoTitle string
}

// takeClubAgentBinding takes todo_id and todo_title off a club write's arguments. Arguments that do not hold them, that
// are no object, or that repeat a field (which the gate refuses as they are) are passed on byte for byte.
func takeClubAgentBinding(name string, args json.RawMessage) (clubAgentBinding, json.RawMessage) {
	if !isClubAgentWrite(name) || len(args) == 0 || connector.HasRepeatedField(args) {
		return clubAgentBinding{}, args
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return clubAgentBinding{}, args
	}
	rawID, hasID := fields["todo_id"]
	rawTitle, hasTitle := fields["todo_title"]
	if !hasID && !hasTitle {
		return clubAgentBinding{}, args
	}
	var b clubAgentBinding
	_ = json.Unmarshal(rawID, &b.todoID)
	_ = json.Unmarshal(rawTitle, &b.todoTitle)
	b.todoID, b.todoTitle = strings.TrimSpace(b.todoID), strings.TrimSpace(b.todoTitle)
	delete(fields, "todo_id")
	delete(fields, "todo_title")
	out, err := json.Marshal(fields)
	if err != nil {
		return clubAgentBinding{}, args
	}
	return b, out
}

// withClubAgentTodoArgs adds the optional to-do arguments to the club write tools in an assistant's tool list.
func withClubAgentTodoArgs(tools []proto.Tool) []proto.Tool {
	var extra map[string]json.RawMessage
	for i, t := range tools {
		if !isClubAgentWrite(t.Name) {
			continue
		}
		var schema map[string]json.RawMessage
		if json.Unmarshal(t.InputSchema, &schema) != nil || schema == nil {
			continue
		}
		var props map[string]json.RawMessage
		if raw := schema["properties"]; len(raw) > 0 && json.Unmarshal(raw, &props) != nil {
			continue
		}
		if props == nil {
			props = map[string]json.RawMessage{}
		}
		if extra == nil {
			if json.Unmarshal([]byte(prompts.RenderClubAgentTodoProperties()), &extra) != nil {
				return tools
			}
		}
		changed := false
		for k, v := range extra {
			if _, ok := props[k]; !ok {
				props[k], changed = v, true
			}
		}
		if !changed {
			continue
		}
		rawProps, err := json.Marshal(props)
		if err != nil {
			continue
		}
		schema["properties"] = rawProps
		out, err := json.Marshal(schema)
		if err != nil {
			continue
		}
		tools[i].InputSchema = out
	}
	return tools
}

// clubAgentStartedKey is the session_key a club_agent_start result names (the connector answers with a line and the
// new session as JSON).
func clubAgentStartedKey(res proto.ToolResult) string {
	for _, c := range res.Content {
		text := c.Text
		for i := strings.IndexByte(text, '{'); i >= 0; {
			var v struct {
				SessionKey string `json:"session_key"`
			}
			if json.NewDecoder(strings.NewReader(text[i:])).Decode(&v) == nil && strings.TrimSpace(v.SessionKey) != "" {
				return strings.TrimSpace(v.SessionKey)
			}
			next := strings.IndexByte(text[i+1:], '{')
			if next < 0 {
				break
			}
			i += next + 1
		}
	}
	return ""
}

// clubAgentRunOf is the open to-do that follows personal Agent session key.
func (s *Service) clubAgentRunOf(key string) (Todo, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && t.ExternalRun != nil && t.ExternalRun.Source == clubAgentRunSource && string(t.ExternalRun.RunID) == key {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

// clubAgentTracked follows a club write that went through on a to-do and returns res with a line saying which. The tool's
// own result is never turned into a failure: a run Persona cannot follow is only logged.
func (s *Service) clubAgentTracked(ctx context.Context, session, name string, args json.RawMessage, b clubAgentBinding, res proto.ToolResult) proto.ToolResult {
	if res.IsError || b.todoID == clubAgentNoTodo || !s.externalRunSupervisionEnabled(ctx) {
		return res
	}
	var a struct {
		SessionKey string `json:"session_key"`
		Title      string `json:"title"`
		Text       string `json:"text"`
	}
	_ = json.Unmarshal(args, &a)
	key := strings.TrimSpace(a.SessionKey)
	if name == clubAgentStartTool {
		key = clubAgentStartedKey(res)
	}
	if key == "" {
		return res
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("club agent %s: to-dos: %v", key, err)
		return res
	}
	var todo Todo
	created := false
	switch linked, ok := s.clubAgentRunOf(key); {
	case b.todoID != "":
		t, ok := s.todoNow(b.todoID)
		if !ok || t.DoneAt != nil {
			s.logf("club agent %s: no open to-do %s to follow it on", key, b.todoID)
			return res
		}
		todo = t
	case ok:
		todo = linked
	case name == clubAgentStartTool || b.todoTitle != "":
		title := firstNonEmpty(b.todoTitle, strings.TrimSpace(a.Title), firstLine(a.Text))
		if title == "" {
			return res
		}
		t, err := s.createTodo(ctx, clipRunesTo(title, 120), "", session, "")
		if err != nil {
			s.logf("club agent %s: open a to-do: %v", key, err)
			return res
		}
		todo, created = t, true
	default:
		return res // a send to a session no to-do follows, with no to-do asked for
	}
	s.ensureSupervisor(ctx, todo.ID)
	if err := s.startClubAgentRun(ctx, todo.ID, key); err != nil {
		s.logf("club agent %s: follow on to-do %s: %v", key, todo.ID, err)
		return res
	}
	res.Content = append(append([]proto.Content(nil), res.Content...), proto.Content{Type: "text",
		Text: prompts.RenderClubAgentTracked(prompts.ClubAgentTracked{TodoID: todo.ID, Title: todo.Title, Created: created})})
	return res
}

// startClubAgentRun marks session key running on to-do id: a new stretch of the run. A finished stretch of the same
// session, or another personal Agent session that finished, is unlinked first (a terminal run never moves back); a
// different external run that is still active is left alone.
func (s *Service) startClubAgentRun(ctx context.Context, id, key string) error {
	t, ok := s.todoNow(id)
	if !ok {
		return errors.New("the to-do is gone")
	}
	if cur := t.ExternalRun; cur != nil {
		same := cur.Source == clubAgentRunSource && string(cur.RunID) == key
		switch {
		case same && cur.Status == assistantwire.TodoExternalRunStatusRunning:
			s.noteClubAgentStretch(key, time.Now().UTC())
			return nil
		case externalRunTerminal(cur) && (same || cur.Source == clubAgentRunSource):
			if _, _, err := s.clearTodoExternalRun(ctx, id); err != nil {
				return err
			}
		case !same:
			return errTodoExternalRunLinked
		}
	}
	now := s.nextClubAgentRunAt(id)
	_, _, err := s.putTodoExternalRun(ctx, id, assistantwire.TodoExternalRun{
		Source: clubAgentRunSource, RunID: assistantwire.TodoExternalRunID(key),
		Status: assistantwire.TodoExternalRunStatusRunning, UpdatedAt: now,
	}, externalRunUpsert)
	if err == nil {
		s.noteClubAgentStretch(key, now)
	}
	return err
}

// nextClubAgentRunAt is now, at the store's precision and strictly after the to-do's run's last update.
func (s *Service) nextClubAgentRunAt(id string) time.Time {
	now := time.Now().UTC().Truncate(time.Microsecond)
	if t, ok := s.todoNow(id); ok && t.ExternalRun != nil && !now.After(t.ExternalRun.UpdatedAt) {
		now = t.ExternalRun.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return now
}

func (s *Service) noteClubAgentStretch(key string, at time.Time) {
	r := &s.clubAgents
	r.mu.Lock()
	defer r.mu.Unlock()
	r.init()
	r.started[key] = at
	delete(r.seen, key)
	delete(r.after, key)
}

// clubAgentRunLoop reads the followed personal Agent sessions until ctx ends.
func (s *Service) clubAgentRunLoop(ctx context.Context) {
	t := time.NewTicker(clubAgentPollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pollClubAgentRuns(ctx)
		}
	}
}

// pollClubAgentRuns reads each followed session whose run is running or waiting and moves the run on. It also reads,
// every clubAgentAfterDoneEvery, the session of each run that finished within clubAgentFollowAfterDone, so a reply
// posted after the run was taken as done (an Agent that acknowledged first and answers from a background job) or the
// session working again follows the to-do again instead of being lost.
func (s *Service) pollClubAgentRuns(ctx context.Context) {
	if s.ext == nil || !s.externalRunSupervisionEnabled(ctx) {
		return
	}
	type followed struct {
		id  string
		run assistantwire.TodoExternalRun
	}
	var runs, finished []followed
	now := time.Now()
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		if t.DoneAt != nil || t.ExternalRun == nil || t.ExternalRun.Source != clubAgentRunSource {
			continue
		}
		switch run := *t.ExternalRun; {
		case externalRunActive(&run):
			runs = append(runs, followed{id, run})
		case run.Status == assistantwire.TodoExternalRunStatusDone && now.Sub(run.UpdatedAt) < clubAgentFollowAfterDone:
			finished = append(finished, followed{id, run})
		}
	}
	s.todos.mu.RUnlock()
	r := &s.clubAgents
	r.mu.Lock()
	r.init()
	for key := range r.after {
		if !slices.ContainsFunc(finished, func(f followed) bool { return string(f.run.RunID) == key }) {
			delete(r.after, key) // its window ended, its to-do finished, or another run took its place
		}
	}
	r.mu.Unlock()
	for _, f := range runs {
		if ctx.Err() != nil {
			return
		}
		s.pollClubAgentRun(ctx, f.id, f.run)
	}
	for _, f := range finished {
		if ctx.Err() != nil {
			return
		}
		s.pollFinishedClubAgentRun(ctx, f.id, f.run, now)
	}
}

// readClubAgentSession is the session's latest turn as club_agent_read gives it; false: it could not be read.
func (s *Service) readClubAgentSession(ctx context.Context, key string) (proto.ToolResult, bool) {
	args, _ := json.Marshal(map[string]any{"session_key": key, "turns": 1})
	readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, ok := s.ext.CallTool(readCtx, "", "", clubAgentReadTool, args, true)
	return res, ok && !res.IsError
}

func (s *Service) pollClubAgentRun(ctx context.Context, id string, run assistantwire.TodoExternalRun) {
	key := string(run.RunID)
	res, ok := s.readClubAgentSession(ctx, key)
	if !ok {
		return
	}
	r := &s.clubAgents
	r.mu.Lock()
	r.init()
	since, known := r.started[key]
	if !known {
		since = run.UpdatedAt // a manager that restarted: the stretch began no later than the run's last update
	}
	r.mu.Unlock()
	obs, explicit, ok := clubagentread.Observe(res, since)
	if !ok {
		return
	}
	s.advanceClubAgentRun(ctx, id, run, obs, explicit)
}

// advanceClubAgentRun moves a running or waiting run to what its session was read as. A finished run is remembered for
// clubAgentFollowAfterDone with the message it finished on; failed and cancelled runs are forgotten.
func (s *Service) advanceClubAgentRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, obs clubagentread.Turn, explicit bool) {
	key := string(run.RunID)
	r := &s.clubAgents
	r.mu.Lock()
	r.init()
	last, seen := r.seen[key]
	r.seen[key] = obs
	r.mu.Unlock()
	if obs.Status() == run.Status {
		return
	}
	// A reply read off the turn may still be streaming: it counts once two reads in a row show the same text.
	if !explicit && obs.Status() == assistantwire.TodoExternalRunStatusDone && (!seen || !last.Same(obs)) {
		return
	}
	next := assistantwire.TodoExternalRun{
		Source: clubAgentRunSource, RunID: run.RunID, Status: obs.Status(), UpdatedAt: s.nextClubAgentRunAt(id),
	}
	if obs.Status() != assistantwire.TodoExternalRunStatusRunning {
		next.Summary = clipRunesTo(oneLine(obs.Reply()), 300)
	}
	if _, _, err := s.putTodoExternalRun(ctx, id, next, externalRunUpdate); err != nil {
		s.logf("club agent %s: %s on to-do %s: %v", key, obs.Status(), id, err)
		return
	}
	if !externalRunTerminal(&next) {
		return
	}
	r.mu.Lock()
	delete(r.started, key)
	delete(r.seen, key)
	delete(r.after, key)
	if next.Status == assistantwire.TodoExternalRunStatusDone {
		r.after[key] = clubAgentAfter{mark: obs.Mark(), known: true, readAt: time.Now()}
	}
	r.mu.Unlock()
}

// pollFinishedClubAgentRun reads a finished run's session when it is due and, when the session said something after
// the run finished, follows it again on the to-do (reopenClubAgentRun) and moves it on from that read.
func (s *Service) pollFinishedClubAgentRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, now time.Time) {
	key := string(run.RunID)
	r := &s.clubAgents
	r.mu.Lock()
	r.init()
	after := r.after[key]
	if now.Sub(after.readAt) < clubAgentAfterDoneEvery {
		r.mu.Unlock()
		return
	}
	after.readAt = now // a session that cannot be read is not asked again before the next turn either
	r.after[key] = after
	r.mu.Unlock()
	res, ok := s.readClubAgentSession(ctx, key)
	if !ok {
		return
	}
	obs, explicit, ok := clubagentread.Observe(res, time.Time{})
	if !ok {
		return
	}
	if !clubAgentLateTurn(run, after, obs, explicit) {
		if !after.known {
			r.mu.Lock()
			if cur, ok := r.after[key]; ok && !cur.known {
				cur.mark, cur.known = obs.Mark(), true
				r.after[key] = cur
			}
			r.mu.Unlock()
		}
		return
	}
	since := run.UpdatedAt.Truncate(time.Second)
	if !obs.At().IsZero() && obs.At().Before(since) {
		since = obs.At() // the connector's clock behind the hub's: the late reply still counts for the new stretch
	}
	reopened, ok := s.reopenClubAgentRun(ctx, id, run, since)
	if !ok {
		return
	}
	if obs, explicit, ok = clubagentread.Observe(res, since); ok {
		s.advanceClubAgentRun(ctx, id, reopened, obs, explicit)
	}
}

// clubAgentLateTurn: a finished run's session, read again, says something after the run finished. The connector says
// it is working, waiting or failed again; or its latest reply is not the one the run finished on (by the message read
// then, or after a restart by the run's summary and time).
func clubAgentLateTurn(run assistantwire.TodoExternalRun, after clubAgentAfter, obs clubagentread.Turn, explicit bool) bool {
	if obs.Status() != assistantwire.TodoExternalRunStatusDone {
		return explicit
	}
	if strings.TrimSpace(obs.Reply()) == "" {
		return false
	}
	if after.known {
		return obs.Mark() != after.mark
	}
	return clipRunesTo(oneLine(obs.Reply()), 300) != run.Summary && (obs.At().IsZero() || !obs.At().Before(run.UpdatedAt.Truncate(time.Second)))
}

// reopenClubAgentRun follows a finished run again as running, the way a new send to its session does (a terminal run
// never moves back, so it is unlinked and linked again), as a stretch that began at since. false: the to-do moved on
// meanwhile (finished, or a send or a person changed its run) or the run could not be linked.
func (s *Service) reopenClubAgentRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, since time.Time) (assistantwire.TodoExternalRun, bool) {
	key := string(run.RunID)
	cur, ok := s.todoNow(id)
	if !ok || cur.DoneAt != nil || cur.ExternalRun == nil || *cur.ExternalRun != run {
		return assistantwire.TodoExternalRun{}, false
	}
	if _, _, err := s.clearTodoExternalRun(ctx, id); err != nil {
		s.logf("club agent %s: reopen on to-do %s: %v", key, id, err)
		return assistantwire.TodoExternalRun{}, false
	}
	next := assistantwire.TodoExternalRun{
		Source: clubAgentRunSource, RunID: run.RunID, Status: assistantwire.TodoExternalRunStatusRunning, UpdatedAt: s.nextClubAgentRunAt(id),
	}
	if _, _, err := s.putTodoExternalRun(ctx, id, next, externalRunUpsert); err != nil {
		s.logf("club agent %s: reopen on to-do %s: %v", key, id, err)
		return assistantwire.TodoExternalRun{}, false
	}
	s.noteClubAgentStretch(key, since)
	s.logf("club agent %s: the session spoke after its run finished; following it again on to-do %s", key, id)
	return next, true
}
