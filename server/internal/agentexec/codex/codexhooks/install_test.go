package codexhooks

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestRollbackCleanupRecognizesCompatibleLauncher(t *testing.T) {
	command := `exec '/home/u/.persona/bin/codex-hook/personad' codex-hook --persona-home '/home/u/.persona'`
	raw, err := MarshalPlain(Handler{Command: command, Type: "command"})
	if err != nil {
		t.Fatal(err)
	}
	words := shellWords(command)
	if len(words) < 2 || words[0] != "exec" || !Binary(words[1]) {
		t.Fatalf("N-1 would not recognize %v", words)
	}
	groups := []json.RawMessage{json.RawMessage(`{"hooks":[` + string(raw) + `]}`)}
	kept := slices.DeleteFunc([]json.RawMessage{raw}, func(h json.RawMessage) bool {
		var hook struct{ Command string }
		if json.Unmarshal(h, &hook) != nil {
			return false
		}
		w := shellWords(hook.Command)
		if len(w) > 0 && w[0] == "exec" {
			w = w[1:]
		}
		return len(w) >= 2 && Binary(w[0]) && w[1] == Command
	})
	if len(kept) != 0 {
		t.Fatalf("N-1 rollback would retain the launcher: %s", kept)
	}
	clean := ReplaceHookGroups(groups, json.RawMessage(`{"hooks":[]}`))
	if len(clean) != 1 {
		t.Fatalf("replacement groups = %d, want one canonical group", len(clean))
	}
}

func TestIsPersonaHookRecognizesStableLauncher(t *testing.T) {
	for _, command := range []string{
		`exec '/home/u/.persona/bin/persona-codex-hook' codex-hook --persona-home '/home/u/.persona'`,
		`"C:\Users\用户\.persona\bin\persona-codex-hook.cmd" codex-hook --persona-home "C:\Users\用户\.persona"`,
	} {
		raw, err := json.Marshal(struct {
			Command string `json:"command"`
		}{Command: command})
		if err != nil {
			t.Fatal(err)
		}
		if !IsPersonaHook(raw) {
			t.Errorf("Persona launcher was not recognized: %s", command)
		}
	}
}
