package agysubagent

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// Whatever happened to a subagent, in calls of their own or several in one turn:
//   - a killed one stays ended until the parent sends to it or lists it as running, whatever its row says;
//   - one that was not killed runs when its own row works and changed after everything in the parent's transcript;
//   - a row of another session changes nothing.
func TestSubagentEndsAgainstRows(t *testing.T) {
	const (
		parent = "11111111-1111-4111-8111-111111111111"
		sub    = "22222222-2222-4222-8222-222222222222"
		other  = "99999999-9999-4999-8999-999999999999"
	)
	type event struct {
		tool, args, result string // a tool call and its result
		notice             string // or a system message
		kills, runs        bool
	}
	send := `{"Recipient":"` + sub + `","Message":"go on"}`
	list := func(state string) string {
		return `You have 1 active subagent(s): [{"conversationId":"` + sub + `","state":"` + state + `"}]`
	}
	calls := []event{
		{tool: "manage_subagents", args: `{"Action":"kill_all"}`, result: "Killed.", kills: true},
		{tool: "manage_subagents", args: `{"Action":"kill","ConversationIds":["` + sub + `"]}`, result: "Killed.", kills: true},
		{tool: "manage_subagents", args: `{"Action":"kill_all"}`, result: "Error: could not stop"},
		{tool: "manage_subagents", args: `{"Action":"list"}`, result: list("running"), runs: true},
		{tool: "manage_subagents", args: `{"Action":"list"}`, result: list("idle")},
		{tool: "manage_subagents", args: `{"Action":"list"}`, result: "You have 0 active subagent(s):"},
		{tool: "send_message", args: send, result: `Message sent to "` + sub + `".`, runs: true},
		{tool: "send_message", args: send, result: "Error: subagent is not running"},
		{tool: "run_command", args: `{"CommandLine":"ls"}`, result: "ok"},
	}
	notices := []event{
		{notice: "Subagent " + sub + " has gone idle."},
		{notice: "[Message] sender=" + sub + " content=Half done"},
		{notice: "All your subagents and background tasks have been stopped due to server restart."},
	}
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	parentSID := "agy-" + parent
	rapid.Check(t, func(rt *rapid.T) {
		var steps []Step
		add := func(typ, content string, tools ...*ToolCall) {
			i := len(steps)
			steps = append(steps, NewStep(i+1, &i, typ, "DONE", start.Add(time.Duration(i)*time.Second).Format(time.RFC3339), "",
				content, "", fmt.Sprintf("%d@p", i+1), "", false, tools))
		}
		add("PLANNER_RESPONSE", "", NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker"}`)))
		add("GENERIC", `{"conversationId":"`+sub+`"}`)
		killed := false
		for range rapid.IntRange(0, 6).Draw(rt, "turns") {
			if rapid.Bool().Draw(rt, "notice") {
				add("SYSTEM_MESSAGE", rapid.SampledFrom(notices).Draw(rt, "message").notice)
				continue
			}
			turn := rapid.SliceOfN(rapid.SampledFrom(calls), 1, 3).Draw(rt, "calls")
			var tools []*ToolCall
			for _, e := range turn {
				tools = append(tools, NewToolCall(e.tool, json.RawMessage(e.args)))
			}
			add("PLANNER_RESPONSE", "", tools...)
			for _, e := range turn {
				add("GENERIC", e.result)
				killed = e.kills || killed && !e.runs
			}
		}
		now := start.Add(time.Duration(len(steps)) * time.Second)
		extracted := Extract(parent, steps, nil, now)
		running := func(rows []proto.Session, read func(string) (ChildMeta, bool)) bool {
			got := ApplyRuntime(parentSID, "antigravity", false, extracted, rows, read, now)
			if len(got) != 1 || got[0].ID != sub {
				rt.Fatalf("subagents = %+v, want one", got)
			}
			return got[0].Running
		}
		row := proto.Session{
			SessionID: "agy-" + sub, SourceInstanceID: "antigravity", UpdatedAt: now,
			Status: rapid.SampledFrom([]string{proto.StatusWorking, proto.StatusBlocked}).Draw(rt, "status"),
		}
		own, foreign := row, row
		if row.Status == proto.StatusBlocked {
			own.SetAskingParentSessionID(parentSID)
			foreign.SetAskingParentSessionID("agy-" + other)
		} else {
			own.IsSubagent, own.ParentSessionID = true, parentSID
			if rapid.Bool().Draw(rt, "top level") {
				foreign.StartedByPersona = true
			} else {
				foreign.IsSubagent, foreign.ParentSessionID = true, "agy-"+other
			}
		}
		if got := running([]proto.Session{own}, nil); got == killed {
			rt.Fatalf("own working row: running = %v, killed = %v", got, killed)
		}
		alone := running(nil, nil)
		if killed && alone {
			rt.Fatal("killed subagent runs without a row")
		}
		if got := running([]proto.Session{foreign}, func(string) (ChildMeta, bool) {
			rt.Fatal("read another session's transcript")
			return ChildMeta{}, false
		}); got != alone {
			rt.Fatalf("another session's row: running = %v, without it %v", got, alone)
		}
	})
}
