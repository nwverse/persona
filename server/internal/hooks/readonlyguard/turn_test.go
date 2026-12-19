package readonlyguard

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/readonlycmd"
)

func recordedTool(use, batch string) ToolMessages {
	return ToolMessages{byUse: map[string]string{use: batch}}
}

func TestReadonlyTurnRefusals(t *testing.T) {
	cwd := t.TempDir()
	key := func(command string) DenialKey {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": command})
		verdict := readonlycmd.EvaluateForDispatch(raw, cwd, nil)
		if verdict.Allowed {
			t.Fatalf("fixture unexpectedly allowed: %q", command)
		}
		return RefusalKey("Bash", verdict, raw)
	}
	first, same, other := key("find . -fprint first"), key("find . -fprint second"), key("git diff --output=first")
	if first != same || first == other {
		t.Fatal("parsed refusals must distinguish command names and ignore their arguments")
	}
	if key("find . > first") != key("find . > second") || key("find . > first") == key("git status > first") {
		t.Fatal("simple syntax denials must distinguish command names and ignore their arguments")
	}

	var turn Turn
	check := func(worker, id string, refusal DenialKey, wantStop, wantAlert bool) {
		t.Helper()
		if stop, alert := turn.Refuse(worker, id, recordedTool(id, id), refusal); stop != wantStop || alert != wantAlert {
			t.Fatalf("%s/%s: stop=%v alert=%v, want %v/%v", worker, id, stop, alert, wantStop, wantAlert)
		}
	}
	check("child", "1", first, false, false)
	check("child", "1", first, false, false)
	check("child", "2", other, false, false)
	check("child", "1", first, false, false)
	check("sibling", "1", other, false, false)
	check("child", "3", first, false, false)
	turn.Progress("child")
	check("child", "3", first, false, false)
	check("child", "4", first, false, false)
	check("child", "5", same, true, true)
	check("child", "5", same, true, false)
	check("sibling", "2", other, true, true)
	turn = Turn{}
	check("child", "6", first, false, false)
}

func TestReadonlyTurnDoesNotStopForUnattributedCommands(t *testing.T) {
	cwd := t.TempDir()
	var turn Turn
	for i, tc := range []struct{ id, command string }{
		{"first", "git status > fixture && git --version"},
		{"second", "rg --version && find . > fixture"},
	} {
		raw, err := json.Marshal(map[string]string{"command": tc.command})
		if err != nil {
			t.Fatal(err)
		}
		verdict := readonlycmd.EvaluateForDispatch(raw, cwd, nil)
		if verdict.Allowed || verdict.Code != "deny_shell_syntax" || verdict.Subject != "Bash" {
			t.Fatalf("fixture %d: want an unattributed shell refusal, got %+v", i, verdict)
		}
		if stop, alert := turn.Refuse("child", tc.id, recordedTool(tc.id, tc.id), RefusalKey("Bash", verdict, raw)); stop || alert {
			t.Fatalf("fixture %d: stop=%v alert=%v", i, stop, alert)
		}
	}
}

func TestReadonlyTurnStopsOnlyAcrossAssistantMessages(t *testing.T) {
	for _, tc := range []struct {
		tool          string
		first, second string
	}{
		{"Edit", `{"file_path":"a.go"}`, `{"file_path":"b.go"}`},
		{"PowerShell", `{"command":"Get-ChildItem src"}`, `{"command":"Get-Content README.md"}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			var turn Turn
			for i, call := range []struct{ id, batch, input string }{
				{"use-1", "same-message", tc.first},
				{"use-2", "same-message", tc.second},
				{"use-3", "next-message", tc.second},
			} {
				raw := json.RawMessage(call.input)
				verdict := readonlycmd.Verdict{Code: "write_denied", Subject: tc.tool}
				want := i == 2
				if stop, alert := turn.Refuse("", call.id, recordedTool(call.id, call.batch), RefusalKey(tc.tool, verdict, raw)); stop != want || alert != want {
					t.Fatalf("%s: stop=%v alert=%v, want %v", call.id, stop, alert, want)
				}
			}
		})
	}
}

func TestReadonlyTurnRequiresKnownMessageBoundary(t *testing.T) {
	var turn Turn
	turn.SetLimit(8)
	key := DenialKey{tool: "Write", reason: "write_denied"}
	for i, batch := range []string{"", "message-a", "", "message-b"} {
		use := string(rune('a' + i))
		if stop, alert := turn.Refuse("", use, recordedTool(use, batch), key); stop || alert {
			t.Fatalf("call %d with incomplete boundary: stop=%v alert=%v", i, stop, alert)
		}
	}
	if stop, alert := turn.Refuse("", "e", recordedTool("e", "message-c"), key); !stop || !alert {
		t.Fatalf("known boundary: stop=%v alert=%v", stop, alert)
	}
}

func TestReadonlyStopsOnSixthCallAfterDelayedBoundary(t *testing.T) {
	var turn Turn
	turn.SetLimit(8) // Show that the recovered boundary works before the cap.
	find := RefusalKey("Bash", readonlycmd.EvaluateForDispatch(json.RawMessage(`{"command":"find . -fprint /dev/null"}`), t.TempDir(), nil), nil)
	calls := []struct {
		key      DenialKey
		messages ToolMessages
	}{
		{DenialKey{tool: "Bash", reason: "deny_shell_syntax"}, ToolMessages{}},
		{DenialKey{tool: "Bash", reason: "deny_shell_syntax"}, recordedTool("1", "first")},
		{find, recordedTool("2", "second")},
		{find, ToolMessages{byUse: map[string]string{"3": "shared", "4": "shared"}, latest: "shared"}},
		{find, ToolMessages{byUse: map[string]string{"3": "shared", "4": "shared"}, latest: "shared"}},
		{find, ToolMessages{byUse: map[string]string{"4": "shared", "5": "next"}, latest: "next"}},
	}
	for i, call := range calls {
		use := string(rune('1' + i))
		want := i == len(calls)-1
		if stop, alert := turn.Refuse("child", use, call.messages, call.key); stop != want || alert != want {
			t.Fatalf("call %s: stop=%v alert=%v, want %v", use, stop, alert, want)
		}
	}
}

func TestReadonlyThreeSiblingsAndHardLimit(t *testing.T) {
	var turn Turn
	key := DenialKey{tool: "PowerShell", reason: "write_denied"}
	for i, use := range []string{"a", "b", "c", "d", "e"} {
		wantStop := i >= 3
		if stop, alert := turn.Refuse("child", use, recordedTool(use, "shared"), key); stop != wantStop || alert != (i == 3) {
			t.Fatalf("call %d: stop=%v alert=%v", i+1, stop, alert)
		}
	}
	turn.Reset()
	turn.SetLimit(5)
	for i, use := range []string{"a", "b", "c", "d", "e"} {
		if stop, alert := turn.Refuse("child", use, ToolMessages{}, key); stop != (i == 4) || alert {
			t.Fatalf("call %d after reset: stop=%v alert=%v", i+1, stop, alert)
		}
	}
}
