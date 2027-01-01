package computerpersona

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRapidPlanStepsTranslation uses an independent oracle built from the generated step specification: it checks
// every translated ControlBatch step, ID binding, timeout placement, target app and final static validity.
func TestRapidPlanStepsTranslation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 4).Draw(rt, "count")
		callApp := rapid.SampledFrom([]string{"", "Example App"}).Draw(rt, "callApp")
		var rawSteps []map[string]any
		var want []proto.ControlBatchStep
		for i := 0; i < count; i++ {
			stepNo := i + 1
			tool := rapid.SampledFrom([]string{"click", "double_click", "right_click", "type_text", "set_value",
				"press_key", "hotkey", "scroll", "focus"}).Draw(rt, "tool")
			timeout := rapid.SampledFrom([]int{0, 0, 25, 100}).Draw(rt, "timeout")
			args := map[string]any{}
			top := map[string]any{}
			if timeout > 0 {
				top["timeout_ms"] = timeout
			}
			var expected []proto.ControlBatchStep
			findAndAct := func(fields map[string]any, action proto.PersonaControlAction) {
				findID := fmt.Sprintf("s%d_find", stepNo)
				expected = append(expected, proto.ControlBatchStep{
					Kind: proto.ControlBatchKindFind, ID: proto.ControlBatchStepID(findID),
					Query: stringFieldOf(fields, "query"), Role: proto.ControlBatchElementRole(stringFieldOf(fields, "role")),
					Title: firstString(fields, "name", "title"), TimeoutMS: timeout,
				})
				action.Ref = "$" + findID
				expected = append(expected, proto.ControlBatchStep{
					Kind: proto.ControlBatchKindAct, ID: proto.ControlBatchStepID(fmt.Sprintf("s%d", stepNo)), Action: &action,
				})
			}
			direct := func(action proto.PersonaControlAction, ref string) {
				action.Ref = ref
				expected = append(expected, proto.ControlBatchStep{
					Kind: proto.ControlBatchKindAct, ID: proto.ControlBatchStepID(fmt.Sprintf("s%d", stepNo)),
					Action: &action, TimeoutMS: timeout,
				})
			}
			useLookup := func(fields map[string]any, action proto.PersonaControlAction, allowCoords bool) {
				kind := rapid.SampledFrom([]string{"ref", "lookup", "query"}).Draw(rt, "targetKind")
				if allowCoords && rapid.Bool().Draw(rt, "coords") {
					x, y := rapid.IntRange(1, 100).Draw(rt, "x"), rapid.IntRange(1, 100).Draw(rt, "y")
					args["x"], args["y"] = x, y
					action.X, action.Y = x, y
					direct(action, "")
					return
				}
				if kind == "ref" {
					ref := fmt.Sprintf("e:%d", rapid.IntRange(1, 99).Draw(rt, "ref"))
					args["ref"] = ref
					direct(action, ref)
					return
				}
				if kind == "query" {
					q := rapid.SampledFrom([]string{"search", "name"}).Draw(rt, "query")
					args["query"] = q
					fields["query"] = q
					findAndAct(fields, action)
					return
				}
				role := rapid.SampledFrom([]string{"AXButton", "AXTextField"}).Draw(rt, "role")
				name := rapid.SampledFrom([]string{"Save", "Open", "Go"}).Draw(rt, "name")
				args["role"], args["name"] = role, name
				fields["role"], fields["name"] = role, name
				findAndAct(fields, action)
			}
			switch tool {
			case "click", "double_click", "right_click":
				var mods []string
				if rapid.Bool().Draw(rt, "hasMods") {
					mods = []string{rapid.SampledFrom([]string{"cmd", "shift", "option", "ctrl"}).Draw(rt, "mod")}
					args["modifiers"] = mods
				}
				button := rapid.SampledFrom([]string{"", "left", "right", "middle"}).Draw(rt, "button")
				if button != "" {
					args["button"] = button
				}
				useLookup(map[string]any{}, proto.PersonaControlAction{Op: tool, Button: button, Modifiers: mods}, true)
			case "type_text":
				action := proto.PersonaControlAction{Op: "fill", FillMode: proto.ControlFillModeTypeText}
				text := rapid.SampledFrom([]string{"hello", " value ", "line"}).Draw(rt, "text")
				args["text"] = text
				action.Text = text
				useLookup(map[string]any{}, action, false)
			case "set_value":
				action := proto.PersonaControlAction{Op: "fill", FillMode: proto.ControlFillModeSetValue}
				value := rapid.SampledFrom([]string{"v1", "notes"}).Draw(rt, "value")
				args["value"] = value
				action.Text = value
				useLookup(map[string]any{}, action, false)
			case "press_key":
				key := rapid.SampledFrom([]string{"return", "escape", "tab"}).Draw(rt, "key")
				args["key"] = key
				var mods []string
				if rapid.Bool().Draw(rt, "pressMods") {
					mods = []string{rapid.SampledFrom([]string{"cmd", "shift"}).Draw(rt, "pressMod")}
					args["modifiers"] = mods
				}
				direct(proto.PersonaControlAction{Op: "press", Key: key, Modifiers: mods}, "")
			case "hotkey":
				parts := []string{}
				if rapid.Bool().Draw(rt, "hotMod1") {
					parts = append(parts, "cmd")
				}
				if rapid.Bool().Draw(rt, "hotMod2") && len(parts) == 0 || rapid.Bool().Draw(rt, "hotMod3") {
					parts = append(parts, "shift")
				}
				parts = append(parts, "t")
				args["keys"] = parts
				var mods []string
				if len(parts) > 1 {
					mods = parts[:len(parts)-1]
				}
				direct(proto.PersonaControlAction{Op: "press", Key: "t", Modifiers: mods}, "")
			case "scroll":
				direction := rapid.SampledFrom([]string{"up", "down", "left", "right"}).Draw(rt, "direction")
				amount := rapid.IntRange(1, 20).Draw(rt, "amount")
				args["direction"], args["amount"] = direction, amount
				direct(proto.PersonaControlAction{Op: "scroll", Direction: direction, Amount: amount}, "")
			case "focus":
				useLookup(map[string]any{}, proto.PersonaControlAction{Op: "focus"}, true)
			}
			if rapid.Bool().Draw(rt, "stepApp") && callApp != "" {
				args["app"] = callApp
			}
			if rapid.Bool().Draw(rt, "toolForm") {
				top["tool"], top["args"] = tool, args
			} else {
				top[tool] = args
			}
			rawSteps = append(rawSteps, top)
			want = append(want, expected...)
		}
		raw, _ := json.Marshal(rawSteps)
		plan, err := PlanSteps("Example Mac", callApp, 0, 0, raw)
		if err != nil {
			rt.Fatalf("PlanSteps failed: %v raw=%s", err, raw)
		}
		if plan.app != callApp || len(plan.batch.Steps) != len(want) || !reflect.DeepEqual(plan.batch.Steps, want) {
			rt.Fatalf("plan mismatch:\napp=%q want app=%q\ngot=%#v\nwant=%#v\nraw=%s", plan.app, callApp, plan.batch.Steps, want, raw)
		}
		probe := plan.batch
		probe.ApprovalRevision, probe.LeaseEpoch, probe.TreeRevision = 1, 1, 1
		if err := probe.Validate(); err != nil {
			rt.Fatalf("oracle-valid batch rejected: %v plan=%+v", err, plan.batch)
		}
	})
}

func stringFieldOf(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, _ := m[k].(string); s != "" {
			return s
		}
	}
	return ""
}

// TestRapidPlanStepsRefusalsAndBackendDispatch checks unsupported/protected step classification against an
// independent oracle and verifies explicit persona_native vs auto fallback across all capability combinations.
func TestRapidPlanStepsRefusalsAndBackendDispatch(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bad := rapid.SampledFrom([]struct {
			raw  string
			want string
		}{
			{`[{"run_script": {"script": "return 1"}}]`, "run_script"},
			{`[{"launch_app": {"name": "Notes"}}]`, "launch_app"},
			{`[{"click": {"x": 0, "y": 0}}]`, "positive x and y"},
			{`[{"click": {"element_token": "s1:2"}}]`, "element_token"},
		}).Draw(rt, "badStep")
		if _, err := PlanSteps("Example Mac", "Notes", 0, 0, json.RawMessage(bad.raw)); err == nil || !CanFallback(err) || !strings.Contains(err.Error(), bad.want) {
			rt.Fatalf("unsupported step %s -> %v", bad.raw, err)
		}
		app := rapid.SampledFrom([]string{"System Settings", "com.apple.systempreferences", "com.apple.SecurityAgent"}).Draw(rt, "protectedApp")
		raw := fmt.Sprintf(`[{"click": {"app": %q, "ref": "e:1"}}]`, app)
		if _, err := PlanSteps("Example Mac", "", 0, 0, json.RawMessage(raw)); err == nil || CanFallback(err) {
			rt.Fatalf("protected app %q -> %v", app, err)
		}
		if _, err := PlanSteps("Example Mac", app, 0, 0, json.RawMessage(`[{"click":{"ref":"e:1"}}]`)); err == nil || CanFallback(err) {
			rt.Fatalf("protected target app %q -> %v", app, err)
		}

		configured := rapid.SampledFrom([]string{"cua", "lcu", "auto", nodeproto.PersonaControlBackend}).Draw(rt, "configured")
		tool := rapid.SampledFrom([]string{"tree", "batch", "run_steps"}).Draw(rt, "tool")
		mask := rapid.IntRange(0, 7).Draw(rt, "caps")
		hasControl := mask&1 != 0
		hasArbiter := mask&2 != 0
		hasBatch := mask&4 != 0
		hasTree := rapid.Bool().Draw(rt, "hasTree")
		detected := rapid.SampledFrom([]string{"", "lcu", "cua"}).Draw(rt, "detected")
		capable := func(want string) bool {
			switch want {
			case nodeproto.PersonaControlV1:
				return hasControl
			case nodeproto.PersonaHIDArbiterV1:
				return hasArbiter
			case nodeproto.PersonaBatchV1:
				return hasBatch
			case nodeproto.PersonaControlTreeV1:
				return hasTree
			}
			return true
		}
		detectedFn := func() *proto.Computer {
			if detected == "" {
				return nil
			}
			return &proto.Computer{Backend: detected}
		}
		controlCapable := hasControl && hasArbiter
		switch tool {
		case "tree":
			controlCapable = controlCapable && hasTree
		case "batch":
			controlCapable = controlCapable && hasBatch
		}
		served := tool == "tree" || tool == "batch"
		wantBackend, wantClosed := "", false
		switch configured {
		case nodeproto.PersonaControlBackend:
			wantBackend = nodeproto.PersonaControlBackend
			wantClosed = !served || !controlCapable
		case "lcu":
			wantBackend = "lcu"
		case "auto":
			if served && controlCapable {
				wantBackend = nodeproto.PersonaControlBackend
			} else if detected == "lcu" {
				wantBackend = "lcu"
			} else {
				wantBackend = "auto"
			}
		default:
			wantBackend = "cua"
		}
		got := Resolve(configured, tool, capable, detectedFn)
		if got.Backend != wantBackend || got.FailClosed != wantClosed {
			rt.Fatalf("Resolve(%q,%q,mask=%d,tree=%v,detected=%q) = %+v, want backend=%q closed=%v",
				configured, tool, mask, hasTree, detected, got, wantBackend, wantClosed)
		}
		if configured == nodeproto.PersonaControlBackend && got.Backend != nodeproto.PersonaControlBackend {
			rt.Fatalf("explicit persona_native fell back: %+v", got)
		}
	})
}
