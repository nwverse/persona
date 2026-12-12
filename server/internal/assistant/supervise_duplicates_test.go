//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDuplicateHintsTodoPRURL(t *testing.T) {
	task := PlanTask{Title: "Coordinate release", Prompt: "Follow up on #1234"}
	for _, tc := range []struct {
		name  string
		prURL string
		done  bool
		want  bool
	}{
		{name: "open with idle agent", prURL: "https://github.com/example/project/pull/1234", want: true},
		{name: "completed", prURL: "https://github.com/example/project/pull/1234", done: true},
		{name: "different PR", prURL: "https://github.com/example/project/pull/5678"},
		{name: "no PR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			todo := Todo{ID: "existing", Title: "Repair upload parser", Notes: "Improve parsing.", PRURL: tc.prURL,
				Agents: []TodoAgent{{MachineID: "box", SessionID: "idle-agent"}}}
			if tc.done {
				todo.DoneAt = new(time.Now())
			}
			hints := duplicateHints(task, []Todo{todo}, []proto.Session{{
				MachineID: "box", SessionID: "idle-agent", State: proto.StateIdle,
			}}, nil)
			if !tc.want {
				if len(hints) != 0 {
					t.Fatalf("unexpected duplicate hints: %v", hints)
				}
				return
			}
			if len(hints) != 1 || !strings.Contains(hints[0], todo.ID) || !strings.Contains(hints[0], "#1234") {
				t.Fatalf("want one hint for %s and #1234, got %v", todo.ID, hints)
			}
		})
	}
}

func TestTaskPlanSaysDuplicatesForTodoPRURL(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	todo, err := s.createTodo(ctx, "Repair upload parser", "Improve parsing.", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].PRURL = "https://github.com/example/project/pull/1234"
	s.todos.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Coordinate release", "prompt": "Follow up on #1234", "machine": "box", "cwd": "/code/app",
		"readonly": true, "why": "The repository is on this computer.", "permission": "plan",
	}}})
	res, err := s.toolTaskPlan(ctx, "conv1", raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "Possible duplicates") || !strings.Contains(res, todo.ID) || !strings.Contains(res, "#1234") {
		t.Fatalf("missing PR-linked to-do duplicate warning: %s", res)
	}
	waitFor(t, "the new task", func() bool { return todoCount(s) == 2 })
}

// agent_start names work like it on the same computer from another conversation, with the ids agent_send needs and
// who supervises it, and still starts; another computer's work, or a to-do it says it is distinct from, is no
// duplicate (#30249).
func TestAgentStartHintsOtherConversationsWork(t *testing.T) {
	for name, c := range map[string]struct {
		machine        string
		distinct, want bool
	}{"same computer": {"box", false, true}, "another computer": {"mac", false, false}, "distinct": {"box", true, false}} {
		t.Run(name, func(t *testing.T) {
			s, f := newQuietService(t)
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.mu.Lock()
			f.sessions["mac"] = nil
			f.mu.Unlock()
			todo, err := s.createTodo(context.Background(), "Sign in to the example site", "notes", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.linkTodoAgent(context.Background(), todo.ID, "box", "main0001", todo.Title, "/code/app", "claude"); err != nil {
				t.Fatal(err)
			}
			f.setSessions("box", proto.Session{SessionID: "main0001", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking})
			args := map[string]any{"machine": c.machine, "cwd": "/code/app", "prompt": "Sign in to the example site with the saved profile"}
			if c.distinct {
				args["distinct_from"] = []map[string]string{{"todo_id": todo.ID, "reason": "another account"}}
			}
			res, err := runJSON(t, s, "lead1", "agent_start", args)
			if err != nil || !strings.HasPrefix(res, "Started on ") {
				t.Fatalf("the start: %q, %v", res, err)
			}
			hinted := strings.Contains(res, "Possible duplicates on this computer") && strings.Contains(res, "to-do "+todo.ID) &&
				strings.Contains(res, "supervised by the main conversation (conv1): agent_send machine=box session_id=main0001")
			if hinted != c.want || !c.want && strings.Contains(res, "Possible duplicates") {
				t.Fatalf("hint %v, want %v: %s", hinted, c.want, res)
			}
		})
	}
}

// A start on its way (its hand-off card out, no to-do yet) shows in other conversations' starts on that computer
// until it returns, never in its own conversation's (#30249).
func TestStartDuplicatesCountStartsOnTheirWay(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	done := s.agentStarting(&startingAgent{machine: "box", cwd: "/code/app", conversation: "conv1",
		title: "Sign in to the example site", since: time.Now(), asks: true})
	start := PlanTask{Machine: "box", Cwd: "/code/app", Title: "Sign in to the example site again", Prompt: "Sign in"}
	if got := s.startDuplicates(ctx, "lead1", start, nil); !strings.Contains(got,
		"another conversation, the main conversation (conv1), is starting an Agent here (it may be waiting for the owner's approval)") {
		t.Fatalf("the start on its way is missing: %q", got)
	}
	elsewhere := start
	elsewhere.Machine = "mac"
	if got := s.startDuplicates(ctx, "conv1", start, nil) + s.startDuplicates(ctx, "lead1", elsewhere, nil); got != "" {
		t.Fatalf("its own conversation or another computer was hinted: %q", got)
	}
	done()
	if got := s.startDuplicates(ctx, "lead1", start, nil); got != "" {
		t.Fatalf("a start that returned is still hinted: %q", got)
	}
}
