package readonlyguard

import (
	"encoding/json"
	"testing"
)

func TestReadonlyTurnRefusals(t *testing.T) {
	cwd := t.TempDir()
	key := func(command string) DenialKey {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": command})
		verdict := Evaluate("Bash", raw, cwd, nil)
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
		if stop, alert := turn.Refuse(worker, id, refusal); stop != wantStop || alert != wantAlert {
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
	check("sibling", "2", other, true, false)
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
		verdict := Evaluate("Bash", raw, cwd, nil)
		if verdict.Allowed || verdict.Code != "deny_shell_syntax" || verdict.Subject != "Bash" {
			t.Fatalf("fixture %d: want an unattributed shell refusal, got %+v", i, verdict)
		}
		if stop, alert := turn.Refuse("child", tc.id, RefusalKey("Bash", verdict, raw)); stop || alert {
			t.Fatalf("fixture %d: stop=%v alert=%v", i, stop, alert)
		}
	}
}
