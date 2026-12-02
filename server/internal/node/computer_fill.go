package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// Secret fills in computer_run (docs/extensions/secret-providers.md "Filling an app", #20352): run_steps whose
// type_text / set_value steps carry {"secret": "op://…"} instead of the text, after the user approved the hand-off
// card. The manager staged the values here under a one-time ticket (secret.stage with fill, as a browser fill); the
// node puts each into its step's arguments only in the input it hands Cua Driver on stdin, never in a process
// argument, a log or what the call returns.
//
// So that a value lands only where the card said, a call that fills is held to:
//   - run_steps in the one app the card names: the batch's app is that bundle id, and no step, check or the batch
//     names another app, window, process or element token, or a point on the screen (a later step inherits an
//     earlier step's window, so one stray step would carry the value elsewhere). Steps name targets by role and name.
//   - a password only into a password field (fillRoles), a one-time code or other text into a text field.
//   - clicks, typing, setting a value and single keys without modifiers: no shortcuts (copy, paste, select all),
//     drags or pointer moves, and no check that reads a field's value (value, value_contains), which would answer
//     what the field holds.
//
// What the call returns, and the conversation's computer results for fillScrubKeep after, has the values replaced
// (computerFillMemory). A screenshot is not: a text field (a user name) shows what it holds, a password field dots.

// computerFillMemory is each conversation's computer fills on this node, by Cua Driver session label, as
// browserFillMemory is its browser fills'.
var computerFillMemory = &fillMemory{m: map[string]*sessionFills{}}

// fillStepArgs are the tools a step of a call that fills may use, and the arguments each may take.
var fillStepArgs = map[string][]string{
	"click":        {"role", "name", "nth", "action", "button", "delivery_mode"},
	"double_click": {"role", "name", "nth", "delivery_mode"},
	"right_click":  {"role", "name", "nth", "delivery_mode"},
	"type_text":    {"role", "name", "nth", "delivery_mode", "delay_ms", "text", "secret", "otp"},
	"set_value":    {"role", "name", "nth", "value", "secret", "otp"},
	"press_key":    {"key", "delivery_mode"},
}

var (
	// fillStepKeys are what a step of a call that fills may hold beside its tool: {tool, args} or {<tool>: args}.
	fillStepKeys = []string{"tool", "args", "wait_for", "expect", "timeout_ms"}
	// fillCheckKeys are what its wait_for and expect may check: never a field's value.
	fillCheckKeys = []string{"role", "name", "text", "gone", "enabled", "selected", "timeout_ms"}
	// fillBatchKeys are run_steps' own arguments in a call that fills.
	fillBatchKeys = []string{"steps", "app", "observe", "delay_ms", "delivery_mode", "foreground_fallback", "session"}
)

// fillRoles are the roles a step that fills a value of kind (or a one-time code) may name, lower-cased: a password
// only a password field (AXSecureTextField, the subrole macOS gives NSSecureTextField); other text a text field.
func fillRoles(kind proto.SecretKind, otp bool) []string {
	secure := []string{"axsecuretextfield", "securetextfield"}
	if otp || kind == proto.SecretKindText {
		return append([]string{"textfield", "axtextfield", "searchfield", "axsearchfield", "combobox", "axcombobox"}, secure...)
	}
	return secure
}

// computerFill is one call's fills: the values in the order of their items.
type computerFill struct {
	sec    proto.ComputerSecretFill
	values [][]byte
	// used are the values handed to steps, the one-time codes among them: hidden in what the call returns.
	used [][]byte
}

// fillPlaceholder stands in a step for its value until the input is written (fillInput), so the value is never a Go
// string; it holds no character JSON escapes.
func fillPlaceholder(nonce string, i int) string {
	return fmt.Sprintf("@@persona-fill-%s-%d@@", nonce, i)
}

// steps checks run_steps' args (session label added) against the rules above and puts placeholders where values go:
// an error for the model, never a value, when a step breaks one.
func (f *computerFill) steps(args map[string]any, nonce string, now time.Time) (map[int][]byte, error) {
	for _, k := range slices.Sorted(maps.Keys(args)) {
		if !slices.Contains(fillBatchKeys, k) {
			return nil, fmt.Errorf("a call that fills a secret runs steps in the one app approved: %q is not allowed (name targets by role and name)", k)
		}
	}
	if app, _ := args["app"].(string); app == "" || app != string(f.sec.App) {
		return nil, errors.New("a call that fills a secret runs in the app the user approved, given as app")
	}
	steps, ok := args["steps"].([]any)
	if !ok || len(steps) == 0 {
		return nil, errors.New("steps: a list of steps")
	}
	fills := map[int][]byte{}
	for i, raw := range steps {
		step, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("step %d: an object", i+1)
		}
		tool, a, err := fillStepOf(step)
		if err != nil {
			return nil, fmt.Errorf("step %d: %v", i+1, err)
		}
		for _, check := range []string{"wait_for", "expect"} {
			if err := fillChecks(step[check]); err != nil {
				return nil, fmt.Errorf("step %d: %s: %v", i+1, check, err)
			}
		}
		if tool == "" {
			continue
		}
		allowed := fillStepArgs[tool]
		for _, k := range slices.Sorted(maps.Keys(a)) {
			if !slices.Contains(allowed, k) {
				return nil, fmt.Errorf("step %d (%s): %q is not allowed in a call that fills a secret (name the target by role and name, in the approved app)", i+1, tool, k)
			}
		}
		ref, has := a["secret"]
		if !has {
			if _, otp := a["otp"]; otp {
				return nil, fmt.Errorf("step %d (%s): otp goes with secret", i+1, tool)
			}
			continue
		}
		v, err := f.value(i, tool, a, ref, now)
		if err != nil {
			return nil, err
		}
		key := map[string]string{"type_text": "text", "set_value": "value"}[tool]
		delete(a, "secret")
		delete(a, "otp")
		a[key] = fillPlaceholder(nonce, len(fills))
		fills[len(fills)] = v
	}
	if len(fills) == 0 {
		return nil, errors.New(`no step fills a secret: give {"secret": "op://…"} in a type_text or set_value step`)
	}
	return fills, nil
}

// value is the value step i (a tool's args a) fills: its item's, or the current one-time code of it.
func (f *computerFill) value(i int, tool string, a map[string]any, ref any, now time.Time) ([]byte, error) {
	if tool != "type_text" && tool != "set_value" {
		return nil, fmt.Errorf("step %d (%s): only type_text and set_value take a secret", i+1, tool)
	}
	if _, ok := a[map[string]string{"type_text": "text", "set_value": "value"}[tool]]; ok {
		return nil, fmt.Errorf("step %d (%s): give secret or text, not both", i+1, tool)
	}
	s, _ := ref.(string)
	at := slices.IndexFunc(f.sec.Items, func(it proto.BrowserSecretItem) bool { return it.Ref == s })
	if at < 0 {
		return nil, fmt.Errorf("step %d (%s): this reference was not approved for this call", i+1, tool)
	}
	otpArg, isBool := a["otp"].(bool)
	if _, given := a["otp"]; given && !isBool {
		return nil, fmt.Errorf("step %d (%s): otp is true or false", i+1, tool)
	}
	kind := f.sec.Items[at].Kind
	otp := otpArg || kind == proto.SecretKindOTP // a one-time password's secret is never filled as it is
	role, _ := a["role"].(string)
	if roles := fillRoles(kind, otp); !slices.Contains(roles, strings.ToLower(strings.TrimSpace(role))) {
		what := "a password goes only into a password field: name it with role AXSecureTextField"
		if otp || kind == proto.SecretKindText {
			what = "this value goes only into a text field: name it with role textfield (or AXSecureTextField)"
		}
		return nil, fmt.Errorf("step %d (%s): %s", i+1, tool, what)
	}
	if !otp {
		return f.values[at], nil
	}
	code, err := currentCode(f.values[at], now)
	if err != nil {
		return nil, fmt.Errorf("step %d (%s): %v", i+1, tool, err)
	}
	b := []byte(code)
	f.used = append(f.used, b)
	return b, nil
}

// fillStepOf is a step's tool and its args: {tool, args} or {<tool>: args}; "" for a step that only checks.
func fillStepOf(step map[string]any) (string, map[string]any, error) {
	tool := ""
	var args any
	for _, k := range slices.Sorted(maps.Keys(step)) {
		v := step[k]
		switch {
		case slices.Contains(fillStepKeys, k):
		case fillStepArgs[k] != nil && tool == "":
			tool, args = k, v
		default:
			return "", nil, fmt.Errorf("%q is not allowed in a call that fills a secret: steps click, type, set values and press single keys, in the approved app", k)
		}
	}
	if t, ok := step["tool"]; ok {
		s, _ := t.(string)
		if tool != "" || fillStepArgs[s] == nil {
			return "", nil, fmt.Errorf("tool %q is not allowed in a call that fills a secret: steps click, type, set values and press single keys", s)
		}
		tool, args = s, step["args"]
	} else if _, ok := step["args"]; ok {
		return "", nil, errors.New("args goes with tool")
	}
	if tool == "" {
		return "", nil, nil
	}
	a, ok := args.(map[string]any)
	if !ok {
		if args != nil {
			return "", nil, fmt.Errorf("%s: its arguments are an object", tool)
		}
		a = map[string]any{}
		if _, wrapped := step["tool"]; wrapped {
			step["args"] = a
		} else {
			step[tool] = a
		}
	}
	return tool, a, nil
}

// fillChecks refuses a wait_for or expect (one check or a list) that names another app, window or point, or reads a
// field's value.
func fillChecks(v any) error {
	var checks []any
	switch c := v.(type) {
	case nil:
		return nil
	case map[string]any:
		checks = []any{c}
	case []any:
		checks = c
	default:
		return errors.New("a check is an object")
	}
	for _, raw := range checks {
		c, ok := raw.(map[string]any)
		if !ok {
			return errors.New("a check is an object")
		}
		for _, k := range slices.Sorted(maps.Keys(c)) {
			if !slices.Contains(fillCheckKeys, k) {
				return fmt.Errorf("%q is not allowed in a call that fills a secret (a check never reads a field's value)", k)
			}
		}
	}
	return nil
}

// fillInput is args as JSON with each placeholder replaced by its value, JSON-escaped: the input Cua Driver reads on
// stdin. The caller zeroes it.
func fillInput(args map[string]any, nonce string, fills map[int][]byte) ([]byte, error) {
	plain, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	out := plain
	for i, v := range fills {
		ph := []byte(`"` + fillPlaceholder(nonce, i) + `"`)
		if bytes.Count(out, ph) != 1 {
			clear(out)
			return nil, errors.New("computer.call: a fill's place is not in the steps once")
		}
		next := bytes.Replace(out, ph, fillJSONString(v), 1)
		clear(out)
		out = next
	}
	return out, nil
}

// fillJSONString is v (valid UTF-8 without NUL) as a JSON string, written without making it a Go string.
func fillJSONString(v []byte) []byte {
	out := make([]byte, 0, len(v)+2)
	out = append(out, '"')
	for i := 0; i < len(v); {
		c := v[i]
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c < 0x20:
			out = append(out, fmt.Appendf(nil, `\u%04x`, c)...)
		case c < utf8.RuneSelf:
			out = append(out, c)
		default:
			r, n := utf8.DecodeRune(v[i:])
			if r == ' ' || r == ' ' {
				out = append(out, fmt.Appendf(nil, `\u%04x`, r)...)
			} else {
				out = append(out, v[i:i+n]...)
			}
			i += n
			continue
		}
		i++
	}
	return append(out, '"')
}

// startComputerFill takes a call's staged values (ticket) and checks they match its items.
func startComputerFill(sec proto.ComputerSecretFill) (*computerFill, error) {
	if sec.App == "" || len(sec.Items) == 0 || len(sec.Items) > proto.SecretFillMost {
		return nil, errors.New("computer.call: secrets need the app and 1 to 8 items")
	}
	values := fillStage().takeFill(sec.Ticket)
	if values == nil {
		return nil, errors.New("the approved values are gone (the ticket is unknown, used or expired): call again")
	}
	if len(values) != len(sec.Items) {
		clearValues(values)
		return nil, errors.New("computer.call: the staged values do not match the items")
	}
	return &computerFill{sec: sec, values: values}, nil
}

// stop zeroes the values and the codes.
func (f *computerFill) stop() {
	clearValues(f.values)
	clearValues(f.used)
}

// scrubComputer hides scrub's values in what a computer call returns: its JSON (inside its strings, escaped forms
// too) and its text, never its image.
func scrubComputer(scrub *secretScrubber, res *proto.ComputerResult) {
	if scrub == nil || res == nil {
		return
	}
	if len(res.Output) > 0 {
		out := scrub.bytes(scrub.line(res.Output))
		if json.Valid(out) {
			res.Output = out
		} else { // garbled by a value that spans JSON syntax: kept as text, scrubbed
			res.Output, res.Text = nil, string(out)
		}
	}
	res.Text = scrubText(scrub, res.Text)
}
