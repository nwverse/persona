package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/clubagentread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// clubExtension is the club connector as the assistant sees it: club_agent_start opens session clubTestKey, sends go
// through, and club_agent_read answers what the test last set.
type clubExtension struct {
	ExtensionTools
	mu    sync.Mutex
	calls []clubCall
	read  string
	fail  bool
}

type clubCall struct {
	name string
	args json.RawMessage
}

const clubTestKey = "agent:gemini_tasks:acc_1:sess_1"

func (*clubExtension) ConnectorTool(name string) bool { return strings.HasPrefix(name, "club_") }

func (*clubExtension) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, []proto.Tool{
		{Name: clubAgentStartTool, InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"text":{"type":"string"},"title":{"type":"string"}},"required":["account_id","text"]}`)},
		{Name: clubAgentSendTool, InputSchema: json.RawMessage(`{"type":"object","properties":{"session_key":{"type":"string"},"text":{"type":"string"}},"required":["session_key","text"]}`)},
		{Name: "club_agents_list", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
}

func (e *clubExtension) CallTool(_ context.Context, _, _, name string, args json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if !strings.HasPrefix(name, "club_") {
		return proto.ToolResult{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, clubCall{name, append(json.RawMessage(nil), args...)})
	switch {
	case e.fail:
		return proto.TextResult("not sent", true), true
	case name == clubAgentStartTool:
		return proto.TextResult(`已新开会话：{"session_key":"`+clubTestKey+`","title":"Port the parser"}`, false), true // i18n-ignore
	case name == clubAgentSendTool:
		return proto.TextResult("已发出。", false), true // i18n-ignore
	case name == clubAgentReadTool:
		return proto.TextResult("external data:\n"+e.read, false), true
	}
	return proto.TextResult("ok", false), true
}

func (e *clubExtension) setRead(v any) {
	raw, _ := json.Marshal(v)
	e.mu.Lock()
	e.read = string(raw)
	e.mu.Unlock()
}

func (e *clubExtension) argsOf(name string) []json.RawMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []json.RawMessage
	for _, c := range e.calls {
		if c.name == name {
			out = append(out, c.args)
		}
	}
	return out
}

type clubMsg struct {
	Role   string `json:"role"`
	At     string `json:"at"`
	Text   string `json:"text"`
	Status string `json:"local_status,omitempty"`
}

func clubRead(state string, msgs ...clubMsg) map[string]any {
	out := map[string]any{"session_key": clubTestKey, "messages": msgs}
	if state != "" {
		out["state"] = state
	}
	return out
}

func clubService(t *testing.T) (*Service, *clubExtension) {
	t.Helper()
	s, _, _ := briefService(t, "Have Gemini port the parser")
	setTodosV2Enabled(t, s, true)
	holdDigest(s)
	ext := &clubExtension{}
	s.SetExtensions(ext)
	return s, ext
}

func clubCallTool(t *testing.T, s *Service, name string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.mcpCall(context.Background(), "server", "conv1", name, raw, true)
}

func clubResultText(r proto.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
		b.WriteString("\n")
	}
	return b.String()
}

func supervised(t *testing.T, s *Service, id string) {
	t.Helper()
	if cur := todoNow(s, id); cur.Supervision == nil || cur.Supervision.Supervisor == "" {
		if err := s.superviseTodo(context.Background(), id, "conv1", []string{"the parser is ported"}, 30); err != nil {
			t.Fatal(err)
		}
	}
}

func clubHasKind(s *Service, id, kind string) bool { return slices.Contains(pendingKinds(s, id), kind) }

func pendingCount(s *Service, id string) int { return len(pendingKinds(s, id)) }

// The whole loop: a start opens and follows a to-do, the Agent works (running), stops on a confirmation (waiting wakes
// the supervisor once), goes on after it, and its reply finishes the run (done asks for review), each wake once.
func TestClubAgentStartFollowsATodoAndWakesSupervision(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()

	res := clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Port the parser to Go\nand add tests"})
	if res.IsError {
		t.Fatalf("start: %+v", res)
	}
	sent := ext.argsOf(clubAgentStartTool)
	if len(sent) != 1 || strings.Contains(string(sent[0]), "todo_") {
		t.Fatalf("the connector got %s", sent)
	}
	todo, ok := s.clubAgentRunOf(clubTestKey)
	if !ok || todo.Title != "Port the parser to Go" || todo.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("followed to-do = %+v (%v)", todo, ok)
	}
	if text := clubResultText(res); !strings.Contains(text, todo.ID) || !strings.Contains(text, "club_agent_read") {
		t.Fatalf("the result does not name the to-do: %s", text)
	}
	supervised(t, s, todo.ID)
	base := pendingCount(s, todo.ID)

	// Still working: the owner's message is the latest.
	stretch := todoNow(s, todo.ID).ExternalRun.UpdatedAt
	ext.setRead(clubRead("", clubMsg{Role: "user", At: stretch.Format(time.RFC3339), Text: "Port the parser"}))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("running read as %s", got)
	}

	// The Agent stops on a confirmation: one wake, however often it is read.
	ext.setRead(clubRead("waiting", clubMsg{Role: "assistant", At: stretch.Add(time.Minute).Format(time.RFC3339), Text: "Allow running make test?"}))
	s.pollClubAgentRuns(ctx)
	waiting := todoNow(s, todo.ID)
	if waiting.ExternalRun.Status != assistantwire.TodoExternalRunStatusWaiting || !clubHasKind(s, todo.ID, sigIdle) {
		t.Fatalf("waiting: run=%+v pending=%v", waiting.ExternalRun, pendingKinds(s, todo.ID))
	}
	afterWait := pendingCount(s, todo.ID)
	if afterWait != base+1 {
		t.Fatalf("waiting woke %d times: %v", afterWait-base, pendingKinds(s, todo.ID))
	}
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if pendingCount(s, todo.ID) != afterWait {
		t.Fatalf("a repeated read woke again: %v", pendingKinds(s, todo.ID))
	}

	// The owner approves; the Agent works again.
	ext.setRead(clubRead("running"))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("after the confirmation: %s", got)
	}

	// It answers (no state from the connector): the reply counts once two reads agree, then asks for review once.
	reply := clubRead("", clubMsg{Role: "user", At: stretch.Format(time.RFC3339), Text: "Port the parser"},
		clubMsg{Role: "assistant", At: stretch.Add(2 * time.Minute).Format(time.RFC3339), Text: "Ported; 42 tests pass."})
	ext.setRead(reply)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("a reply seen once finished the run: %s", got)
	}
	s.pollClubAgentRuns(ctx)
	done := todoNow(s, todo.ID)
	if done.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone || done.ExternalRun.Summary != "Ported; 42 tests pass." ||
		done.Supervision.State != reviewPending || !clubHasKind(s, todo.ID, sigReview) {
		t.Fatalf("done: run=%+v ledger=%+v pending=%v", done.ExternalRun, done.Supervision, pendingKinds(s, todo.ID))
	}
	reviews := pendingCount(s, todo.ID)
	reads := len(ext.argsOf(clubAgentReadTool))
	s.pollClubAgentRuns(ctx)
	if pendingCount(s, todo.ID) != reviews || len(ext.argsOf(clubAgentReadTool)) != reads {
		t.Fatalf("a finished run was read or woke again: reads %d→%d, pending %v", reads, len(ext.argsOf(clubAgentReadTool)), pendingKinds(s, todo.ID))
	}
}

// A send names the to-do: the session is followed on it; a later send to the finished session starts a new stretch on
// the same to-do; an earlier reply read before the new message shows is not taken for the new one.
func TestClubAgentSendLinksTheNamedTodoAndRestarts(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Review the parser"}); bad {
		t.Fatal(out)
	}
	todo, _ := todoByTitle(s, "Review the parser")
	supervised(t, s, todo.ID)

	res := clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "Review it", "todo_id": todo.ID})
	if res.IsError {
		t.Fatalf("send: %+v", res)
	}
	var forwarded map[string]any
	if err := json.Unmarshal(ext.argsOf(clubAgentSendTool)[0], &forwarded); err != nil || forwarded["todo_id"] != nil ||
		forwarded["session_key"] != clubTestKey || forwarded["text"] != "Review it" {
		t.Fatalf("forwarded %v (%v)", forwarded, err)
	}
	if run := todoNow(s, todo.ID).ExternalRun; run == nil || run.Source != clubAgentRunSource || string(run.RunID) != clubTestKey {
		t.Fatalf("not linked: %+v", run)
	}
	stretch := todoNow(s, todo.ID).ExternalRun.UpdatedAt
	ext.setRead(clubRead("idle", clubMsg{Role: "assistant", At: stretch.Format(time.RFC3339), Text: "Looks good."}))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID); got.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone {
		t.Fatalf("idle did not finish: %+v", got.ExternalRun)
	}

	// The owner asks for more on the same session with no todo_id: the to-do that followed it follows it again.
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewRework; return true }); err != nil {
		t.Fatal(err)
	}
	clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "Also check errors"})
	again := todoNow(s, todo.ID)
	if again.ExternalRun == nil || again.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning || !again.ExternalRun.UpdatedAt.After(stretch) {
		t.Fatalf("a new stretch did not start: %+v", again.ExternalRun)
	}
	// The old answer is still the latest message, from before this stretch: not the new reply.
	ext.setRead(clubRead("", clubMsg{Role: "assistant", At: stretch.Add(-time.Hour).Format(time.RFC3339), Text: "Looks good."}))
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("an earlier reply finished the new stretch: %s", got)
	}
}

// Starting a run follows it by default. An explicit opt-out, a failed start, and a send to an unfollowed session
// leave the task ledger untouched.
func TestClubAgentTrackingIsOptional(t *testing.T) {
	s, ext := clubService(t)
	clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "hi"})
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it", "todo_id": "none"})
	ext.mu.Lock()
	ext.fail = true
	ext.mu.Unlock()
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it"})
	if _, ok := s.clubAgentRunOf(clubTestKey); ok || len(s.todosOf(context.Background(), "*")) != 0 {
		t.Fatalf("an untracked call made a to-do: %+v", s.todosOf(context.Background(), "*"))
	}

	schema := func() string {
		for _, tl := range s.mcpTools(context.Background(), true) {
			if tl.Name == clubAgentStartTool {
				return string(tl.InputSchema)
			}
		}
		return ""
	}
	setSettings(t, s, func(v *Settings) { v.TodosV2, v.TasksKernel.state = ptr(false), labsOff })
	if got := schema(); !strings.Contains(got, `"todo_id"`) || !strings.Contains(got, `"todo_title"`) || !strings.Contains(got, `"account_id"`) ||
		!strings.Contains(got, `"required":["account_id","text"]`) {
		t.Fatalf("schema with saved Tasks Labs opt-outs: %s", got)
	}
	ext.mu.Lock()
	ext.fail = false
	ext.mu.Unlock()
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it"})
	if _, ok := s.clubAgentRunOf(clubTestKey); !ok {
		t.Fatal("a saved Labs opt-out blocked default tracking")
	}
}

func TestTakeClubAgentBindingKeepsOtherCallsByteForByte(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{clubAgentSendTool, `{"session_key":"k","text":"hi"}`},
		{clubAgentSendTool, `{"session_key":"k","todo_id":"a","todo_id":"b"}`}, // the gate refuses repeated fields as sent
		{"club_agents_list", `{"todo_id":"a"}`},
		{clubAgentStartTool, `[1]`},
	} {
		b, out := takeClubAgentBinding(tc.name, json.RawMessage(tc.args))
		if string(out) != tc.args || b != (clubAgentBinding{}) {
			t.Errorf("%s %s → %s %+v", tc.name, tc.args, out, b)
		}
	}
	b, out := takeClubAgentBinding(clubAgentStartTool, json.RawMessage(`{"account_id":"a","text":"t","todo_title":" Port it ","todo_id":""}`))
	if b.todoTitle != "Port it" || b.todoID != "" || string(out) != `{"account_id":"a","text":"t"}` {
		t.Fatalf("got %+v %s", b, out)
	}
}

func TestClubAgentStartedKey(t *testing.T) {
	res := proto.TextResult(`已新开会话：{"title":"x {y}","session_key":"agent:p:a:s"}`, false) // i18n-ignore
	if got := clubAgentStartedKey(res); got != "agent:p:a:s" {
		t.Fatalf("got %q", got)
	}
	if got := clubAgentStartedKey(proto.TextResult("no session", false)); got != "" {
		t.Fatalf("got %q", got)
	}
}

// clubAfterDue makes every finished run's session due to be read again, as if clubAgentAfterDoneEvery had passed.
func clubAfterDue(s *Service) {
	r := &s.clubAgents
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, a := range r.after {
		a.readAt = time.Time{}
		r.after[k] = a
	}
}

// clubForget is a manager that restarted: what the poller remembered is gone, the to-dos are not.
func clubForget(s *Service) {
	r := &s.clubAgents
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started, r.seen, r.after = nil, nil, nil
}

// clubReviewed is the supervisor acting on a review wake: it sends the work back and its wake is consumed.
func clubReviewed(t *testing.T, s *Service, id string) {
	t.Helper()
	if _, _, err := s.updateSupervision(context.Background(), id, func(v *Supervision) bool { v.State = reviewRework; return true }); err != nil {
		t.Fatal(err)
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.pending {
		if strings.HasPrefix(k, id+"|") {
			delete(b.pending, k)
		}
	}
}

func clubStarted(t *testing.T, s *Service) (Todo, time.Time) {
	t.Helper()
	if res := clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Write the plan"}); res.IsError {
		t.Fatalf("start: %+v", res)
	}
	todo, ok := s.clubAgentRunOf(clubTestKey)
	if !ok {
		t.Fatal("the start is not followed")
	}
	supervised(t, s, todo.ID)
	return todo, todoNow(s, todo.ID).ExternalRun.UpdatedAt
}

// The connector says running, even with text on the latest turn: the run stays running however often it is read;
// its done is taken at once and asks for review once.
func TestClubAgentExplicitRunningThenDone(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	todo, stretch := clubStarted(t, s)
	base := pendingCount(s, todo.ID)

	ext.setRead(clubRead("running", clubMsg{Role: "assistant", At: stretch.Add(time.Second).Format(time.RFC3339), Text: "OK, on it."}))
	for range 3 {
		s.pollClubAgentRuns(ctx)
	}
	if got := todoNow(s, todo.ID); got.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning || pendingCount(s, todo.ID) != base {
		t.Fatalf("explicit running: run=%+v pending=%v", got.ExternalRun, pendingKinds(s, todo.ID))
	}
	ext.setRead(clubRead("done", clubMsg{Role: "assistant", At: stretch.Add(time.Hour).Format(time.RFC3339), Text: "The plan is ready."}))
	s.pollClubAgentRuns(ctx)
	got := todoNow(s, todo.ID)
	if got.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone || got.ExternalRun.Summary != "The plan is ready." ||
		!clubHasKind(s, todo.ID, sigReview) {
		t.Fatalf("explicit done: run=%+v pending=%v", got.ExternalRun, pendingKinds(s, todo.ID))
	}
	reviews := pendingCount(s, todo.ID)
	s.pollClubAgentRuns(ctx)
	clubAfterDue(s)
	s.pollClubAgentRuns(ctx) // read again after it finished: the same answer changes nothing
	if again := todoNow(s, todo.ID); *again.ExternalRun != *got.ExternalRun || pendingCount(s, todo.ID) != reviews {
		t.Fatalf("a finished run moved: %+v pending=%v", again.ExternalRun, pendingKinds(s, todo.ID))
	}
}

// The reported bug: an Agent (claude_duet) acknowledges at once, with no state from the connector, and posts the
// result from a background job much later. The acknowledgement finishes the run as before (a synchronous Agent is
// read the same way), but the session is still read now and then: the late result follows the to-do again, updates
// it and asks the supervisor for a review again.
func TestClubAgentAsyncAnswerAfterAcknowledgementWakesAgain(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	todo, stretch := clubStarted(t, s)

	ack := clubMsg{Role: "assistant", At: stretch.Add(10 * time.Second).Format(time.RFC3339), Text: "好，就按你给的这份资料来做方案，不读仓库。"} // i18n-ignore
	ext.setRead(clubRead("", ack))
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	first := todoNow(s, todo.ID)
	if first.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone || first.ExternalRun.Summary != ack.Text || !clubHasKind(s, todo.ID, sigReview) {
		t.Fatalf("the acknowledgement: run=%+v pending=%v", first.ExternalRun, pendingKinds(s, todo.ID))
	}
	clubReviewed(t, s, todo.ID)

	// Nothing new: a finished run's session is read rarely and changes nothing.
	reads := len(ext.argsOf(clubAgentReadTool))
	s.pollClubAgentRuns(ctx)
	if len(ext.argsOf(clubAgentReadTool)) != reads {
		t.Fatal("a finished run was read again before it was due")
	}
	clubAfterDue(s)
	s.pollClubAgentRuns(ctx)
	if len(ext.argsOf(clubAgentReadTool)) != reads+1 || *todoNow(s, todo.ID).ExternalRun != *first.ExternalRun || pendingCount(s, todo.ID) != 0 {
		t.Fatalf("a quiet finished session: reads %d→%d run=%+v pending=%v", reads, len(ext.argsOf(clubAgentReadTool)),
			todoNow(s, todo.ID).ExternalRun, pendingKinds(s, todo.ID))
	}

	// Hours later the result arrives. It is not taken on one read (it may still stream): the run is followed again.
	answer := clubMsg{Role: "assistant", At: stretch.Add(3 * time.Hour).Format(time.RFC3339), Text: "方案已完成：plan.md，共 12 页。"} // i18n-ignore
	ext.setRead(clubRead("", ack, answer))
	clubAfterDue(s)
	s.pollClubAgentRuns(ctx)
	reopened := todoNow(s, todo.ID)
	if reopened.ExternalRun == nil || reopened.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning ||
		!reopened.ExternalRun.UpdatedAt.After(first.ExternalRun.UpdatedAt) {
		t.Fatalf("the late answer did not follow the run again: %+v", reopened.ExternalRun)
	}
	// The next regular read agrees: done, with the answer, and the supervisor is asked to review again.
	s.pollClubAgentRuns(ctx)
	done := todoNow(s, todo.ID)
	if done.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone || done.ExternalRun.Summary != answer.Text ||
		done.Supervision.State != reviewPending || !clubHasKind(s, todo.ID, sigReview) {
		t.Fatalf("the answer: run=%+v ledger=%+v pending=%v", done.ExternalRun, done.Supervision, pendingKinds(s, todo.ID))
	}
	// And it is not taken again.
	reviews := pendingCount(s, todo.ID)
	clubAfterDue(s)
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID); *got.ExternalRun != *done.ExternalRun || pendingCount(s, todo.ID) != reviews {
		t.Fatalf("the same answer moved the run again: %+v pending=%v", got.ExternalRun, pendingKinds(s, todo.ID))
	}
}

// After a restart the poller has forgotten which message a finished run ended on: the run's summary and time stand
// in. The same acknowledgement reopens nothing; a later answer does. An owner's own message, with no answer yet, does not.
func TestClubAgentLateAnswerAfterRestart(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	todo, stretch := clubStarted(t, s)
	ack := clubMsg{Role: "assistant", At: stretch.Add(10 * time.Second).Format(time.RFC3339), Text: "On it; I will post the plan here."}
	ext.setRead(clubRead("", ack))
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	first := todoNow(s, todo.ID).ExternalRun
	if first.Status != assistantwire.TodoExternalRunStatusDone {
		t.Fatalf("the acknowledgement: %+v", first)
	}

	clubForget(s)
	s.pollClubAgentRuns(ctx)
	ext.setRead(clubRead("", ack, clubMsg{Role: "user", At: stretch.Add(time.Hour).Format(time.RFC3339), Text: "any news?"}))
	clubAfterDue(s)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun; *got != *first {
		t.Fatalf("the same acknowledgement or the owner's message reopened the run: %+v", got)
	}

	clubForget(s)
	ext.setRead(clubRead("idle", clubMsg{Role: "assistant", At: stretch.Add(2 * time.Hour).Format(time.RFC3339), Text: "The plan is ready."}))
	s.pollClubAgentRuns(ctx) // an explicit idle with a new answer: reopened and finished on the same read
	got := todoNow(s, todo.ID).ExternalRun
	if got.Status != assistantwire.TodoExternalRunStatusDone || got.Summary != "The plan is ready." || !got.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("the late answer after a restart: %+v", got)
	}
}

// A session whose own turn is idle while background work it started still runs is not done; nor is a reply that
// still streams. The run finishes when the work does.
func TestClubAgentIdleWithBackgroundWorkKeepsRunning(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	todo, stretch := clubStarted(t, s)
	ack := clubMsg{Role: "assistant", At: stretch.Add(10 * time.Second).Format(time.RFC3339), Text: "Started a background job."}
	read := clubRead("idle", ack)
	read["background_tasks"] = []map[string]any{{"id": "job_1", "status": "running"}}
	ext.setRead(read)
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("idle with a background job running read as %s", got)
	}
	streaming := clubRead("", clubMsg{Role: "assistant", At: stretch.Add(time.Minute).Format(time.RFC3339), Text: "The plan so far", Status: "streaming"})
	ext.setRead(streaming)
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("a streaming reply read as %s", got)
	}
	read["background_tasks"] = []map[string]any{{"id": "job_1", "status": "completed"}}
	read["messages"] = []clubMsg{{Role: "assistant", At: stretch.Add(time.Hour).Format(time.RFC3339), Text: "Done: plan.md."}}
	ext.setRead(read)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun; got.Status != assistantwire.TodoExternalRunStatusDone || got.Summary != "Done: plan.md." {
		t.Fatalf("finished background work: %+v", got)
	}
}

func TestClubAgentLateTurn(t *testing.T) {
	finishedAt := time.Date(2026, 12, 1, 10, 0, 30, 0, time.UTC)
	run := assistantwire.TodoExternalRun{Source: clubAgentRunSource, RunID: clubTestKey, Status: assistantwire.TodoExternalRunStatusDone, Summary: "On it.", UpdatedAt: finishedAt}
	turn := func(state, id, text string, at time.Time) (clubagentread.Turn, bool) {
		raw, _ := json.Marshal(map[string]any{"state": state, "messages": []map[string]any{{"id": id, "role": "assistant", "at": at.Format(time.RFC3339), "text": text}}})
		obs, explicit, _ := clubagentread.Observe(proto.TextResult(string(raw), false), time.Time{})
		return obs, explicit
	}
	same, _ := turn("", "m1", "On it.", finishedAt.Add(-time.Minute))
	known := clubAgentAfter{mark: same.Mark(), known: true}
	for _, tc := range []struct {
		name            string
		after           clubAgentAfter
		state, id, text string
		at              time.Time
		want            bool
	}{
		{"same message", known, "", "m1", "On it.", finishedAt.Add(-time.Minute), false},
		{"same message, idle", known, "idle", "m1", "On it.", finishedAt.Add(-time.Minute), false},
		{"new message", known, "", "m2", "Here it is.", finishedAt.Add(time.Hour), true},
		{"new empty message", known, "", "m2", " ", finishedAt.Add(time.Hour), false},
		{"working again", known, "busy", "m1", "On it.", finishedAt.Add(-time.Minute), true},
		{"waiting now", known, "needs_confirmation", "m1", "On it.", finishedAt.Add(-time.Minute), true},
		{"restart, same summary", clubAgentAfter{}, "", "m1", "On it.", finishedAt.Add(-time.Minute), false},
		{"restart, new answer", clubAgentAfter{}, "", "m2", "Here it is.", finishedAt.Add(time.Hour), true},
		{"restart, older other text", clubAgentAfter{}, "", "m0", "Something earlier.", finishedAt.Add(-time.Hour), false},
	} {
		obs, explicit := turn(tc.state, tc.id, tc.text, tc.at)
		if got := clubAgentLateTurn(run, tc.after, obs, explicit); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
