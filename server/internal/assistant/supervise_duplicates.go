package assistant

import (
	"cmp"
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ---- duplicates ----

// duplicateHints are the tasks going on and the agents at work that look like the same work as task t: a shared
// issue / PR number, or the same machine and directory with a similar title, or a very similar title anywhere. A host
// directory is no shared directory (isHost tells; nil judges without the machines' homes, hostDir).
func duplicateHints(t PlanTask, todos []Todo, sessions []proto.Session, isHost func(machine, dir string) bool) []string {
	var out []string
	seen := map[string]bool{}
	add := func(key, line string) {
		if !seen[key] && len(out) < 4 {
			seen[key] = true
			out = append(out, line)
		}
	}
	eachDuplicate(t, todos, sessions, isHost, func(o *Todo, c *proto.Session, shared string, sameDir bool) {
		if o != nil {
			if shared != "" {
				add("todo:"+o.ID, fmt.Sprintf("任务「%s」（%s）也提到 %s", o.Title, o.ID, shared))
			} else {
				add("todo:"+o.ID, fmt.Sprintf("任务「%s」（%s）标题相近%s", o.Title, o.ID, map[bool]string{true: "，在同一个目录", false: ""}[sameDir]))
			}
			return
		}
		title := cmp.Or(c.Title, c.LastText)
		where := fmt.Sprintf("%s 上的 Agent「%s」（session_id=%s）", c.MachineID, clip(oneLine(title), 40), short(c.SessionID))
		if shared != "" {
			add("agent:"+c.MachineID+"/"+c.SessionID, where+"也在做 "+shared)
		} else {
			add("agent:"+c.MachineID+"/"+c.SessionID, where+"在做相近的事")
		}
	})
	return out
}

// eachDuplicate calls match with each open to-do (c nil), then each agent at work (o nil), that looks like the same
// work as task t, with the issue / PR number they share ("" for a similar title) and whether it is in t's directory:
// duplicateHints' signals, which task_plan and agent_start (startDuplicates) word each their own way.
func eachDuplicate(t PlanTask, todos []Todo, sessions []proto.Session, isHost func(machine, dir string) bool,
	match func(o *Todo, c *proto.Session, shared string, sameDir bool)) {
	if isHost == nil {
		isHost = homelessHostDir
	}
	refs := dispatchmatch.IssueRefs(t.Title + " " + t.Prompt)
	for i, o := range todos {
		if o.DoneAt != nil {
			continue
		}
		if shared := dispatchmatch.SharedRef(refs, dispatchmatch.IssueRefs(o.Title+" "+o.Notes+" "+o.PRURL)); shared != "" {
			match(&todos[i], nil, shared, false)
		} else if similar, sameDir := similarPlanTodoTitle(t, o, isHost); similar {
			match(&todos[i], nil, "", sameDir)
		}
	}
	for i, c := range sessions {
		if c.Assistant || c.Archived || switchStopped(c) || c.State != proto.StateWorking && c.State != proto.StateNeedsYou {
			continue
		}
		sameDir := c.MachineID == t.Machine && sharedWorkDir(isHost, c.MachineID, c.Cwd, t.Machine, t.Cwd)
		if shared := dispatchmatch.SharedRef(refs, dispatchmatch.IssueRefs(c.Title+" "+c.LastText)); shared != "" {
			match(nil, &sessions[i], shared, sameDir)
		} else if sim := dispatchmatch.TitleSimilarity(t.Title, c.Title); sim >= 0.7 || sameDir && sim >= 0.4 {
			match(nil, &sessions[i], "", sameDir)
		}
	}
}

func similarPlanTodoTitle(t PlanTask, todo Todo, isHost func(machine, dir string) bool) (similar, sameDir bool) {
	sameDir = slices.ContainsFunc(todo.Agents, func(a TodoAgent) bool {
		return a.ReleasedAt == nil && a.DismissedAt == nil && a.MachineID == t.Machine &&
			sharedWorkDir(isHost, a.MachineID, a.Cwd, t.Machine, t.Cwd)
	})
	sim := dispatchmatch.TitleSimilarity(t.Title, todo.Title)
	return sim >= 0.7 || sameDir && sim >= 0.4, sameDir
}

// startingAgent is an agent_start on its way, from its look for duplicates (startDuplicates) until it returns: until
// then its to-do has no Agent, and with a hand-off card there is no to-do at all before the owner approves, so the
// other conversations' starts read it here instead (#30249).
type startingAgent struct {
	machine, cwd, conversation, title string
	since                             time.Time
	asks                              bool // it has a hand-off card: the owner approves its secrets first
}

// agentStarting keeps a in s.tasks.starting until the returned func, which its start defers.
func (s *Service) agentStarting(a *startingAgent) (done func()) {
	s.tasks.mu.Lock()
	if s.tasks.starting == nil {
		s.tasks.starting = map[*startingAgent]bool{}
	}
	s.tasks.starting[a] = true
	s.tasks.mu.Unlock()
	return func() {
		s.tasks.mu.Lock()
		delete(s.tasks.starting, a)
		s.tasks.mu.Unlock()
	}
}

// startDuplicates is what agent_start t (its computer, directory, prompt and the title its to-do gets) adds to its
// answer when work on that computer already looks like it, whichever conversation runs it (#30249): an open to-do with
// a live Agent there or an agent at work there (eachDuplicate's signals), or another conversation's start on its way.
// list is the computer's sessions the start read already (its knownIDs), so the check costs no node call; nil when
// that read failed leaves only the starts on their way. Each line has the exact ids agent_send needs and who
// supervises the work; a to-do t says it is distinct from is left out. A hint, never a refusal: the caller's own
// to-dos have checkDispatchReuseForStart.
func (s *Service) startDuplicates(ctx context.Context, self string, t PlanTask, list []proto.Session) string {
	var live []proto.Session
	for _, c := range list {
		if c.SessionID != self && !c.Assistant && !c.Archived && !switchStopped(c) && !c.HiddenByDirectory() {
			c.MachineID = t.Machine
			live = append(live, c)
		}
	}
	on := func(agents []TodoAgent, c proto.Session) bool { // c is one of a to-do's live Agents
		return slices.ContainsFunc(agents, func(a TodoAgent) bool {
			return a.active() && a.MachineID == t.Machine && sessionNamesID(c, a.SessionID)
		})
	}
	var todos []Todo
	if s.ensureTodosLoaded(ctx) == nil {
		s.todos.mu.RLock()
		for _, o := range s.todos.todos {
			if o.DoneAt == nil && !o.Cancelled() && slices.ContainsFunc(live, func(c proto.Session) bool { return on(o.Agents, c) }) {
				todos = append(todos, copyTodoLocked(o))
			}
		}
		s.todos.mu.RUnlock()
	}
	distinct := distinctReasonMap(t)
	words := func(id string) string {
		if id == self {
			return "this conversation"
		}
		return s.conversationWords(ctx, id)
	}
	var b strings.Builder
	seen := map[string]bool{}
	isHost := s.hostDirs(ctx)
	eachDuplicate(t, todos, live, isHost, func(o *Todo, c *proto.Session, shared string, sameDir bool) {
		if o == nil { // an Agent's to-do and a to-do's Agent are one line
			if i := slices.IndexFunc(todos, func(o Todo) bool { return on(o.Agents, *c) }); i >= 0 {
				o = &todos[i]
			}
		} else { // todos holds only to-dos with a live Agent
			c = &live[slices.IndexFunc(live, func(l proto.Session) bool { return on(o.Agents, l) })]
		}
		if seen[c.SessionID] || len(seen) >= 4 || o != nil && dispatchmatch.Covered(o.ID, distinct) {
			return
		}
		seen[c.SessionID] = true
		if o != nil {
			fmt.Fprintf(&b, "\n- to-do %s (%q)", o.ID, clip(oneLine(o.Title), 40))
			if sup := cmp.Or(supervisorOf(*o), o.Origin); sup != "" {
				b.WriteString(", supervised by " + words(sup))
			}
		} else {
			fmt.Fprintf(&b, "\n- an Agent on no to-do (%q)", clip(oneLine(cmp.Or(c.Title, c.LastText)), 40))
		}
		fmt.Fprintf(&b, ": agent_send machine=%s session_id=%s", t.Machine, short(c.SessionID))
		switch {
		case shared != "":
			b.WriteString("; it also mentions " + shared)
		case sameDir:
			b.WriteString("; a similar title, in the same directory")
		default:
			b.WriteString("; a similar title")
		}
	})
	refs := dispatchmatch.IssueRefs(t.Title + " " + t.Prompt)
	var starting []startingAgent
	s.tasks.mu.Lock()
	for a := range s.tasks.starting {
		if a.machine == t.Machine && a.conversation != self {
			starting = append(starting, *a)
		}
	}
	s.tasks.mu.Unlock()
	slices.SortFunc(starting, func(a, b startingAgent) int { return a.since.Compare(b.since) })
	n := len(seen)
	for _, a := range starting {
		sim := dispatchmatch.TitleSimilarity(t.Title, a.title)
		if n >= 4 || dispatchmatch.SharedRef(refs, dispatchmatch.IssueRefs(a.title)) == "" && sim < 0.7 &&
			(sim < 0.4 || !sharedWorkDir(isHost, a.machine, a.cwd, t.Machine, t.Cwd)) {
			continue
		}
		n++
		fmt.Fprintf(&b, "\n- another conversation, %s, is starting an Agent here", words(a.conversation))
		if a.asks {
			b.WriteString(" (it may be waiting for the owner's approval)")
		}
		fmt.Fprintf(&b, ": %q in %s, for %s so far; it has no session yet, ask that conversation", clip(oneLine(a.title), 40),
			a.cwd, time.Since(a.since).Round(time.Second))
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n\nPossible duplicates on this computer (work already going on, in any conversation). This start went ahead: " +
		"look at them (agent_read, the to-do) now. If it is the same work, cancel the new task (task_review cancelled) and " +
		"send what is new to the Agent already on it (agent_send with these ids, exact: copy them) or to the conversation " +
		"that supervises it; if it is different work, say why in your answer, and give distinct_from on the next start." +
		b.String()
}

// reuseHint is an active agent on an open to-do the caller opened or supervises, working in the same directory as new
// work being planned. Unlike duplicateHints it does not rely on title similarity: a follow-up is often worded very
// differently from the original task, so a same-directory active agent is itself the signal (#13192).
type reuseHint struct {
	todoID    string
	todoTitle string
	machineID string
	sessionID string
}

// reuseHints lists, at most limit, active agents on still-open to-dos conversation self opened or supervises whose
// working directory overlaps cwd on machine ("" while the machine is not known: any machine). The same path on another
// machine is another directory, and a host directory on either side is no shared one (hostDir). Hints never block:
// only the model can tell whether the new work is the same topic.
func (s *Service) reuseHints(ctx context.Context, self, machine, cwd string, limit int) []reuseHint {
	if self == "" || cwd == "" || limit <= 0 || s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	isHost := s.hostDirs(ctx)
	if isHost(machine, cwd) {
		return nil
	}
	type candidate struct {
		hint reuseHint
		cwd  string
	}
	s.todos.mu.RLock()
	var candidates []candidate
	seen := map[string]bool{}
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || (t.Origin != self && (t.Supervision == nil || t.Supervision.Supervisor != self)) {
			continue
		}
		for _, a := range t.Agents {
			if !a.active() || !dispatchmatch.DirsOverlap(a.Cwd, cwd) {
				continue
			}
			key := a.MachineID + "/" + a.SessionID
			if seen[key] {
				continue
			}
			seen[key] = true
			candidates = append(candidates, candidate{
				hint: reuseHint{todoID: t.ID, todoTitle: t.Title, machineID: a.MachineID, sessionID: a.SessionID},
				cwd:  a.Cwd,
			})
		}
	}
	s.todos.mu.RUnlock()
	// Machines and their homes are read outside the to-do lock.
	var out []reuseHint
	for _, c := range candidates {
		if machine != "" && !s.samePlanScopeMachine(ctx, c.hint.machineID, machine) || isHost(c.hint.machineID, c.cwd) {
			continue
		}
		out = append(out, c.hint)
	}
	return s.liveReuseHints(ctx, out, limit)
}

// reuseHintText renders reuseHints as a non-blocking paragraph for a tool answer, with the exact ids the next call
// needs. "" when there is none.
func reuseHintText(kind string, hints []reuseHint) string {
	if len(hints) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nAn Agent is already active on related work in this directory. Before starting a new one, check whether the owner's request can go to it (the id is exact, copy it):\n")
	for _, h := range hints {
		fmt.Fprintf(&b, "- to-do %s (%q): agent_send machine=%s session_id=%s", h.todoID, clip(oneLine(h.todoTitle), 40), h.machineID, short(h.sessionID))
		switch kind {
		case "task_plan":
			b.WriteString("; once that to-do is closed and its Agent released, task_plan with its todo_id and continues reuses the to-do")
		case "todo_create":
			b.WriteString("; use task_plan with todo_id to put an Agent on the new to-do, or agent_send for work that belongs on the existing one")
		}
		b.WriteString("\n")
	}
	b.WriteString("Parallel work is still allowed: start the new task anyway and say in why it cannot reuse that Agent. When the Agent has stopped and the follow-up belongs on its still-open to-do, resume that same session with agent_send resume=true and the to-do's todo_id; a task_plan continues run starts a successor Agent on the to-do instead.")
	return b.String()
}

// activeReuseHints lists active agents on open to-dos conversation self opened or supervises, regardless of
// directory: todo_create carries no cwd, so the conversation's own active agents are the signal there (#13192).
func (s *Service) activeReuseHints(ctx context.Context, self string, limit int) []reuseHint {
	if self == "" || limit <= 0 || s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	s.todos.mu.RLock()
	var out []reuseHint
	seen := map[string]bool{}
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || (t.Origin != self && (t.Supervision == nil || t.Supervision.Supervisor != self)) {
			continue
		}
		for _, a := range t.Agents {
			if !a.active() {
				continue
			}
			key := a.MachineID + "/" + a.SessionID
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, reuseHint{todoID: t.ID, todoTitle: t.Title, machineID: a.MachineID, sessionID: a.SessionID})
		}
	}
	s.todos.mu.RUnlock()
	return s.liveReuseHints(ctx, out, limit)
}

// liveReuseHints excludes stale task links: only the reached session list can
// justify suggesting agent_send, not the durable works-on-it association alone.
func (s *Service) liveReuseHints(ctx context.Context, hints []reuseHint, limit int) []reuseHint {
	lists := make(map[string][]proto.Session)
	var out []reuseHint
	for _, h := range hints {
		list, seen := lists[h.machineID]
		if !seen {
			var err error
			list, err = s.sessions(ctx, h.machineID)
			if err != nil {
				list = nil
			}
			lists[h.machineID] = list
		}
		if slices.ContainsFunc(list, func(c proto.Session) bool {
			return sessionNamesID(c, h.sessionID) && !c.Assistant && !c.Archived && !switchStopped(c) &&
				(c.Capabilities == nil || c.Capabilities.Send)
		}) {
			out = append(out, h)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

// planReuseHints gathers reuseHints for every planned task's working directory, de-duplicated by agent session.
func (s *Service) planReuseHints(ctx context.Context, self string, tasks []PlanTask) []reuseHint {
	var out []reuseHint
	seen := map[string]bool{}
	for _, t := range tasks {
		for _, h := range s.reuseHints(ctx, self, t.Machine, t.Cwd, 4) {
			key := h.machineID + "/" + h.sessionID
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, h)
		}
	}
	return out
}

// planDuplicates adds existing work and idle reuse hints to the task_plan receipt.
// A nil reuseSpace excludes idle hints for Agent callers with restricted messaging.
func (s *Service) planDuplicates(ctx context.Context, tasks []PlanTask, reuseSpace *string) string {
	var open []Todo
	todosLoaded := s.ensureTodosLoaded(ctx) == nil
	if todosLoaded {
		own := map[string]bool{} // a todo a task runs on is that task, not a copy of it
		for _, t := range tasks {
			if t.ReuseTodo != "" {
				own[t.ReuseTodo] = true
			}
		}
		s.todos.mu.RLock()
		for _, t := range s.todos.todos {
			if t.DoneAt == nil && !own[t.ID] {
				open = append(open, copyTodoLocked(t))
			}
		}
		s.todos.mu.RUnlock()
	}
	var sessions []proto.Session
	devices := s.devices(ctx)
	for _, d := range devices {
		if !d.Reachable {
			continue
		}
		list, err := s.sessions(ctx, d.ID)
		if err != nil {
			continue
		}
		for _, c := range list {
			if c.HiddenByDirectory() {
				continue
			}
			if c.MachineID == "" {
				c.MachineID = d.ID
			}
			sessions = append(sessions, c)
		}
	}
	var b strings.Builder
	isHost := hostDirsIn(devices)
	for _, t := range tasks {
		todos := open
		if t.Continues != "" {
			// The to-do it says it carries on (task_brief_plan.go) is not a copy of it; any other open to-do like it is
			// (#6427: two continuations of one stopped task).
			todos = slices.DeleteFunc(slices.Clone(open), func(o Todo) bool { return o.ID == t.Continues })
		}
		hints := duplicateHints(t, todos, sessions, isHost)
		if len(hints) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n- 「%s」可能和这些重复：%s", t.Title, strings.Join(hints, "；"))
	}
	reuse := ""
	if reuseSpace != nil && todosLoaded {
		reuse = s.idlePlanReuse(*reuseSpace, tasks, sessions, isHost)
	}
	if b.Len() == 0 {
		return reuse
	}
	return "\n\nPossible duplicates (work already going on): look at them (agent_read, the todo) before this goes on; if it is the " +
		"same work, cancel the new task (task_review cancelled, or dismiss the plan) or send what is new to the agent already on it. " +
		"If the new task takes over from one of them (a retry elsewhere, a rework round, a part split off), plan it again with " +
		"continues set to that todo id and continues_why, so it keeps that task's brief (the owner's request and criteria); " +
		"if it is different work, say why in your answer." + b.String() + reuse
}
