package codexhooks

import (
	"encoding/json"
	"testing"
)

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
