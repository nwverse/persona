package computerpersona

// steps.go holds pure run_steps inspection helpers shared by the extmgr root and the native write-path translator.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/protectedapps"
)

// StepSecretRefs are the references steps give as {"secret": ...} in a step's arguments, in the order they first
// appear; an error when one is not a string.
func StepSecretRefs(steps json.RawMessage) ([]string, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(steps, &list) != nil {
		return nil, nil // not steps Persona can read: Cua Driver says what is wrong
	}
	var refs []string
	for i, step := range list {
		for k, raw := range step {
			switch k {
			case "tool", "wait_for", "expect", "timeout_ms":
				continue
			}
			var args map[string]json.RawMessage
			if json.Unmarshal(raw, &args) != nil {
				continue
			}
			secret, ok := args["secret"]
			if !ok {
				continue
			}
			var ref string
			if json.Unmarshal(secret, &ref) != nil || strings.TrimSpace(ref) == "" {
				return nil, fmt.Errorf("step %d: secret is a reference such as \"op://vault/item/field\"", i+1)
			}
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs, nil
}

// StepTargets are the apps run_steps steps name as their own target ({"tool": ..., "args": {"app": ...}} or
// {"click": {"app": ...}}), case aside; not an app a launch_app step opens.
func StepTargets(steps json.RawMessage) []string {
	var list []map[string]json.RawMessage
	_ = json.Unmarshal(steps, &list)
	var out []string
	add := func(raw json.RawMessage) {
		var args struct {
			App string `json:"app"`
		}
		_ = json.Unmarshal(raw, &args)
		if a := strings.TrimSpace(args.App); a != "" && !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, a) }) {
			out = append(out, a)
		}
	}
	for _, s := range list {
		if _, launch := protectedapps.LaunchTarget(s); launch {
			continue
		}
		if raw, ok := s["args"]; ok {
			add(raw)
			continue
		}
		for k, raw := range s {
			if k != "tool" && k != "wait_for" && k != "expect" && k != "timeout_ms" {
				add(raw)
			}
		}
	}
	return out
}

// CallApps is what a computer tool call names: its apps by name (or wholeScreen), and whether that is all it may
// touch (false: a script naming its apps by expression or none, a step with no app of its own or the call's, a
// launch_app step naming no app). An app the call opens (launch_app, cua.launch) is one it touches.
func CallApps(name, app, script string, steps json.RawMessage, wholeScreen string) (apps []string, whole bool) {
	switch {
	case name == "computer_state":
		if app == "" {
			return []string{wholeScreen}, true
		}
		return []string{app}, true
	case script != "":
		return protectedapps.ScriptApps(script)
	}
	return protectedapps.StepsApps(app, steps)
}

// SameApp reports whether app (a name or bundle id as the model gave it) is the app named name running as pid.
func SameApp(app, name string, pid int, known []protectedapps.App) bool {
	if strings.EqualFold(app, name) {
		return true
	}
	a, ok := protectedapps.AppOf(known, pid)
	return ok && (strings.EqualFold(app, a.BundleID) || strings.EqualFold(app, a.Name))
}
