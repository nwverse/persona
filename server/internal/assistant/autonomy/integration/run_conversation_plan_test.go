package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A schedule that handed out work supervises it from its run conversation. That role starts a conversation's plans at
// once, so an unattended turn there must go by the schedule's own rule instead, whatever woke it. The owner's own turn
// there, Main and a direction's lead keep starting theirs.
func TestRunConversationStartsWorkOnlyUnderItsSchedulesRule(t *testing.T) {
	const run = "run-sess"
	text := func(s string, source *proto.MessageSource) proto.Item {
		if source != nil {
			s = prompts.MessageSourceText(s, source)
		}
		return proto.Item{Role: "user", Kind: proto.KindText, Text: s, TS: time.Now()}
	}
	web := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "WebFetch", ToolUseID: "w", ToolInput: json.RawMessage(`{}`)}
	done := proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "w", Text: "page"}
	supervision := text("Check the task you handed out", &proto.MessageSource{Kind: proto.SourceSupervision})
	for _, tc := range []struct {
		name    string
		session string
		round   bool         // the hub runs the schedule now
		turn    []proto.Item // the latest turn, or what follows the round's prompt
		letGo   bool         // the schedule has since moved to another conversation
		starts  bool
	}{
		{name: "a clean round", session: run, round: true, starts: true},
		{name: "a round that read a web page", session: run, round: true, turn: []proto.Item{web, done}},
		{name: "a supervision message after a web page", session: run, turn: []proto.Item{supervision, web, done}},
		{name: "another conversation's message", session: run, turn: []proto.Item{text("Go on", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "c2"})}},
		{name: "a supervision message in a conversation the schedule let go of", session: run, turn: []proto.Item{supervision}, letGo: true},
		{name: "the owner writes there", session: run, turn: []proto.Item{text("Please bump the linter too", nil)}, starts: true},
		{name: "Main woken by supervision", session: "main-sess", turn: []proto.Item{supervision, web, done}, starts: true},
		{name: "a lead that began as a run conversation", session: "lead-sess", turn: []proto.Item{supervision, web, done}, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, st := seedTrustedService(t, permissions.OrchestrationGuided)
			task := schedule.Task{ID: "deps", Title: "Dependency update", Prompt: "Update the dependencies", Repeat: schedule.RepeatDaily, Time: "03:00",
				Enabled: true, CreatedBy: "assistant", RunMachineID: "server", RunSessionID: run, RunLauncher: "claude"}
			trust, _ := json.Marshal(map[string]string{"config_fingerprint": schedule.OwnerConfigFingerprint(task)})
			task.OwnerConfigTrust = trust
			if tc.letGo {
				task.RunSessionID = "next-run"
			}
			started := func(origin, ref string) map[string]any {
				return map[string]any{"machine_id": "server", "origin": origin, "ref": ref, "by": "start", "at": time.Now()}
			}
			for key, value := range map[string]any{
				schedule.TasksKey:             []schedule.Task{task},
				"assistant.supervision_roles": map[string]string{"6:server" + run: "side"},
				"assistant.origins":           map[string]any{run: started("task", "deps"), "main-sess": started("user", ""), "lead-sess": started("task", "other")},
			} {
				if err := st.PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			for i := range hub.sessions["server"] {
				hub.sessions["server"][i].PermissionMode = proto.ModeBypass // a ceiling that covers the plan, so only the role decides
			}
			hub.sessions["server"] = append(hub.sessions["server"], proto.Session{MachineID: "server", SessionID: run, Assistant: true, Agent: "claude",
				Launcher: "claude", Cwd: "/home/dev/.persona/assistant", PermissionMode: proto.ModeBypass})
			hub.startSession = true
			turn := tc.turn
			if tc.round {
				if rec := doHTTP(t, svc, http.MethodPost, "/api/v1/assistant/tasks/deps/run", "full", "{}"); rec.Code != http.StatusOK {
					t.Fatalf("run: %d %s", rec.Code, rec.Body)
				}
				sent := hub.sent[len(hub.sent)-1]
				if sent["session_id"] != run {
					t.Fatalf("the round went elsewhere: %v", sent["session_id"])
				}
				turn = append([]proto.Item{text(sent["text"].(string), schedule.TaskMessageSource(task))}, turn...)
			}
			turn = append(turn, proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_plan", ToolUseID: "p", ToolInput: json.RawMessage(`{}`)})
			for i := range turn {
				turn[i].Seq = i + 1
			}
			hub.mu.Lock()
			hub.wholeTurn = turn
			hub.mu.Unlock()
			res := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: tc.session, Arguments: ownerStepPlanArgs(t, "")})
			got := toolResultText(res)
			if starts, waits := strings.Contains(got, "for dispatch without asking"), strings.Contains(got, "needs the user's Start"); res.IsError || starts != tc.starts || waits == tc.starts {
				t.Fatalf("starts by itself = %v, want %v: %s", starts, tc.starts, got)
			}
			if tc.round && tc.starts && !strings.Contains(got, "trusted owner schedule round") {
				t.Fatalf("the round started under another rule: %s", got)
			}
		})
	}
}

// A node asks for recovery content on its own when it compacts a conversation. That content is the live snapshot's (the
// owner's to-dos, waits, decisions and notes) and the transcript does not show it, so a conversation that may start work
// unattended never gets it. One that waits for Start gets it like any other.
func TestCompactionRecoveryStaysOutOfATrustedRunConversation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted bool
	}{{name: "trusted", trusted: true}, {name: "not trusted"}} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, st := seedTrustedService(t, permissions.OrchestrationGuided)
			task := schedule.Task{ID: "deps", Title: "Dependency update", Prompt: "Update the dependencies", Repeat: schedule.RepeatDaily, Time: "03:00",
				Enabled: true, CreatedBy: "assistant", RunMachineID: "server", RunSessionID: "run-sess", RunLauncher: "claude"}
			if tc.trusted {
				task.OwnerConfigTrust, _ = json.Marshal(map[string]string{"config_fingerprint": schedule.OwnerConfigFingerprint(task)})
			}
			if err := st.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{task}); err != nil {
				t.Fatal(err)
			}
			hub.sessions["server"] = append(hub.sessions["server"], proto.Session{MachineID: "server", SessionID: "run-sess", Assistant: true, Agent: "claude",
				Launcher: "claude", Cwd: "/home/dev/.persona/assistant", PermissionMode: proto.ModeBypass})
			for _, only := range []bool{true, false} {
				got := svc.Context(t.Context(), assistant.ContextParams{MachineID: "server", SessionID: "run-sess", RecoveryID: "checkpoint", RecoveryOnly: only})
				if (got.Recovery == "") != tc.trusted {
					t.Errorf("recovery_only=%v: got %q, want none: %v", only, got.Recovery, tc.trusted)
				}
			}
		})
	}
}
