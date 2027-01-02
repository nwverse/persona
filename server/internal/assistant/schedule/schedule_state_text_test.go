package schedule

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func strPtr(s string) *string { return &s }

func rawString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func TestResolveScheduleStateText(t *testing.T) {
	for name, tc := range map[string]struct {
		text  *string
		state json.RawMessage
		want  string
		err   string
	}{
		"text only":          {text: strPtr("cursor"), want: "cursor"},
		"state alias only":   {state: rawString("cursor"), want: "cursor"},
		"both equal":         {text: strPtr("cursor"), state: rawString("cursor"), want: "cursor"},
		"both differ":        {text: strPtr("first"), state: rawString("second"), err: "different values"},
		"neither":            {},
		"state null":         {state: json.RawMessage("null")},
		"empty text clears":  {text: strPtr(""), want: ""},
		"empty state clears": {state: rawString(""), want: ""},
		"empty text and state agree": {
			text: strPtr(""), state: rawString(""), want: "",
		},
		"state object only": {state: json.RawMessage(`{"cursor":1}`), err: "must be a string"},
		"state number only": {state: json.RawMessage(`7`), err: "must be a string"},
		"text ok ignores non-string state": {
			text: strPtr("ok"), state: json.RawMessage(`{"cursor":1}`), want: "ok",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := resolveScheduleStateText(tc.text, tc.state)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("expected error containing %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.text == nil && (len(tc.state) == 0 || string(tc.state) == "null") {
				if got != nil {
					t.Fatalf("neither parameter supplied: expected nil, got %q", *got)
				}
				return
			}
			if got == nil || *got != tc.want {
				gotValue := "<nil>"
				if got != nil {
					gotValue = *got
				}
				t.Fatalf("got %q, want %q", gotValue, tc.want)
			}
		})
	}
}

// TestScheduleStateSetStateAlias exercises the tool end to end: the model's misspelled state parameter is accepted as
// text, while conflicting aliases and a missing payload are refused.
func TestScheduleStateSetStateAlias(t *testing.T) {
	ctx := context.Background()
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	call := func(raw string) (string, error) {
		return s.ToolScheduleStateSet(ctx, "server", "scheduled", json.RawMessage(raw))
	}

	// Only the documented text parameter.
	if res, err := call(`{"run_key":"` + key + `","text":"from text"}`); err != nil || !strings.Contains(res, "not yet saved") {
		t.Fatalf("text-only call failed: %q, %v", res, err)
	}
	if got := scheduledDraftText(t, s, key); got != "from text" {
		t.Fatalf("text-only staged %q", got)
	}

	// The state alias the old wording induced the model to send.
	if res, err := call(`{"run_key":"` + key + `","state":"from state"}`); err != nil || !strings.Contains(res, "not yet saved") {
		t.Fatalf("state-alias call failed: %q, %v", res, err)
	}
	if got := scheduledDraftText(t, s, key); got != "from state" {
		t.Fatalf("state alias staged %q", got)
	}

	// Both supplied with the same value is harmless.
	if _, err := call(`{"run_key":"` + key + `","text":"same","state":"same"}`); err != nil {
		t.Fatalf("equal text and state rejected: %v", err)
	}
	if got := scheduledDraftText(t, s, key); got != "same" {
		t.Fatalf("equal aliases staged %q", got)
	}

	// Both supplied with different values is ambiguous.
	if _, err := call(`{"run_key":"` + key + `","text":"one","state":"two"}`); err == nil ||
		!strings.Contains(err.Error(), "different values") {
		t.Fatalf("conflicting aliases not rejected: %v", err)
	}

	// Neither payload is the existing missing-argument refusal.
	if _, err := call(`{"run_key":"` + key + `"}`); err == nil ||
		!strings.Contains(err.Error(), "requires text and a scheduled conversation") {
		t.Fatalf("missing payload not rejected: %v", err)
	}

	// A non-string state is reported clearly when it is the only payload.
	if _, err := call(`{"run_key":"` + key + `","state":{"cursor":1}}`); err == nil ||
		!strings.Contains(err.Error(), "must be a string") {
		t.Fatalf("object state not rejected with guidance: %v", err)
	}
}

// TestScheduleStateSetStateAliasHonoursByteLimit locks that the state alias goes through the same 4096-byte
// validation as text: a second input path must not bypass the limit.
func TestScheduleStateSetStateAliasHonoursByteLimit(t *testing.T) {
	ctx := context.Background()
	node := newFakeHubL4().withMachine()
	s := newStorelessL4(t, node)
	key := s.OpenTaskStateDraft()
	node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})

	exact := strings.Repeat("a", TaskStateMaxBytes)
	if _, err := s.ToolScheduleStateSet(ctx, "server", "scheduled",
		json.RawMessage(`{"run_key":"`+key+`","state":"`+exact+`"}`)); err != nil {
		t.Fatalf("state alias at exactly %d bytes rejected: %v", TaskStateMaxBytes, err)
	}

	for name, tc := range map[string]struct {
		value string
		bytes int
	}{
		"one byte over":  {strings.Repeat("a", TaskStateMaxBytes+1), TaskStateMaxBytes + 1},
		"multibyte over": {strings.Repeat("状", 1366), 4098}, // 4098 UTF-8 bytes
	} {
		raw, _ := json.Marshal(map[string]string{"run_key": key, "state": tc.value})
		_, err := s.ToolScheduleStateSet(ctx, "server", "scheduled", raw)
		if err == nil {
			t.Fatalf("%s: state alias bypassed the byte limit", name)
		}
		for _, want := range []string{
			"at most 4096 UTF-8 bytes",
			fmt.Sprintf("got %d bytes", tc.bytes),
			"keep only cursors and conclusions in the state note",
			"store long lists in the project knowledge base",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: rejection %q missing %q", name, err, want)
			}
		}
	}
}

// TestValidateTaskStateReportsByteLength locks the standalone check's wording: an oversized note reports the limit
// and the received UTF-8 byte count (not rune count) and guides long lists to the project knowledge base.
func TestValidateTaskStateReportsByteLength(t *testing.T) {
	for _, text := range []string{strings.Repeat("a", TaskStateMaxBytes+3), strings.Repeat("状", 1367)} {
		err := validateTaskState(text)
		if err == nil {
			t.Fatalf("oversized note of %d bytes accepted", len(text))
		}
		for _, want := range []string{
			"at most 4096 UTF-8 bytes",
			fmt.Sprintf("got %d bytes", len(text)),
			"keep only cursors and conclusions in the state note",
			"store long lists in the project knowledge base",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("rejection %q missing %q", err, want)
			}
		}
	}
	if err := validateTaskState(strings.Repeat("状", 1365)); err != nil {
		t.Fatalf("note at %d bytes rejected: %v", len(strings.Repeat("状", 1365)), err)
	}
}

// TestScheduleStateSetStateAliasKeepsRunOnlyGuards locks that the state alias does not bypass the
// current-scheduled-turn key check or the open-draft window.
func TestScheduleStateSetStateAliasKeepsRunOnlyGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("key from no hub prompt refused", func(t *testing.T) {
		node := newFakeHubL4().withMachine()
		s := newStorelessL4(t, node)
		foreign := s.OpenTaskStateDraft() // draft open, but no hub prompt hands out this key
		if _, err := s.ToolScheduleStateSet(ctx, "server", "scheduled",
			json.RawMessage(`{"run_key":"`+foreign+`","state":"x"}`)); err == nil ||
			!strings.Contains(err.Error(), "current scheduled turn") || !strings.Contains(err.Error(), "supervision wake") {
			t.Fatalf("foreign key accepted via state alias: %v", err)
		}
	})

	t.Run("closed draft refused", func(t *testing.T) {
		node := newFakeHubL4().withMachine()
		s := newStorelessL4(t, node)
		key := s.OpenTaskStateDraft()
		node.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: hubRunPrompt(key, "")})
		s.takeTaskStateDraft(key) // the run settled: draft consumed
		if _, err := s.ToolScheduleStateSet(ctx, "server", "scheduled",
			json.RawMessage(`{"run_key":"`+key+`","state":"late"}`)); err == nil ||
			!strings.Contains(err.Error(), "no longer accepting state") || !strings.Contains(err.Error(), "next scheduled run") {
			t.Fatalf("closed draft accepted via state alias: %v", err)
		}
	})
}

func scheduledDraftText(t *testing.T, s *Component, key string) string {
	t.Helper()
	s.SchedState().Mu.Lock()
	defer s.SchedState().Mu.Unlock()
	return s.SchedState().StateDrafts[key].Text
}

// TestTaskStateRunTailNamesTextParameter locks the exact run-prompt line against a hard-coded literal: it must name
// text as the parameter and must not carry the misleading "state text" phrase that made models send state. The
// expected line is written out, not built from taskStateRunTail, so mutating the constant (dropping a clause or
// padding it) fails the test.
func TestTaskStateRunTailNamesTextParameter(t *testing.T) {
	const key = "runkey123"
	const wantLine = "（At the end of this run, if the task state changed, call schedule_state_set with run_key " + key +
		" and text set to the updated state (the parameter is named text, not state; up to 4096 UTF-8 bytes). Keep only cursors and conclusions in the state note; store long lists in the project knowledge base.）"
	if got := TaskStatePrompt(Task{Repeat: RepeatInterval, StateRunKey: key}); got != "\n"+wantLine {
		t.Fatalf("run prompt line drifted:\n got %q\nwant %q", got, "\n"+wantLine)
	}
	for _, wantSub := range []string{
		"the parameter is named text, not state",
		"up to 4096 UTF-8 bytes",
		"Keep only cursors and conclusions in the state note; store long lists in the project knowledge base.",
	} {
		if !strings.Contains(taskStateRunTail, wantSub) {
			t.Errorf("tail missing %q", wantSub)
		}
	}
	if strings.Contains(taskStateRunTail, "updated state text") {
		t.Errorf("tail still contains the misleading phrase %q", "updated state text")
	}
}

// TestRunKeyInAcceptsLegacyTail keeps keys readable from prompts an older hub sent while a run is in flight (#33593,
// #53522).
func TestRunKeyInAcceptsLegacyTail(t *testing.T) {
	for name, tc := range map[string]struct {
		tail string
		want string
	}{
		"oldest wording":   {taskStateRunTailLegacy, "legacykey"},
		"reported wording": {taskStateRunTailReported, "reportedkey"},
		"current wording":  {taskStateRunTail, "currentkey"},
	} {
		item := proto.Item{
			Role:   "user",
			Kind:   proto.KindText,
			Source: &proto.MessageSource{Kind: proto.SourcePatrol},
			Text:   taskStateRunHead + tc.want + tc.tail,
		}
		if got := runKeyIn(item); got != tc.want {
			t.Fatalf("%s tail key = %q, want %q", name, got, tc.want)
		}
	}

	// The hand-typed legacy marker is not a hub prompt and must not hand out a key (#9043).
	typed := proto.Item{Role: "user", Kind: proto.KindText, Text: typedRunKeyLegacy("typedkey")}
	if got := runKeyIn(typed); got != "" {
		t.Fatalf("typed legacy marker handed out key %q", got)
	}
}

func TestSavedStateLookupKeepsRunKeyAndCopiedTaskSeparate(t *testing.T) {
	note := &TaskStateNote{Text: "cursor\n" + taskStateRunHead + "old" + taskStateRunTail}
	task := Task{Repeat: RepeatInterval, StateNote: note, StateRunKey: "current"}
	text := TaskStatePrompt(task)
	prompt := proto.Item{Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourcePatrol}, Text: text}
	if key := runKeyIn(prompt); key != "current" || StripScheduleHeader(text+"\nCheck updates") != "Check updates" {
		t.Fatalf("saved state escaped into the run key or copied task: %q", text)
	}
	if !strings.Contains(text, `{"names":["schedule_state_set"]}`) || !strings.Contains(text, "persona_tool_call") {
		t.Fatalf("no folded state route: %q", text)
	}
	task.StateRunKey = ""
	if strings.Contains(TaskStatePrompt(task), "persona_tools_search") {
		t.Fatal("offered a state write with no live run key")
	}
}
