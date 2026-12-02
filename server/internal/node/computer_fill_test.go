package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	computerFillUser = `synthetic-user "q" \ é` // a value JSON must escape, to see it written and hidden in escaped form
	computerFillApp  = "com.example.signin"
)

// computerFillTest is a resident node with staged values, a cua-driver that keeps what it read on stdin (input.json)
// and answers with it (as an observe read shows a field's value), and the call's secrets.
func computerFillTest(t *testing.T, values ...string) (string, proto.ComputerSecretFill) {
	t.Helper()
	n := fillTestNode(t)
	mem := computerFillMemory
	computerFillMemory = &fillMemory{m: map[string]*sessionFills{}}
	t.Cleanup(func() { computerFillMemory = mem })
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
status) echo "Cua Driver daemon is running"; exit 0 ;;
call) input=$(cat); printf '%s' "$input" > "` + filepath.Join(dir, "input.json") + `"
  case "$input" in *fail-step*) printf 'step 2 failed: %s\n' "$input" >&2; exit 3 ;; esac
  printf '{"steps": [{"status": "ok"}], "observe": %s}\n' "$input" ;;
esac
`
	bin := filepath.Join(dir, "cua-driver")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cuaBin = func() string { return bin }
	t.Cleanup(func() { cuaBin = findCua })
	staged, err := stageFillForTest(t, n, values...)
	if err != nil {
		t.Fatal(err)
	}
	sec := proto.ComputerSecretFill{Ticket: staged.Ticket, App: computerFillApp, Items: []proto.BrowserSecretItem{
		{Ref: "op://Personal/Example Login/username", Kind: proto.SecretKindText},
		{Ref: "op://Personal/Example Login/password", Kind: proto.SecretKindConcealed},
		{Ref: "op://Personal/Example Login/one-time password", Kind: proto.SecretKindOTP},
	}[:len(values)]}
	return dir, sec
}

func computerFillParams(t *testing.T, sec proto.ComputerSecretFill, args string) json.RawMessage {
	t.Helper()
	s, _ := json.Marshal(sec)
	return json.RawMessage(`{"session": "persona-c1", "tool": "run_steps", "secrets": ` + string(s) + `, "args": ` + args + `}`)
}

const computerFillSteps = `{"app": "com.example.signin", "steps": [
	{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}},
	{"tool": "set_value", "args": {"role": "AXSecureTextField", "name": "Password", "secret": "op://Personal/Example Login/password"}},
	{"type_text": {"role": "textfield", "name": "Code", "secret": "op://Personal/Example Login/one-time password"}},
	{"click": {"role": "button", "name": "Sign In"}, "expect": [{"text": "Welcome"}]},
	{"press_key": {"key": "return"}}], "observe": {}}`

func TestComputerFillPutsValuesOnlyIntoCuaDriversInput(t *testing.T) {
	dir, sec := computerFillTest(t, computerFillUser, fillTestPassword, fillTestOTP)
	res, err := computerCall(context.Background(), computerFillParams(t, sec, computerFillSteps))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "input.json"))
	var in struct {
		App     string           `json:"app"`
		Session string           `json:"session"`
		Steps   []map[string]any `json:"steps"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatalf("Cua Driver's input does not read: %v", err)
	}
	code, _ := currentCode([]byte(fillTestOTP), time.Now())
	arg := func(i int, tool, key string) any {
		a, _ := in.Steps[i][tool].(map[string]any)
		return a[key]
	}
	if in.App != computerFillApp || in.Session != "persona-c1" || arg(0, "type_text", "text") != computerFillUser ||
		in.Steps[1]["tool"] != "set_value" || arg(1, "args", "value") != fillTestPassword || arg(2, "type_text", "text") != code {
		t.Fatalf("the values in their steps: %s", raw)
	}
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "op://") || strings.Contains(string(raw), "otpauth") {
		t.Fatalf("a reference or the one-time password's secret reached Cua Driver: %s", raw)
	}
	out := string(res.Output) + res.Text
	for _, v := range []string{"synthetic-user", fillTestPassword, code, "GEZDGNBV"} {
		if strings.Contains(out, v) {
			t.Fatalf("%q in the answer: %s", v, out)
		}
	}
	if !json.Valid(res.Output) || !strings.Contains(out, "***") {
		t.Fatalf("the answer, scrubbed and still JSON: %s", out)
	}
	// The conversation's next computer results stay scrubbed (a computer_state that reads the field).
	res, err = computerCall(context.Background(), json.RawMessage(`{"session": "persona-c1", "tool": "get_window_state", "args": {"pid": 1, "window_id": 2, "note": `+
		string(fillJSONString([]byte(computerFillUser)))+`}}`))
	if err != nil || strings.Contains(string(res.Output)+res.Text, "synthetic-user") {
		t.Fatalf("a later read shows the value: %s %v", res.Output, err)
	}
	// Another conversation's are not touched.
	res, _ = computerCall(context.Background(), json.RawMessage(`{"session": "persona-c2", "tool": "get_window_state", "args": {"note": "synthetic-user"}}`))
	if !strings.Contains(string(res.Output), "synthetic-user") {
		t.Fatalf("another conversation's result was scrubbed: %s", res.Output)
	}
}

func TestComputerFillHidesValuesInAFailure(t *testing.T) {
	_, sec := computerFillTest(t, computerFillUser, fillTestPassword)
	_, err := computerCall(context.Background(), computerFillParams(t, sec, `{"app": "com.example.signin", "steps": [
		{"set_value": {"role": "AXSecureTextField", "name": "fail-step", "secret": "op://Personal/Example Login/password"}}]}`))
	if err == nil || strings.Contains(err.Error(), fillTestPassword) || !strings.Contains(err.Error(), "***") {
		t.Fatalf("Cua Driver's failure, scrubbed: %v", err)
	}
}

func TestComputerFillRefusesStepsThatCouldCarryTheValueElsewhere(t *testing.T) {
	for _, c := range []struct{ name, args, want string }{
		{"no app", `{"steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, "approved"},
		{"another app", `{"app": "com.example.editor", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, "approved"},
		{"the batch's pid", `{"app": "com.example.signin", "pid": 42, "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"pid"`},
		{"a step's own app", `{"app": "com.example.signin", "steps": [{"click": {"app": "TextEdit", "role": "button", "name": "New"}},
			{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"app"`},
		{"an element token", `{"app": "com.example.signin", "steps": [{"type_text": {"element_token": "s0000002a:11", "secret": "op://Personal/Example Login/username"}}]}`, `"element_token"`},
		{"a point", `{"app": "com.example.signin", "steps": [{"click": {"x": 10, "y": 20}}, {"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"x"`},
		{"a shortcut", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"hotkey": {"keys": ["cmd", "c"]}}]}`, `"hotkey"`},
		{"a shortcut as tool", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"tool": "hotkey", "args": {"keys": ["cmd", "a"]}}]}`, `"hotkey"`},
		{"a modifier", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"press_key": {"key": "c", "modifiers": ["cmd"]}}]}`, `"modifiers"`},
		{"a drag", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"drag": {}}]}`, `"drag"`},
		{"a value check", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}, "expect": [{"role": "textfield", "value_contains": "a"}]}]}`, `"value_contains"`},
		{"a value wait", `{"app": "com.example.signin", "steps": [{"wait_for": {"value": "x"}}, {"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"value"`},
		{"a check in another app", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}, "expect": {"app": "TextEdit", "text": "x"}}]}`, `"app"`},
		{"a password into a text field", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/password"}}]}`, "password field"},
		{"a password without a role", `{"app": "com.example.signin", "steps": [{"set_value": {"name": "Password", "secret": "op://Personal/Example Login/password"}}]}`, "password field"},
		{"a user name into a button", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "button", "secret": "op://Personal/Example Login/username"}}]}`, "text field"},
		{"secret and text", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "text": "x", "secret": "op://Personal/Example Login/username"}}]}`, "not both"},
		{"a click with a secret", `{"app": "com.example.signin", "steps": [{"click": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"secret"`},
		{"an unapproved reference", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Other/username"}}]}`, "not approved"},
		{"no fill", `{"app": "com.example.signin", "steps": [{"click": {"role": "button", "name": "Sign In"}}]}`, "no step fills"},
		{"otp without secret", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "text": "x", "otp": true}}]}`, "otp goes with secret"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, sec := computerFillTest(t, computerFillUser, fillTestPassword)
			_, err := computerCall(context.Background(), computerFillParams(t, sec, c.args))
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "Nothing was filled") {
				t.Fatalf("want a refusal with %s: %v", c.want, err)
			}
			if strings.Contains(err.Error(), fillTestPassword) || strings.Contains(err.Error(), "synthetic-user") {
				t.Fatalf("a value in the refusal: %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "input.json")); statErr == nil {
				t.Fatal("Cua Driver was called")
			}
			if _, err := computerCall(context.Background(), computerFillParams(t, sec, computerFillSteps)); err == nil {
				t.Fatal("a refused call's ticket worked again")
			}
		})
	}
}

func TestComputerFillTicketAndToolChecks(t *testing.T) {
	_, sec := computerFillTest(t, computerFillUser)
	ok := `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`
	for name, params := range map[string]string{
		"not run_steps":  `{"session": "persona-c1", "tool": "run_script", "secrets": {"ticket": "x", "app": "a", "items": [{"ref": "op://a/b/c"}]}, "args": {"script": "1"}}`,
		"no session":     `{"tool": "run_steps", "secrets": {"ticket": "x", "app": "a", "items": [{"ref": "op://a/b/c"}]}, "args": {}}`,
		"unknown ticket": string(computerFillParams(t, proto.ComputerSecretFill{Ticket: "nope", App: computerFillApp, Items: sec.Items}, ok)),
		"no items":       string(computerFillParams(t, proto.ComputerSecretFill{Ticket: sec.Ticket, App: computerFillApp}, ok)),
		"items and values": string(computerFillParams(t, proto.ComputerSecretFill{Ticket: sec.Ticket, App: computerFillApp,
			Items: append(sec.Items, proto.BrowserSecretItem{Ref: "op://Personal/Example Login/password"})}, ok)),
	} {
		if _, err := computerCall(context.Background(), json.RawMessage(params)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := (&Node{}).lcuComputerCall(context.Background(), computerFillParams(t, sec, ok)); err == nil || !strings.Contains(err.Error(), "LCU") {
		t.Fatalf("LCU ran a call that fills: %v", err)
	}
}

func TestFillJSONStringWritesWhatEncodingJSONReads(t *testing.T) {
	for _, v := range []string{"plain", `q"uote\back`, "tab\tnl\n", "é ü 中文 🙂", "  ", "\x01\x1f<>&"} {
		var back string
		if err := json.Unmarshal(fillJSONString([]byte(v)), &back); err != nil || back != v {
			t.Errorf("%q: %q %v", v, back, err)
		}
	}
}
