package computerpersona

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStepSecretRefs(t *testing.T) {
	refs, err := StepSecretRefs(json.RawMessage(`[{"type_text": {"secret": "op://a/b/c"}}, {"tool": "set_value", "args": {"secret": "op://a/b/d"}},
		{"type_text": {"secret": "op://a/b/c"}, "expect": {"text": "op://not/a/ref"}}, {"click": {"name": "x"}}]`))
	if err != nil || !slices.Equal(refs, []string{"op://a/b/c", "op://a/b/d"}) {
		t.Fatalf("%v %v", refs, err)
	}
	if refs, err := StepSecretRefs(json.RawMessage(`"not steps"`)); err != nil || refs != nil {
		t.Fatalf("%v %v", refs, err)
	}
}

func TestStepTargets(t *testing.T) {
	steps := json.RawMessage(`[{"click": {"app": "Example Browser", "role": "button", "name": "Go"}},
		{"tool": "type_text", "args": {"app": "example browser", "text": "x"}}, {"launch_app": {"name": "Calculator"}},
		{"press_key": {"key": "return"}, "expect": [{"app": "Mail", "text": "Sent"}]}, {"tool": "click", "args": {"app": "Notes"}}]`)
	if got := strings.Join(StepTargets(steps), ","); got != "Example Browser,Notes" {
		t.Fatalf("each step's own target, case aside, not what launch_app opens or a check: %s", got)
	}
}

func TestProtectedApp(t *testing.T) {
	for _, c := range []struct {
		id, name string
		want     bool
	}{
		{"com.apple.systempreferences", "System Settings", true},
		{"com.apple.systempreferences", "R\u00e9glages Syst\u00e8me", true},
		{"name:system settings", "System Settings", true},
		{"name:\u7cfb\u7edf\u8bbe\u7f6e", "\u7cfb\u7edf\u8bbe\u7f6e", true},
		{"name:\u30b7\u30b9\u30c6\u30e0\u8a2d\u5b9a", "\u30b7\u30b9\u30c6\u30e0\u8a2d\u5b9a", true},
		{"name:com.apple.systempreferences", "com.apple.systempreferences", true},
		{"com.apple.SecurityAgent", "", true},
		{"", "UserNotificationCenter", true},
		{"com.apple.LocalAuthentication.UIAgent", "coreautha", true},
		{"com.apple.calculator", "Calculator", false},
		{"com.apple.Terminal", "Terminal", false},
		{"name:settings", "Settings", false},
	} {
		if got := protectedapps.Is(c.id, c.name); got != c.want {
			t.Errorf("%q %q: %v, want %v", c.id, c.name, got, c.want)
		}
	}
}

func TestUnnamedSteps(t *testing.T) {
	for _, c := range []struct {
		app, steps string
		want       bool
	}{
		{"Calculator", `[{"tool": "press_key", "args": {"key": "return"}}]`, false},
		{"", `[{"click": {"app": "Calculator", "name": "7"}}]`, false},
		{"", `[{"tool": "click", "args": {"app": "Calculator", "x": 1, "y": 2}}]`, false},
		{"", `[{"launch_app": {"name": "Notes"}}, {"click": {"app": "Notes"}}]`, false},
		{"", `[{"tool": "press_key", "args": {"key": "return"}}]`, true},
		{"", `[{"click": {"app": "Calculator"}}, {"press_key": {"key": "return"}}]`, true},
		{"", `[{"launch_app": {}}]`, true},
	} {
		if got := protectedapps.UnnamedSteps(c.app, json.RawMessage(c.steps)); got != c.want {
			t.Errorf("%q %s: %v, want %v", c.app, c.steps, got, c.want)
		}
	}
}

func TestCallApps(t *testing.T) {
	const screen = "whole screen"
	for _, c := range []struct {
		name, app, script, steps string
		want                     string
		whole                    bool
	}{
		{"computer_state", "", "", "", screen, true},
		{"computer_state", "Calculator", "", "", "Calculator", true},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp('Notes');`, "", "Calculator,Notes", true},
		{"computer_run", "", `const a = await cua.getApp(name);`, "", "", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp(other);`, "", "Calculator", false},
		{"computer_run", "", `return 1`, "", "", false},
		{"computer_run", "", "", `[{"click": {"app": "Calculator", "name": "6"}}, {"click": {"app": "Calculator", "name": "7"}}]`, "Calculator", true},
		{"computer_run", "Notes", "", `[{"tool": "press_key", "args": {"key": "return"}}]`, "Notes", true},
		{"computer_run", "", "", `[{"tool": "press_key", "args": {"key": "return"}}]`, "", false},
		{"computer_run", "Calculator", "", `[{"launch_app": {"name": "Terminal"}}]`, "Terminal", true},
		{"computer_run", "Calculator", "", `[{"tool": "launch_app", "args": {"name": "Terminal"}}, {"click": {"name": "7"}}]`, "Terminal,Calculator", true},
		{"computer_run", "", "", `[{"launch_app": {"bundle_id": "com.apple.Terminal"}}]`, "com.apple.Terminal", true},
		{"computer_run", "Calculator", "", `[{"launch_app": {}}, {"click": {"name": "7"}}]`, "Calculator", false},
		{"computer_run", "Calculator", "", `[{"tool": "launch_app"}]`, "", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch("Terminal");`, "", "Calculator,Terminal", true},
		{"computer_run", "", `await cua.launch('Terminal'); return 1`, "", "Terminal", true},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch(name);`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp ("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua.getApp/*x*/("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const b = await cua["getApp"]("Terminal"); await b.click();`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch ("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.launch/*x*/("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); const f = cua.launch; await f("Terminal");`, "", "Calculator", false},
		{"computer_run", "", `const a = await cua.getApp("Calculator"); await cua.getApp("Term\u0069nal");`, "", "Calculator", false},
	} {
		apps, whole := CallApps(c.name, c.app, c.script, json.RawMessage(c.steps), screen)
		if strings.Join(apps, ",") != c.want || whole != c.whole {
			t.Errorf("%s %q %q %q: %v %v, want %q %v", c.name, c.app, c.script, c.steps, apps, whole, c.want, c.whole)
		}
	}
}

func TestComputerResultCutsLongOutput(t *testing.T) {
	const most = 20
	long := `"` + strings.Repeat("\u754c", most) + `"`
	res := ComputerResult(&proto.ComputerResult{Output: json.RawMessage(long)}, most)
	text := res.Content[0].Text
	if len(text) > most+100 || !strings.Contains(text, "more bytes") || !strings.HasPrefix(text, "\"\u754c") {
		t.Fatalf("%d %q", len(text), text)
	}
	if strings.ContainsRune(text, '\ufffd') {
		t.Fatal("cut inside a character")
	}
}

func TestSameComputerJobsAndDisplaysByValue(t *testing.T) {
	same := proto.Computer{Job: &proto.ComputerJob{Kind: "install", State: "running"}}
	again := proto.Computer{Job: &proto.ComputerJob{Kind: "install", State: "running"}}
	if !SameComputer(same, again) || SameComputer(same, proto.Computer{}) {
		t.Fatal("jobs compare by value")
	}
	two := func() []proto.Display {
		return []proto.Display{{ID: 1, Width: 1512, Height: 982, Main: true}, {ID: 2, X: 1512, Width: 1920, Height: 1080}}
	}
	if !SameComputer(proto.Computer{Displays: two()}, proto.Computer{Displays: two()}) || SameComputer(proto.Computer{Displays: two()}, proto.Computer{}) {
		t.Fatal("displays compare by value")
	}
}
