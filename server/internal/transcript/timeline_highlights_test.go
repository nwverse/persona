package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTimelineHighlightsSharedFixtures(t *testing.T) {
	path := filepath.Join("..", "..", "..", "spec", "fixtures", "timeline-highlights", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var doc struct {
		Version int `json:"version"`
		Cases   []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Input       struct {
				Items             []proto.Item `json:"items"`
				PendingToolUseIDs []string     `json:"pending_tool_use_ids"`
				StarredItemIDs    []string     `json:"starred_item_ids"`
			} `json:"input"`
			Expected struct {
				Inputs []proto.UserInputPosition `json:"inputs"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal fixtures: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("no fixture cases")
	}
	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := UserInputPositionsWithHighlights(tc.Input.Items, true, tc.Input.PendingToolUseIDs, tc.Input.StarredItemIDs)
			if !reflect.DeepEqual(got, tc.Expected.Inputs) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(tc.Expected.Inputs)
				t.Fatalf("%s:\ngot:  %s\nwant: %s", tc.Description, gotJSON, wantJSON)
			}
		})
	}
}

func TestBotmuxTriggerAndBotExcludedFromPlainUserInputs(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "My own question"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "My own answer"},
		{ID: "t1#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Trigger", Botmux: &proto.Botmux{Kind: proto.BotmuxTrigger, Text: "Trigger"}},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Trigger answer"},
		{ID: "b1#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "Bot alert", Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderBot, Text: "Bot alert"}},
		{ID: "a3#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Bot answer"},
		{ID: "h1#0", Seq: 7, Role: "user", Kind: proto.KindText, Text: "Human message", Botmux: &proto.Botmux{Kind: proto.BotmuxMessage, SenderType: proto.BotmuxSenderUser, Text: "Human message"}},
		{ID: "a4#0", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Human answer"},
	}
	got := UserInputPositions(items)
	want := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Preview: "My own question", Answer: "My own answer"},
		{ID: "h1#0", Seq: 7, Preview: "Human message", Answer: "Human answer"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("UserInputPositions:\ngot:  %+v\nwant: %+v", got, want)
	}
	var compact CompactInputIndex
	compact.Add(items)
	idx := compact.Index("h1")
	wantCompact := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "h1#0", Seq: 7}}
	if idx.Total != 2 || !reflect.DeepEqual(idx.Inputs, wantCompact) {
		t.Fatalf("CompactInputIndex: got %+v, want %+v", idx.Inputs, wantCompact)
	}
}

func TestCompactUserInputsWithHighlightsColdParityAndNoPageBackfill(t *testing.T) {
	old := windowBytes
	windowBytes = 1200
	t.Cleanup(func() { windowBytes = old })

	path := filepath.Join(t.TempDir(), "cold-highlights.jsonl")
	var rows strings.Builder
	pad := strings.Repeat("background-body-padding-", 12)
	for i := 1; i <= 20; i++ {
		uid := fmt.Sprintf("u-%02d", i)
		aid := fmt.Sprintf("a-%02d", i)
		fmt.Fprintf(&rows, `{"type":"user","uuid":%q,"message":{"role":"user","content":"Question %02d"}}`+"\n", uid, i)
		switch i {
		case 2:
			// Cold edit -> delivered + changed_files=1
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"edit_2","name":"Edit","input":{"file_path":"/repo/file2.go","old_string":"a","new_string":"b"}},{"type":"text","text":"Edited file 2 %s"}]}}`+"\n", aid, uid, pad)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-02","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"edit_2","content":"ok"}]}}`+"\n", aid)
		case 4:
			// Cold API error -> error
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"API Error: 500 %s"}]}}`+"\n", aid, uid, pad)
		case 6:
			// Cold failing tool_result followed by success -> must NOT mark error
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"bash_6","name":"Bash","input":{"command":"go test"}}]}}`+"\n", aid, uid)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-06","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"bash_6","is_error":true,"content":"failed %s"}]}}`+"\n", aid, pad)
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":"a-06b","parentUuid":"r-06","message":{"role":"assistant","content":[{"type":"text","text":"Recovered %s"}]}}`+"\n", pad)
		case 19:
			// Warm AskUserQuestion decision
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"ask_19","name":"AskUserQuestion","input":{"questions":[]}}]}}`+"\n", aid, uid)
			fmt.Fprintf(&rows, `{"type":"user","uuid":"r-19","parentUuid":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"ask_19","content":"{\"answers\":{\"q\":\"yes\"}}"}]}}`+"\n", aid)
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":"a-19b","parentUuid":"r-19","message":{"role":"assistant","content":[{"type":"text","text":"Done %s"}]}}`+"\n", pad)
		default:
			fmt.Fprintf(&rows, `{"type":"assistant","uuid":%q,"parentUuid":%q,"message":{"role":"assistant","content":[{"type":"text","text":"Answer %02d %s"}]}}`+"\n", aid, uid, i, pad)
		}
	}
	if err := os.WriteFile(path, []byte(rows.String()), 0600); err != nil {
		t.Fatal(err)
	}

	fCold := NewFile(path)
	if _, err := fCold.Refresh(); err != nil || fCold.base == 0 {
		t.Fatalf("expected cold file with base > 0, got base=%d err=%v", fCold.base, err)
	}
	coldBase := fCold.base

	starred := []string{"a-02#1"}
	gotCold, err := fCold.CompactUserInputsWithHighlights(t.Context(), 0, nil, starred)
	if err != nil {
		t.Fatalf("CompactUserInputsWithHighlights: %v", err)
	}
	if fCold.base != coldBase {
		t.Fatalf("cold highlight scan backfilled page cache: base %d -> %d", coldBase, fCold.base)
	}

	// Compare against full warm scan on an independent File.
	fWarm := NewFile(path)
	if _, err := fWarm.Refresh(); err != nil {
		t.Fatal(err)
	}
	gotFull, err := fWarm.UserInputsWithHighlights(t.Context(), 0, nil, starred)
	if err != nil {
		t.Fatalf("UserInputsWithHighlights: %v", err)
	}
	if gotCold.Total != gotFull.Total || gotCold.Total != 20 {
		t.Fatalf("total mismatch: cold=%d full=%d", gotCold.Total, gotFull.Total)
	}
	for i := range gotFull.Inputs {
		want := gotFull.Inputs[i].WithoutExcerpts()
		if !gotCold.Inputs[i].Equal(want) {
			t.Fatalf("position %d mismatch:\ncold: %+v\nwarm: %+v", i, gotCold.Inputs[i], want)
		}
	}
	// Spot-check specific turns:
	// Turn 2 edited a file (must NOT mark delivered or changed_files), but its assistant reply a-02#1 is starred.
	if !reflect.DeepEqual(gotCold.Inputs[1].Marks, []string{proto.MarkStarred}) || gotCold.Inputs[1].ChangedFiles != 0 {
		t.Fatalf("turn 2 marks=%v changed=%d", gotCold.Inputs[1].Marks, gotCold.Inputs[1].ChangedFiles)
	}
	// Turn 4 hit an API error (process noise; must NOT mark error).
	if len(gotCold.Inputs[3].Marks) != 0 {
		t.Fatalf("turn 4 API error must not mark turn: %v", gotCold.Inputs[3].Marks)
	}
	// Turn 6 had a failing tool_result (must NOT mark error).
	if len(gotCold.Inputs[5].Marks) != 0 {
		t.Fatalf("turn 6 tool_result error must not mark turn: %v", gotCold.Inputs[5].Marks)
	}
	// Turn 19 resolved an AskUserQuestion decision card.
	if !reflect.DeepEqual(gotCold.Inputs[18].Marks, []string{proto.MarkDecision}) {
		t.Fatalf("turn 19 marks=%v", gotCold.Inputs[18].Marks)
	}
}

func TestInputPreviewsWithHighlightsSupportsNonUserTurns(t *testing.T) {
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Ordinary question"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Ordinary answer"},
		{ID: "sup#0", Seq: 3, TS: time.Unix(100, 0).UTC(), Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Release review"}, Text: "Verify release"},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Release accepted with PR #99."},
	}
	refs := []proto.UserInputRef{{ID: "sup#0", Seq: 3}}

	// Without highlights: automated positions remain omitted.
	plain := UserInputPreviewsFor(items, refs)
	if len(plain) != 0 {
		t.Fatalf("plain previews included non-user turn: %+v", plain)
	}
	// With highlights: explicitly requested non-user turn returns title + answer excerpt.
	hi := UserInputPreviewsForWithHighlights(items, refs)
	want := []proto.UserInputPosition{{ID: "sup#0", Seq: 3, TS: items[2].TS, Preview: "Release review", Answer: "Release accepted with PR #99."}}
	if projected := NavigationInputPreviews(navigationTestRows(items), refs, true); !slices.EqualFunc(projected, want, proto.UserInputPosition.Equal) {
		t.Fatalf("projected highlighted previews: %+v, want %+v", projected, want)
	}
	if !reflect.DeepEqual(hi, want) {
		t.Fatalf("highlighted previews:\ngot:  %+v\nwant: %+v", hi, want)
	}
}

func TestWrappedSupervisionTimelineHighlights(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input, result string
		visible, decision         bool
	}{
		{"owner answer", "mcp__persona__persona_tool_call", `{"name":"ask_user","arguments":{}}`, "The user answered:\n- Scope → Phase 1", true, true},
		{"review needs owner", "persona_call", `{"name":"task_review","arguments":{"verdict":"needs_user"}}`, "Decision card sent.", true, false},
		{"notification", "persona.persona_call", `{"name":"notify_user","arguments":{}}`, "Notification sent.", true, false},
		{"silent finish", "persona_tool_call", `{"name":"supervision_finish","arguments":{"visibility":"silent"}}`, `{"visibility":"silent"}`, false, false},
		{"malformed call", "persona_tool_call", `{"name":"ask_user","arguments":[]}`, "The user answered:\n- Scope → Phase 1", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "wake", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check the work.", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call", ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)},
				{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call", Text: tc.result},
			}
			if tc.name != "silent finish" {
				items = append(items,
					proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "supervision_finish"},
					proto.Item{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent"}`},
				)
			}
			got := UserInputPositionsWithHighlights(items, true, nil, []string{"wake"})
			compact := NewCompactHighlightIndex(nil, []string{"wake"})
			compact.Add(items[:2])
			compact.Add(items[2:])
			if indexed := compact.Index("history").Inputs; !slices.EqualFunc(indexed, got, proto.UserInputPosition.Equal) {
				t.Fatalf("streaming highlights = %+v, want %+v", indexed, got)
			}
			if !tc.visible {
				if len(got) != 0 {
					t.Fatalf("silent round is highlighted: %+v", got)
				}
				return
			}
			want := []string{proto.MarkStarred}
			if tc.decision {
				want = append(want, proto.MarkDecision)
			}
			if len(got) != 1 || !reflect.DeepEqual(got[0].Marks, want) {
				t.Fatalf("highlights = %+v, want one turn with %v", got, want)
			}
		})
	}
}

func TestSupervisionPromotionMatchesSupervisionUserAction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tool    string
		input   string
		result  string
		visible bool
	}{
		{"urgent call", "mcp__persona__urgent_call", `{}`, "Urgent alert sent.", true},
		{"accepted review plain text", "mcp__persona__task_review", `{"verdict":"accepted"}`, "Accepted.", true},
		{"accepted review user_check", "mcp__persona__task_review", `{"verdict":"accepted","user_check":true}`, `{"background":true,"message":"Accepted."}`, true},
		{"internal accepted review", "mcp__persona__task_review", `{"verdict":"accepted"}`, `{"background":true,"message":"Accepted."}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []proto.Item{
				{ID: "wake", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check the work.", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
				{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call", ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)},
				{Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call", Text: tc.result},
				{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "supervision_finish"},
				{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent"}`},
			}
			got := UserInputPositionsWithHighlights(items, true, nil, []string{"wake"})
			compact := NewCompactHighlightIndex(nil, []string{"wake"})
			compact.Add(items[:2])
			compact.Add(items[2:])
			if indexed := compact.Index("history").Inputs; !slices.EqualFunc(indexed, got, proto.UserInputPosition.Equal) {
				t.Fatalf("streaming highlights = %+v, want %+v", indexed, got)
			}
			if !tc.visible {
				if len(got) != 0 {
					t.Fatalf("internal round must stay hidden: %+v", got)
				}
				return
			}
			want := []string{proto.MarkStarred}
			if len(got) != 1 || !reflect.DeepEqual(got[0].Marks, want) {
				t.Fatalf("highlights = %+v, want one promoted turn with %v", got, want)
			}
		})
	}
}

func TestTranscriptTimelineHighlightsOwnerOnlyDecisions(t *testing.T) {
	cases := []struct {
		name     string
		toolName string
		result   proto.Item
		want     bool
	}{
		{
			name:     "ask_user_owner_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user answered:\n- Scope → Phase 1\n"},
			want:     true,
		},
		{
			name:     "ask_user_owner_prefixed_server",
			toolName: "mcp__persona_hub__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user answered:\n- Scope → Phase 1\n"},
			want:     true,
		},
		{
			name:     "ask_user_owner_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"}}`},
			want:     true,
		},
		{
			name:     "ask_user_supervisor_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The designated supervisor answered as the assistant:\n- Scope → Phase 1\n"},
			want:     false,
		},
		{
			name:     "ask_user_assistant_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"},"answered_by":"assistant"}`},
			want:     false,
		},
		{
			name:     "ask_user_defaulted_plain_text",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Nobody answered by the deadline (10:00). You said this can be undone, so your recommended options were taken by default."},
			want:     false,
		},
		{
			name:     "ask_user_defaulted_json",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"answers":{"Scope":"Phase 1"},"answered_by":"default"}`},
			want:     false,
		},
		{
			name:     "ask_user_wait_false",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The question is on the user's phone as a card (interaction ix_1), and this call did not wait for the answer."},
			want:     false,
		},
		{
			name:     "ask_user_released",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "While this question waited for the user, a message came in, so the question no longer holds this turn."},
			want:     false,
		},
		{
			name:     "ask_user_user_spoke",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user did not pick an option: they wrote a new message in this conversation instead."},
			want:     false,
		},
		{
			name:     "ask_user_moved_to_todo",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Nobody answered within the wait, so the question is now to-do todo_1."},
			want:     false,
		},
		{
			name:     "ask_user_dismissed",
			toolName: "mcp__persona__ask_user",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The user did not answer (dismissed or timed out)."},
			want:     false,
		},
		{
			name:     "task_plan_auto_start_never_decision",
			toolName: "mcp__persona__task_plan",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "Queued 1 task(s) for dispatch without asking (plan plan_1)."},
			want:     false,
		},
		{
			name:     "AskUserQuestion_owner",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="Fast"`},
			want:     true,
		},
		{
			name:     "AskUserQuestion_assistant_en",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "The assistant answered your questions for me under my rules (reason: standing rule)."},
			want:     false,
		},
		{
			name:     "AskUserQuestion_assistant_zh",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "关于你上面的问题，助手按我的规则先替我答了（理由：规则），我之后可能改答："}, // i18n-ignore: matches agents/answer.md assistant-answered header
			want:     false,
		},
		{
			name:     "AskUserQuestion_assistant_ja",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: "上の質問には、アシスタントが私のルールに従って先に回答しました（理由：ルール）。"}, // i18n-ignore: matches agents/answer.md assistant-answered header
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_en",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="(From Persona) Nobody answered this question within 30 minutes. Do not wait for an answer: go on with your best judgment, and state the assumption you made when you report."`},
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_zh",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="（Persona 转告）这个问题 30 分钟内没有人回答。不要再等回答：按你自己的最佳判断接着做，汇报时说明你做了什么假设。"`}, // i18n-ignore: matches agents/question_timed_out.md
			want:     false,
		},
		{
			name:     "AskUserQuestion_timeout_ja",
			toolName: "AskUserQuestion",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `User has answered your questions: "Mode"="（Personaより）この質問には30分以内に誰も回答しませんでした。回答を待たないでください。"`}, // i18n-ignore: matches agents/question_timed_out.md
			want:     false,
		},
		{
			name:     "ExitPlanMode_owner",
			toolName: "ExitPlanMode",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"approve":true}`},
			want:     true,
		},
		{
			name:     "ExitPlanMode_cancelled",
			toolName: "ExitPlanMode",
			result:   proto.Item{Kind: proto.KindToolResult, Text: `{"cancel":true}`},
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnerAnsweredDecisionTool(proto.Item{ToolName: tc.toolName}, tc.result); (got != "") != tc.want {
				t.Fatalf("OwnerAnsweredDecisionTool(%q, %q) = %q, want a decision tool: %t", tc.toolName, tc.result.Text, got, tc.want)
			}
		})
	}
}

func TestCompactHighlightIndexMatchesFullScanAcrossBackwardPages(t *testing.T) {
	heavy := strings.Repeat("bash line\n", 1024)
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "first"},
		{ID: "b1-use", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "bash-1"},
		{ID: "b1-res", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-1", Text: heavy},
		{ID: "d1-use", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolName: "AskUserQuestion", ToolUseID: "dec-1"},
		{ID: "d1-res", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "dec-1", Text: "option A"},
		{ID: "a1#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: heavy},
		{ID: "u2#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{ID: "rev-use", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_review", ToolUseID: "rev-1", ToolInput: json.RawMessage(`{"verdict":"needs_user","user_check":true}`)},
		{ID: "rev-res", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "rev-1", Text: `{"ok":true}`},
		{ID: "b2-use", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "bash-straddle"},
		{ID: "b2-res", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "bash-straddle", Text: heavy},
		{ID: "orphan-res", Seq: 15, Role: "user", Kind: proto.KindToolResult, ToolUseID: "no-such-use", Text: heavy},
		{ID: "orphan-star", Seq: 16, Role: "user", Kind: proto.KindToolResult, ToolUseID: "no-such-use-2", Text: heavy},
		{ID: "u3#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "/loop check"},
		{ID: "pend-use", Seq: 21, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "pend-1"},
	}
	pending := []string{"pend-1"}
	starred := []string{"b2-res", "orphan-star"}

	// Feed pages backward in 3-item chunks so tool_use/tool_result pairs straddle boundaries.
	col := NewCompactHighlightIndex(pending, starred)
	for end := len(items); end > 0; end -= 3 {
		start := max(0, end-3)
		col.Add(items[start:end])
	}
	got := col.Index("h-stream")
	wantPos := UserInputPositionsWithHighlights(items, true, pending, starred)
	want := proto.UserInputIndex{Total: len(wantPos), Inputs: wantPos, History: "h-stream"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CompactHighlightIndex mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
	if !col.irrelevantToolUse["bash-1"] || !col.irrelevantToolUse["bash-straddle"] {
		t.Fatalf("expected built-in Bash tools to be classified irrelevant, got %v", col.irrelevantToolUse)
	}
	if col.EventCount() != 10 {
		t.Fatalf("retained event count = %d, want 10 (b1-use/b1-res/a1#0/b2-use/orphan-res must be pruned)", col.EventCount())
	}

	// Zero-value CompactHighlightIndex must work safely without panicking on Add/Index.
	var zero CompactHighlightIndex
	zero.Add(items)
	zeroIdx := zero.Index("h-zero")
	wantZeroPos := UserInputPositionsWithHighlights(items, true, nil, nil)
	wantZero := proto.UserInputIndex{Total: len(wantZeroPos), Inputs: wantZeroPos, History: "h-zero"}
	if !reflect.DeepEqual(zeroIdx, wantZero) {
		t.Fatalf("zero-value CompactHighlightIndex mismatch:\ngot:  %+v\nwant: %+v", zeroIdx, wantZero)
	}
}

func TestTimelineHighlightsIncludeEventsFilteringAndParity(t *testing.T) {
	items := []proto.Item{
		// 1. Owner turn
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Start work"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Started."},

		// 2. Visible promoted supervision (supervision_finish visibility=user, no marks) -> included only when include_events=1
		{ID: "sup-vis#0", Seq: 3, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Deploy check"}, Text: "Verify deploy"},
		{ID: "sup-vis-u", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sf_vis", ToolName: "mcp__persona__supervision_finish"},
		{ID: "sup-vis-r", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sf_vis", Text: `{"visibility":"user"}`},
		{ID: "sup-vis-a", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Deploy is green."},

		// 3. Silently folded supervision -> excluded even when include_events=1
		{ID: "sup-silent#0", Seq: 7, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Silent ping"}, Text: "Check quietly"},
		{ID: "sup-silent-u", Seq: 8, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sf_silent", ToolName: "mcp__persona__supervision_finish"},
		{ID: "sup-silent-r", Seq: 9, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sf_silent", Text: `{"visibility":"silent"}`},

		// 4. Internal background-only task_review(accepted) -> excluded even when include_events=1
		{ID: "sup-internal#0", Seq: 10, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Auto review"}, Text: "Review worker"},
		{ID: "sup-int-u", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tr_int", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)},
		{ID: "sup-int-r", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tr_int", Text: `{"background":true,"message":"Accepted."}`},

		// 5. Quiet scheduled run via schedule_run_quiet -> excluded even when include_events=1
		{ID: "sched-quiet#0", Seq: 13, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Hourly patrol"}, Text: "Run hourly check"},
		{ID: "sched-q-u", Seq: 14, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sq_1", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "sched-q-r", Seq: 15, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sq_1", Text: `{"quiet":true}`},

		// 6. Quiet scheduled run promoted with notify_user -> included when include_events=1
		{ID: "sched-prom#0", Seq: 16, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Alert patrol"}, Text: "Run alert check"},
		{ID: "sched-p-n-u", Seq: 17, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "nu_1", ToolName: "mcp__persona__notify_user"},
		{ID: "sched-p-n-r", Seq: 18, Role: "user", Kind: proto.KindToolResult, ToolUseID: "nu_1", Text: `{"ok":true}`},
		{ID: "sched-p-q-u", Seq: 19, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sq_2", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "sched-p-q-r", Seq: 20, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sq_2", Text: `{"quiet":true}`},

		// 7. Visible scheduled run (no schedule_run_quiet) -> included when include_events=1
		{ID: "sched-vis#0", Seq: 21, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Daily digest"}, Text: "Prepare digest"},
		{ID: "sched-vis-a", Seq: 22, Role: "assistant", Kind: proto.KindText, Text: "Digest ready."},

		// 8. Contradictory/failed schedule_run_quiet -> fail-visible when include_events=1
		{ID: "sched-badq#0", Seq: 23, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Patrol with failed quiet"}, Text: "Check errors"},
		{ID: "sched-bq-u1", Seq: 24, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sq_ok", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "sched-bq-r1", Seq: 25, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sq_ok", Text: `{"quiet":true}`},
		{ID: "sched-bq-u2", Seq: 26, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "sq_fail", ToolName: "mcp__persona__schedule_run_quiet"},
		{ID: "sched-bq-r2", Seq: 27, Role: "user", Kind: proto.KindToolResult, ToolUseID: "sq_fail", IsError: true, Text: "denied"},

		// 9. External events (conversation relay with <persona-context>, extension, system) -> included when include_events=1
		{ID: "relay#0", Seq: 28, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceConversation}, Text: "<persona-context kind=\"context\" title=\"Relay meta\">\ninternal\n</persona-context>\nPlease merge PR #12"},
		{ID: "relay-a", Seq: 29, Role: "assistant", Kind: proto.KindText, Text: "Merged."},
		{ID: "ext#0", Seq: 30, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceExtension, Title: "GitHub webhook"}, Text: "CI finished"},
		{ID: "sys#0", Seq: 31, Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceNotice, Title: "Node reconnected"}, Text: "Machine online"},
	}

	// Default highlights=1 (include_events=false): strictly preserves zero-regression behavior (only owner u1#0).
	defaultPos := UserInputPositionsWithHighlights(items, true, nil, nil)
	wantDefault := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}}
	if !reflect.DeepEqual(defaultPos, wantDefault) {
		t.Fatalf("default highlights=1 regressed:\ngot:  %+v\nwant: %+v", defaultPos, wantDefault)
	}

	// Additive include_events=1: includes visible non-silent turns with origins, excludes silent/quiet/internal turns.
	eventsPos := UserInputPositionsWithHighlightEvents(items, true, true, nil, nil)
	wantEvents := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1},
		{ID: "sup-vis#0", Seq: 3, Origin: proto.OriginSupervision},
		{ID: "sched-prom#0", Seq: 16, Origin: proto.OriginScheduledTask},
		{ID: "sched-vis#0", Seq: 21, Origin: proto.OriginScheduledTask},
		{ID: "sched-badq#0", Seq: 23, Origin: proto.OriginScheduledTask},
		{ID: "relay#0", Seq: 28, Origin: proto.OriginConversation},
		{ID: "ext#0", Seq: 30, Origin: proto.OriginExtension},
		{ID: "sys#0", Seq: 31, Origin: proto.OriginSystem},
	}
	if !reflect.DeepEqual(eventsPos, wantEvents) {
		t.Fatalf("include_events=1 mismatch:\ngot:  %+v\nwant: %+v", eventsPos, wantEvents)
	}

	// Parity across CompactHighlightIndex (backward paged) and NavigationUserInputsWithEvents.
	compact := NewCompactHighlightIndexWithEvents(nil, nil, true)
	for end := len(items); end > 0; end -= 4 {
		compact.Add(items[max(0, end-4):end])
	}
	if got := compact.Index("h1").Inputs; !slices.EqualFunc(got, wantEvents, proto.UserInputPosition.Equal) {
		t.Fatalf("CompactHighlightIndex include_events mismatch:\ngot:  %+v\nwant: %+v", got, wantEvents)
	}
	navIdx := NavigationUserInputsWithEvents(navigationTestRows(items), "h1", true, true, true, nil, nil)
	if !slices.EqualFunc(navIdx.Inputs, wantEvents, proto.UserInputPosition.Equal) {
		t.Fatalf("NavigationUserInputsWithEvents include_events mismatch:\ngot:  %+v\nwant: %+v", navIdx.Inputs, wantEvents)
	}

	// Verify lazy preview strips <persona-context> wrapper and prefers source titles.
	previews := UserInputPreviewsForWithHighlights(items, []proto.UserInputRef{
		{ID: "sup-vis#0", Seq: 3},
		{ID: "relay#0", Seq: 28},
		{ID: "ext#0", Seq: 30},
	})
	if len(previews) != 3 ||
		previews[0].Preview != "Deploy check" ||
		previews[1].Preview != "Please merge PR #12" ||
		previews[2].Preview != "GitHub webhook" {
		t.Fatalf("unexpected non-user previews: %+v", previews)
	}

	// Legacy projection payloads without "ver" (even those carrying uppercase "V") must be flagged stale.
	if NavigationHighlightPayloadCurrent(nil) ||
		NavigationHighlightPayloadCurrent([]byte(`{}`)) ||
		NavigationHighlightPayloadCurrent([]byte(`{"g":"scheduled_task","V":"accepted"}`)) {
		t.Fatal("legacy highlight projection payload must not be treated as current")
	}
	for _, row := range navigationTestRows(items) {
		if !NavigationHighlightPayloadCurrent([]byte(row.Highlight)) {
			t.Fatalf("fresh NavigationRow %s missing current highlight version: %s", row.ID, row.Highlight)
		}
	}
}
