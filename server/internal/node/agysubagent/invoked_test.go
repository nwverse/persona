package agysubagent

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	receiptParent = "11111111-1111-4111-8111-111111111111"
	receiptChild  = "22222222-2222-4222-8222-222222222222"
	receiptChild2 = "33333333-3333-4333-8333-333333333333"
)

// siblingID is the n-th other session on the same Antigravity process.
func siblingID(n int) string { return fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", n) }

// taskRulesURIs is what a shared process adds to workspaceUris: the project, then each other session's rules directory.
func taskRulesURIs(siblings int) []string {
	uris := []string{"file:///work/project"}
	for n := range siblings {
		uris = append(uris, "file:///data/persona-task-rules/"+siblingID(n))
	}
	return uris
}

type receipt struct {
	ConversationID string   `json:"conversationId"`
	LogAbsoluteURI string   `json:"logAbsoluteUri"`
	WorkspaceURIs  []string `json:"workspaceUris"`
}

func receiptFor(child string, uris []string) receipt {
	return receipt{child, "file:///data/brain/" + child + "/.system_generated/logs/transcript.jsonl", uris}
}

func receiptJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const receiptHeader = "Created At: 2026-12-15T19:00:01Z\nCompleted At: 2026-12-15T19:00:01Z\n"

// invokeSteps is one invoke_subagent call and its result.
func invokeSteps(content string, truncated bool) []Step {
	idx := func(n int) *int { return &n }
	return []Step{
		NewStep(1, idx(0), "PLANNER_RESPONSE", "DONE", "2026-12-15T19:00:00Z", "", "", "", "1@p", "", false,
			[]*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Researcher","TypeName":"research"}`))}),
		NewStep(2, idx(1), "GENERIC", "DONE", "2026-12-15T19:00:01Z", "", content, "", "", "", truncated, nil),
	}
}

func extractedIDs(t interface {
	Helper()
	Fatalf(format string, args ...any)
}, res Result) []string {
	t.Helper()
	children := slices.Sorted(maps.Keys(res.Children()))
	var subs []string
	for _, s := range res.Subagents() {
		subs = append(subs, s.ID)
	}
	slices.Sort(subs)
	if !slices.Equal(children, subs) {
		t.Fatalf("children %v and subagents %v differ", children, subs)
	}
	return children
}

func TestInvokeReceiptTakesOnlyConversationIDs(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 1, 0, 0, time.UTC)
	one, two := receiptFor(receiptChild, taskRulesURIs(11)), receiptFor(receiptChild2, taskRulesURIs(11))
	compact, err := json.Marshal(one)
	if err != nil {
		t.Fatal(err)
	}
	footer := "\nThe subagent will send you a message when it has completed its task."
	for name, tc := range map[string]struct {
		content string
		want    []string
	}{
		"object":             {receiptHeader + "Created the following subagent:\n" + receiptJSON(t, one) + footer, []string{receiptChild}},
		"object, two heads":  {receiptHeader + receiptHeader + "Created the following subagent:\n" + receiptJSON(t, one), []string{receiptChild}},
		"compact, no header": {string(compact), []string{receiptChild}},
		"array":              {"Created the following 2 subagents:\n" + receiptJSON(t, []receipt{one, two}) + "\n" + footer, []string{receiptChild, receiptChild2}},
		"array with the parent and a broken item": {
			`Created the following subagents: [{"conversationId":"` + receiptParent + `"},{"conversationId":7},null,{"conversationId":"` + receiptChild + `"}]`,
			[]string{receiptChild},
		},
		"no conversationId": {"Created the following subagent:\n" + `{"workspaceUris":["file:///data/persona-task-rules/` + siblingID(0) + `"]}`, nil},
		"plain text":        {"Subagent started: conversationId=" + receiptChild + " in /data/persona-task-rules/" + siblingID(0), []string{receiptChild}},
		"plain text that only mentions UUIDs": {
			"Nothing started. See /data/brain/" + siblingID(1) + "/plan.md and /data/persona-task-rules/" + siblingID(0), nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := extractedIDs(t, Extract(receiptParent, invokeSteps(tc.content, false), nil, now)); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInvokeReceiptCutShort(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 1, 0, 0, time.UTC)
	full := receiptHeader + "Created the following subagent:\n" + receiptJSON(t, receiptFor(receiptChild, taskRulesURIs(11)))
	upTo := func(text, marker string) string {
		i := strings.LastIndex(text, marker)
		if i < 0 {
			t.Fatalf("no %q", marker)
		}
		return text[:i+len(marker)]
	}
	inURIs := upTo(full, siblingID(9))
	const notice = "The tool's output was truncated because it was too long.\nHere is a preview of the output:\n"
	logOnly := "Created the following subagent:\n{\n  \"logAbsoluteUri\": \"file:///data/brain/" + receiptChild + "/.system_generated/logs/transcript.jsonl\",\n"
	external := func(text string) func(int) string {
		return func(step int) string {
			if step != 1 {
				return ""
			}
			return text
		}
	}
	for name, tc := range map[string]struct {
		content   string
		truncated bool
		external  func(int) string
		want      []string
	}{
		"whole text in the output file": {inURIs, true, external(full), []string{receiptChild}},
		"output file cut too":           {receiptHeader + notice + "Created the", false, external(inURIs), []string{receiptChild}},
		"output file gone":              {inURIs, true, external(""), []string{receiptChild}},
		"notice, no output file":        {receiptHeader + notice + inURIs, false, nil, []string{receiptChild}},
		"cut, not marked":               {inURIs, false, nil, []string{receiptChild}},
		"cut inside the id":             {"Created the following subagent:\n{\"conversationId\": \"" + receiptChild[:20], true, nil, nil},
		"log path left":                 {logOnly + `  "workspaceUris": ["file:///data/brain/` + siblingID(3) + `/x", "file:///data/persona-task-rules/` + siblingID(4), true, nil, []string{receiptChild}},
		"only workspaces left":          {`{"workspaceUris": ["file:///data/persona-task-rules/` + siblingID(4) + `", "file:///da`, true, nil, nil},
		"the end of the text":           {siblingID(8) + "\",\n    \"file:///data/persona-task-rules/" + siblingID(9) + "\"\n  ]\n}", true, nil, nil},
		"id inside a string":            {`{"note": "{\"conversationId\":\"` + siblingID(2) + `\"}", "workspaceUris": [`, true, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := extractedIDs(t, Extract(receiptParent, invokeSteps(tc.content, tc.truncated), tc.external, now)); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Wherever a receipt is cut and in whatever order its fields come, no workspace is taken for a child, and a child whose
// conversationId is still there is found.
func TestInvokeReceiptCutAnywhere(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 1, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		dir := rapid.SampledFrom([]string{"persona-task-rules/", "brain/", "a]b/", `q"uote\/`, "目录/"}) // i18n-ignore
		var uris []string
		for n := range rapid.IntRange(0, 12).Draw(rt, "siblings") {
			uris = append(uris, "file:///data/"+dir.Draw(rt, "dir")+siblingID(n)+rapid.SampledFrom([]string{"", "/", "/sub"}).Draw(rt, "tail"))
		}
		uriJSON, err := json.Marshal(uris)
		if err != nil {
			rt.Fatal(err)
		}
		idField := `"conversationId": "` + receiptChild + `"`
		fields := rapid.Permutation([]string{
			idField,
			`"logAbsoluteUri": "file:///data/brain/` + receiptChild + `/.system_generated/logs/transcript.jsonl"`,
			`"workspaceUris": ` + string(uriJSON),
		}).Draw(rt, "fields")
		text := "Created the following subagent:\n{\n  " + strings.Join(fields, ",\n  ") + "\n}"
		cut := text[:rapid.IntRange(0, len(text)).Draw(rt, "cut")]
		got := extractedIDs(rt, Extract(receiptParent, invokeSteps(cut, rapid.Bool().Draw(rt, "marked")), nil, now))
		for _, id := range got {
			if id != receiptChild {
				rt.Fatalf("%s taken for a child from %q", id, cut)
			}
		}
		if strings.Contains(cut, idField) && len(got) != 1 {
			rt.Fatalf("child missing from %q", cut)
		}
	})
}

// A session on a process shared with 11 others starts one subagent and ends it with kill_all. Two of the others still
// work: the session has no running subagent.
func TestSharedProcessSessionsAreNotSubagents(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 5, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }
	steps := append(
		invokeSteps(receiptHeader+"Created the following subagent:\n"+receiptJSON(t, receiptFor(receiptChild, taskRulesURIs(11))), false),
		NewStep(3, idx(2), "PLANNER_RESPONSE", "DONE", "2026-12-15T19:02:00Z", "", "", "", "3@p", "", false,
			[]*ToolCall{NewToolCall("manage_subagents", json.RawMessage(`{"Action":"kill_all"}`))}),
		NewStep(4, idx(3), "GENERIC", "DONE", "2026-12-15T19:02:01Z", "", "Killed 1 subagent.", "", "", "", false, nil),
	)
	parentSID := "agy-" + receiptParent
	rows := []proto.Session{
		{SessionID: parentSID, SourceInstanceID: "antigravity", Status: proto.StatusIdle, StartedByPersona: true, UpdatedAt: now},
		{SessionID: "agy-" + receiptChild, SourceInstanceID: "antigravity", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: parentSID, UpdatedAt: now},
	}
	for n := range 11 {
		status := proto.StatusIdle
		if n < 2 {
			status = proto.StatusWorking
		}
		rows = append(rows, proto.Session{SessionID: "agy-" + siblingID(n), SourceInstanceID: "antigravity", Status: status, StartedByPersona: true, UpdatedAt: now})
	}
	extracted := Extract(receiptParent, steps, nil, now)
	if got := extractedIDs(t, extracted); !slices.Equal(got, []string{receiptChild}) {
		t.Fatalf("children = %v, want only %s", got, receiptChild)
	}
	got := ApplyRuntime(parentSID, "antigravity", false, extracted, rows, nil, now)
	if len(got) != 1 || got[0].ID != receiptChild || got[0].Running {
		t.Fatalf("subagents = %+v, want the killed child only", got)
	}
}
