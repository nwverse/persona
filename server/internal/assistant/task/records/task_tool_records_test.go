package records

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeDecisionStore struct {
	platform.Store
	decisions []db.TodoDecisionRow
	listErr   error
}

func (s *fakeDecisionStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return s.decisions, s.listErr
}

type fakeOutboundGate struct {
	refused bool
	outcome string
	err     error
	asked   []string
}

func (g *fakeOutboundGate) Confirm(_ context.Context, machine, self, tool, _, summary string, _ json.RawMessage) (bool, string, error) {
	g.asked = append(g.asked, tool+" "+machine+"/"+self+" "+summary)
	if g.err != nil {
		return false, g.outcome, g.err
	}
	if g.refused {
		return false, g.outcome, nil
	}
	return true, "", nil
}

type fakeLinkService struct {
	links  []assistantwire.TaskLinkRecord
	writes *[]string
}

func (l *fakeLinkService) List(context.Context, string) ([]assistantwire.TaskLinkRecord, error) {
	return l.links, nil
}

func (l *fakeLinkService) Save(_ context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error) {
	verb := "update"
	if create {
		verb = "add"
	}
	*l.writes = append(*l.writes, verb+" link "+id+" "+in.URL)
	return assistantwire.TaskLinkRecord{ID: "link-1", URL: in.URL}, nil
}

func (l *fakeLinkService) Delete(_ context.Context, taskID, linkID string) error {
	*l.writes = append(*l.writes, "remove link "+taskID+" "+linkID)
	return nil
}

// fakeHost is the record tools' Host in their tests: the platform's fake, one task (task-1, open unless closed says
// otherwise), optional decision-store backing, and the writes the tools asked for, in order.
type fakeHost struct {
	*platformtest.FakeBase
	closed     bool
	noDecision bool
	gates      []assistantwire.TaskGateRecord
	decisions  *fakeDecisionStore
	linksSvc   *fakeLinkService
	gate       *fakeOutboundGate
	writes     []string
}

var errNoTask = errors.New("no such task")

func (h *fakeHost) Store() platform.Store {
	if h.noDecision {
		return h.FakeBase.Store()
	}
	return h.decisions
}

func (h *fakeHost) ToolTask(_ context.Context, id assistantwire.TaskID) (string, string, bool, error) {
	if strings.TrimSpace(string(id)) != "task-1" {
		return "", "", false, errNoTask
	}
	return "task-1", "Fix the login crash", h.closed, nil
}

func (h *fakeHost) TaskGates(_ context.Context, id string) ([]assistantwire.TaskGateRecord, error) {
	return h.gates, nil
}

func (h *fakeHost) AddTaskGate(_ context.Context, id string, in assistantwire.TaskGateInput) (assistantwire.TaskGateRecord, error) {
	h.writes = append(h.writes, "add gate "+id+" "+string(in.Kind)+" "+in.Target)
	return assistantwire.TaskGateRecord{ID: "gate-9", Kind: in.Kind, Target: in.Target}, nil
}

func (h *fakeHost) FinishTaskGate(_ context.Context, id, blocker string, satisfied bool) error {
	verb := "remove"
	if satisfied {
		verb = "satisfy"
	}
	h.writes = append(h.writes, verb+" gate "+id+" "+blocker)
	return nil
}

func (h *fakeHost) SaveTaskDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	h.writes = append(h.writes, "record decision "+row.TodoID+" "+row.Question+" "+row.Choice)
	return true, nil
}

func (h *fakeHost) PutTaskExternalRun(_ context.Context, id string, run assistantwire.TodoExternalRun, mode string) (assistantwire.TaskWritten, bool, error) {
	h.writes = append(h.writes, mode+" run "+id+" "+run.Source+"/"+string(run.RunID))
	return assistantwire.TaskWritten{ID: assistantwire.TaskID(id)}, true, nil
}

func (h *fakeHost) ClearTaskExternalRun(_ context.Context, id string) (assistantwire.TaskWritten, bool, error) {
	h.writes = append(h.writes, "unlink run "+id)
	return assistantwire.TaskWritten{ID: assistantwire.TaskID(id)}, false, nil
}

func newFake(t *testing.T) (*Component, *fakeHost) {
	base := platformtest.NewBase(t)
	h := &fakeHost{
		FakeBase:  base,
		decisions: &fakeDecisionStore{Store: base.Store()},
		gate:      &fakeOutboundGate{outcome: proto.OutcomeDeclined},
	}
	h.linksSvc = &fakeLinkService{writes: &h.writes}
	c := New(
		h,
		WithLinks(h.linksSvc),
		WithOutboundGate(func() OutboundConfirmer { return h.gate }),
	)
	return c, h
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package").
func TestNewTakesNoService(t *testing.T) {
	c, _ := newFake(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
}

type toolFunc func(c *Component, ctx context.Context, machine, self string, args json.RawMessage) (string, error)

func run(t *testing.T, c *Component, tool toolFunc, args string) (string, error) {
	t.Helper()
	return tool(c, t.Context(), "m1", "s1", json.RawMessage(args))
}

// The tools read their arguments strictly and name the task first: an unknown field or an unknown task changes nothing
// and asks the owner nothing.
func TestRecordToolsRefuseBadArgumentsAndUnknownTasks(t *testing.T) {
	for name, tool := range map[string]toolFunc{
		"task_gates": (*Component).GatesTool, "task_links": (*Component).LinksTool,
		"task_decisions": (*Component).DecisionsTool, "task_external_run": (*Component).ExternalRunTool,
	} {
		t.Run(name, func(t *testing.T) {
			c, h := newFake(t)
			if _, err := run(t, c, tool, `{"id":"task-1","action":"list","bogus":1}`); err == nil || !strings.HasPrefix(err.Error(), "arguments: ") || !strings.Contains(err.Error(), "\nparams: ") {
				t.Fatalf("an unknown field: err = %v", err)
			}
			action := `"list"`
			if name == "task_external_run" {
				action = `"unlink"`
			}
			if _, err := run(t, c, tool, `{"id":"task-2","action":`+action+`}`); !errors.Is(err, errNoTask) {
				t.Fatalf("an unknown task: err = %v", err)
			}
			if len(h.gate.asked) != 0 || len(h.writes) != 0 {
				t.Fatalf("asked %v, wrote %v", h.gate.asked, h.writes)
			}
		})
	}
}

func TestGatesToolListsAndChangesGatesOnceAllowed(t *testing.T) {
	c, h := newFake(t)
	h.gates = []assistantwire.TaskGateRecord{{ID: "gate-1", Target: "task-0"}}
	out, err := run(t, c, (*Component).GatesTool, `{"id":" task-1 ","action":"list"}`)
	var listed assistantwire.TaskGatesReply
	if err != nil || json.Unmarshal([]byte(out), &listed) != nil || len(listed.Gates) != 1 || listed.Gates[0].ID != "gate-1" {
		t.Fatalf("list = %s, %v", out, err)
	}
	if len(h.gate.asked) != 0 {
		t.Fatalf("a list asked the owner: %v", h.gate.asked)
	}

	out, err = run(t, c, (*Component).GatesTool, `{"id":"task-1","action":"add","kind":"todo_done","target":"task-0"}`)
	if err != nil || !strings.Contains(out, `"gate":{"id":"gate-9","kind":"todo_done","target":"task-0"`) {
		t.Fatalf("add = %s, %v", out, err)
	}
	for _, action := range []string{"remove", "satisfy"} {
		if out, err := run(t, c, (*Component).GatesTool, `{"id":"task-1","action":"`+action+`","gate_id":" gate-1 "}`); err != nil || out != `{"ok":true}` {
			t.Fatalf("%s = %s, %v", action, out, err)
		}
	}
	want := []string{"add gate task-1 todo_done task-0", "remove gate task-1 gate-1", "satisfy gate task-1 gate-1"}
	if !slices.Equal(h.writes, want) {
		t.Fatalf("writes = %q, want %q", h.writes, want)
	}
	if len(h.gate.asked) != 3 || h.gate.asked[0] != "task_gates m1/s1 Fix the login crash" {
		t.Fatalf("asked = %q", h.gate.asked)
	}
}

// What the tool can refuse by itself it refuses before it asks the owner; what the owner does not allow is not written.
func TestGatesToolRefusesBeforeAskingAndWritesNothingNotAllowed(t *testing.T) {
	c, h := newFake(t)
	wantDeclined := outboundonce.NotDone(proto.OutcomeDeclined, "The user did not allow it on the phone: nothing changed.", "nothing changed")
	for args, want := range map[string]string{
		`{"id":"task-1","action":"remove"}`:                     "gate_id is required",
		`{"id":"task-1","action":"satisfy","gate_id":"  "}`:     "gate_id is required",
		`{"id":"task-1","action":"close"}`:                      "action must be list, add, remove or satisfy",
		`{"id":"task-1","action":"add","kind":"todo_done"}`:     "",
		`{"id":"task-1","action":"remove","gate_id":"gate-1"}`:  "",
		`{"id":"task-1","action":"satisfy","gate_id":"gate-1"}`: "",
	} {
		h.closed, h.gate.refused, h.gate.asked = false, true, nil
		out, err := run(t, c, (*Component).GatesTool, args)
		switch {
		case want != "" && (err == nil || err.Error() != want || len(h.gate.asked) != 0):
			t.Errorf("%s: err = %v, asked %v; want %q before asking", args, err, h.gate.asked, want)
		case want == "" && (err != nil || out != wantDeclined || len(h.gate.asked) != 1):
			t.Errorf("%s: = %q, %v, asked %v; want %q", args, out, err, h.gate.asked, wantDeclined)
		}
	}
	h.closed, h.gate.refused, h.gate.asked = true, false, nil
	if _, err := run(t, c, (*Component).GatesTool, `{"id":"task-1","action":"add","kind":"todo_done"}`); !errors.Is(err, db.ErrTodoCompleted) || len(h.gate.asked) != 0 {
		t.Fatalf("add to a closed task: err = %v, asked %v", err, h.gate.asked)
	}
	if out, err := run(t, c, (*Component).GatesTool, `{"id":"task-1","action":"remove","gate_id":"gate-1"}`); err != nil || out != `{"ok":true}` {
		t.Fatalf("remove from a closed task = %s, %v", out, err)
	}
	if want := []string{"remove gate task-1 gate-1"}; !slices.Equal(h.writes, want) {
		t.Fatalf("writes = %q, want %q", h.writes, want)
	}
}

func TestLinksToolKeepsLinksFromOutwardConversations(t *testing.T) {
	c, h := newFake(t)
	h.linksSvc.links = []assistantwire.TaskLinkRecord{{ID: "link-0", URL: "https://example.com/a"}}
	if out, err := run(t, c, (*Component).LinksTool, `{"id":"task-1","action":"list"}`); err != nil || !strings.Contains(out, `"url":"https://example.com/a"`) {
		t.Fatalf("list = %s, %v", out, err)
	}
	if out, err := c.LinksTool(requestrole.WithOutward(t.Context()), "m1", "s1", json.RawMessage(`{"id":"task-1","action":"list"}`)); err == nil || out != "" {
		t.Fatalf("an outward conversation's list = %s, %v", out, err)
	}
	for _, args := range []string{
		`{"id":"task-1","action":"add","link":{"url":"https://example.com/b"}}`,
		`{"id":"task-1","action":"update","link":{"id":"link-0","url":"https://example.com/c"}}`,
		`{"id":"task-1","action":"remove","link":{"id":"link-0"}}`,
	} {
		if _, err := run(t, c, (*Component).LinksTool, args); err != nil {
			t.Fatalf("%s: %v", args, err)
		}
	}
	want := []string{"add link task-1 https://example.com/b", "update link task-1 https://example.com/c", "remove link task-1 link-0"}
	if !slices.Equal(h.writes, want) {
		t.Fatalf("writes = %q, want %q", h.writes, want)
	}
	wantDeclined := outboundonce.NotDone(proto.OutcomeDeclined, "The user did not allow it on the phone: nothing changed.", "nothing changed")
	h.writes, h.gate.asked, h.gate.refused = nil, nil, true
	if out, err := run(t, c, (*Component).LinksTool, `{"id":"task-1","action":"remove","link":{"id":"link-0"}}`); err != nil || out != wantDeclined || len(h.writes) != 0 {
		t.Fatalf("a refused remove = %q, %v, wrote %v", out, err, h.writes)
	}
	if _, err := run(t, c, (*Component).LinksTool, `{"id":"task-1","action":"move"}`); err == nil || err.Error() != "action must be list, add, update or remove" {
		t.Fatalf("an unknown action: %v", err)
	}
	if len(h.gate.asked) != 1 {
		t.Fatalf("asked = %q", h.gate.asked)
	}
}

func TestDecisionsToolNeedsTheStoreAndAQuestionAndChoice(t *testing.T) {
	c, h := newFake(t)
	if out, err := run(t, c, (*Component).DecisionsTool, `{"id":"task-1","action":"list"}`); err != nil || out != `{"decisions":[]}` {
		t.Fatalf("no decisions = %s, %v", out, err)
	}
	if _, err := run(t, c, (*Component).DecisionsTool, `{"id":"task-1","action":"record","question":" ","choice":"yes"}`); err == nil ||
		err.Error() != "question and choice are required to record an outcome" || len(h.gate.asked) != 0 {
		t.Fatalf("an empty question: %v, asked %v", err, h.gate.asked)
	}
	out, err := run(t, c, (*Component).DecisionsTool, `{"id":"task-1","action":"record","question":"Ship it?","choice":" yes ","reason":"green"}`)
	if err != nil || !strings.Contains(out, `"inserted":true`) || !strings.Contains(out, `"choice":"yes"`) {
		t.Fatalf("record = %s, %v", out, err)
	}
	if want := []string{"record decision task-1 Ship it? yes"}; !slices.Equal(h.writes, want) || len(h.gate.asked) != 1 {
		t.Fatalf("writes = %q, asked %q", h.writes, h.gate.asked)
	}
	h.noDecision = true
	for _, action := range []string{"list", "record", "forget"} {
		if _, err := run(t, c, (*Component).DecisionsTool, `{"id":"task-1","action":"`+action+`","question":"q","choice":"c"}`); err == nil ||
			err.Error() != "decisions need the hub's database" {
			t.Fatalf("%s without the store: %v", action, err)
		}
	}
	if len(h.gate.asked) != 1 || len(h.writes) != 1 {
		t.Fatalf("without the store: asked %q, wrote %q", h.gate.asked, h.writes)
	}
}

func TestNewTaskDecisionTrimsClipsRunesAndTruncatesMicrosecond(t *testing.T) {
	longCJK := "  " + strings.Repeat("界", decisionTextMax+5) + "  "
	row := newTaskDecision("task-1", longCJK, "  yes  ", "  "+strings.Repeat("a", decisionTextMax+2)+" ", "m1", "s1")
	if !strings.HasPrefix(row.ID, "dec_") || len(row.ID) != len("dec_")+16 {
		t.Fatalf("ID = %q, want dec_ + 16 hex chars", row.ID)
	}
	if row.TodoID != "task-1" || row.Source != db.DecisionOutcome || row.SourceMachine != "m1" || row.SourceSession != "s1" {
		t.Fatalf("metadata = %+v", row)
	}
	if !utf8.ValidString(row.Question) || !strings.HasSuffix(row.Question, "…") || utf8.RuneCountInString(row.Question) != decisionTextMax+1 {
		t.Fatalf("Question clipped runes = %d valid=%v suffix=%q", utf8.RuneCountInString(row.Question), utf8.ValidString(row.Question), row.Question[len(row.Question)-3:])
	}
	if row.Choice != "yes" {
		t.Fatalf("Choice = %q, want yes", row.Choice)
	}
	if !strings.HasSuffix(row.Reason, "…") || utf8.RuneCountInString(row.Reason) != decisionTextMax+1 {
		t.Fatalf("Reason clipped runes = %d", utf8.RuneCountInString(row.Reason))
	}
	if row.CreatedAt.Location() != time.UTC || !row.CreatedAt.Equal(row.CreatedAt.Truncate(time.Microsecond)) {
		t.Fatalf("CreatedAt = %v, want UTC truncated to microsecond", row.CreatedAt)
	}
}

func TestExternalRunToolLinksUpdatesAndUnlinks(t *testing.T) {
	c, h := newFake(t)
	if _, err := run(t, c, (*Component).ExternalRunTool, `{"id":"task-2","action":"upsert"}`); err == nil ||
		err.Error() != "action must be link, update or unlink" {
		t.Fatalf("an unknown action is refused before the task is read: %v", err)
	}
	for _, action := range []string{"link", "update"} {
		out, err := run(t, c, (*Component).ExternalRunTool, `{"id":"task-1","action":"`+action+`","run":{"source":"ci","run_id":"r1","status":"running","updated_at":"2026-01-02T03:04:05Z"}}`)
		if err != nil || !strings.Contains(out, `"changed":true`) || !strings.Contains(out, `"id":"task-1"`) {
			t.Fatalf("%s = %s, %v", action, out, err)
		}
	}
	if out, err := run(t, c, (*Component).ExternalRunTool, `{"id":"task-1","action":"unlink"}`); err != nil || !strings.Contains(out, `"changed":false`) {
		t.Fatalf("unlink = %s, %v", out, err)
	}
	want := []string{"link run task-1 ci/r1", "update run task-1 ci/r1", "unlink run task-1"}
	if !slices.Equal(h.writes, want) || len(h.gate.asked) != 3 || h.gate.asked[2] != "task_external_run m1/s1 Fix the login crash" {
		t.Fatalf("writes = %q, asked %q", h.writes, h.gate.asked)
	}
	wantDeclined := outboundonce.NotDone(proto.OutcomeDeclined, "The user did not allow it on the phone: nothing changed.", "nothing changed")
	h.gate.refused, h.writes = true, nil
	if out, err := run(t, c, (*Component).ExternalRunTool, `{"id":"task-1","action":"unlink"}`); err != nil || out != wantDeclined || len(h.writes) != 0 {
		t.Fatalf("a refused unlink = %q, %v, wrote %v", out, err, h.writes)
	}
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	wantUnanswered := outboundonce.NotDone("", "The user did not allow it on the phone: nothing changed.", "nothing changed")

	t.Run("nil component and nil host", func(t *testing.T) {
		for _, c := range []*Component{nil, New(nil, nil, WithLinks(nil), WithOutboundGate(nil))} {
			for name, tool := range map[string]toolFunc{
				"task_gates":        (*Component).GatesTool,
				"task_links":        (*Component).LinksTool,
				"task_decisions":    (*Component).DecisionsTool,
				"task_external_run": (*Component).ExternalRunTool,
			} {
				if _, err := run(t, c, tool, `{"id":"task-1","action":"list"}`); !errors.Is(err, errHostUnavailable) {
					t.Fatalf("%s on nil host/component: err = %v, want %v", name, err, errHostUnavailable)
				}
			}
		}
	})

	t.Run("omitted options and nil outbound gate fail closed on every write", func(t *testing.T) {
		for _, mode := range []string{"omitted", "nil-option", "nil-gate-fn", "nil-gate-return"} {
			t.Run(mode, func(t *testing.T) {
				base := platformtest.NewBase(t)
				h := &fakeHost{
					FakeBase:  base,
					decisions: &fakeDecisionStore{Store: base.Store()},
				}
				links := &fakeLinkService{writes: &h.writes}
				var c *Component
				switch mode {
				case "omitted":
					c = New(h)
				case "nil-option":
					c = New(h, nil, WithLinks(links), WithOutboundGate(nil))
				case "nil-gate-fn":
					c = New(h, WithLinks(links), WithOutboundGate(nil))
				case "nil-gate-return":
					c = New(h, WithLinks(links), WithOutboundGate(func() OutboundConfirmer { return nil }))
				}
				writes := []struct {
					name string
					tool toolFunc
					args string
				}{
					{"gates add", (*Component).GatesTool, `{"id":"task-1","action":"add","kind":"todo_done","target":"task-0"}`},
					{"gates remove", (*Component).GatesTool, `{"id":"task-1","action":"remove","gate_id":"gate-1"}`},
					{"gates satisfy", (*Component).GatesTool, `{"id":"task-1","action":"satisfy","gate_id":"gate-1"}`},
					{"links add", (*Component).LinksTool, `{"id":"task-1","action":"add","link":{"url":"https://example.com/a"}}`},
					{"links update", (*Component).LinksTool, `{"id":"task-1","action":"update","link":{"id":"link-1","url":"https://example.com/b"}}`},
					{"links remove", (*Component).LinksTool, `{"id":"task-1","action":"remove","link":{"id":"link-1"}}`},
					{"decisions record", (*Component).DecisionsTool, `{"id":"task-1","action":"record","question":"Ship?","choice":"yes"}`},
					{"external run link", (*Component).ExternalRunTool, `{"id":"task-1","action":"link","run":{"source":"ci","run_id":"r1","status":"running"}}`},
					{"external run update", (*Component).ExternalRunTool, `{"id":"task-1","action":"update","run":{"source":"ci","run_id":"r1","status":"done"}}`},
					{"external run unlink", (*Component).ExternalRunTool, `{"id":"task-1","action":"unlink"}`},
				}
				for _, tc := range writes {
					out, err := run(t, c, tc.tool, tc.args)
					if err != nil || out != wantUnanswered {
						t.Fatalf("%s: got (%q, %v), want (%q, nil)", tc.name, out, err, wantUnanswered)
					}
				}
				if len(h.writes) != 0 {
					t.Fatalf("nil outbound gate allowed writes: %q", h.writes)
				}
			})
		}
	})

	t.Run("nil links fails closed without panic", func(t *testing.T) {
		base := platformtest.NewBase(t)
		h := &fakeHost{
			FakeBase:  base,
			decisions: &fakeDecisionStore{Store: base.Store()},
			gate:      &fakeOutboundGate{},
		}
		c := New(h, WithLinks(nil), WithOutboundGate(func() OutboundConfirmer { return h.gate }))
		for _, args := range []string{
			`{"id":"task-1","action":"list"}`,
			`{"id":"task-1","action":"add","link":{"url":"https://example.com/a"}}`,
			`{"id":"task-1","action":"update","link":{"id":"link-1","url":"https://example.com/b"}}`,
			`{"id":"task-1","action":"remove","link":{"id":"link-1"}}`,
		} {
			if _, err := run(t, c, (*Component).LinksTool, args); !errors.Is(err, errLinksUnavailable) {
				t.Fatalf("%s: err = %v, want %v", args, err, errLinksUnavailable)
			}
		}
	})

	t.Run("nil store fails closed with errNoDecisionStore", func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.SetStore(nil)
		h := &fakeHost{
			FakeBase:   base,
			noDecision: true,
			gate:       &fakeOutboundGate{},
		}
		c := New(h, WithOutboundGate(func() OutboundConfirmer { return h.gate }))
		for _, args := range []string{
			`{"id":"task-1","action":"list"}`,
			`{"id":"task-1","action":"record","question":"q","choice":"c"}`,
		} {
			if _, err := run(t, c, (*Component).DecisionsTool, args); !errors.Is(err, errNoDecisionStore) {
				t.Fatalf("%s with nil store: err = %v, want %v", args, err, errNoDecisionStore)
			}
		}
		if len(h.writes) != 0 || len(h.gate.asked) != 0 {
			t.Fatalf("nil store triggered side effects: writes=%q asked=%q", h.writes, h.gate.asked)
		}
	})
}
