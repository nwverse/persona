package computerpersona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func testPlan(t *testing.T, args map[string]any) *WritePlan {
	t.Helper()
	raw, err := json.Marshal(args["steps"])
	if err != nil {
		t.Fatal(err)
	}
	app, _ := args["app"].(string)
	pid, _ := args["pid"].(int)
	win, _ := args["window_id"].(int)
	plan, err := PlanSteps("Example Mac", app, pid, win, raw)
	if err != nil {
		t.Fatalf("PlanSteps(%s): %v", raw, err)
	}
	return plan
}

func TestPlanStepsTranslatesSupportedSteps(t *testing.T) {
	plan := testPlan(t, map[string]any{"app": "Example App", "steps": []any{
		map[string]any{"click": map[string]any{"role": "AXButton", "name": "Save"}, "timeout_ms": 250},
		map[string]any{"double_click": map[string]any{"x": 10, "y": 20, "modifiers": []string{"cmd"}}},
		map[string]any{"type_text": map[string]any{"role": "textfield", "title": "Name", "text": " hello "}},
		map[string]any{"set_value": map[string]any{"ref": "e:7", "value": "value"}},
		map[string]any{"tool": "press_key", "args": map[string]any{"key": "Return", "modifiers": []string{"shift"}}, "timeout_ms": 100},
		map[string]any{"hotkey": map[string]any{"keys": []string{"cmd", "shift", "t"}}},
		map[string]any{"scroll": map[string]any{"direction": "down", "amount": 3}},
		map[string]any{"focus": map[string]any{"query": "search"}},
	}})
	if plan.app != "Example App" || len(plan.batch.Steps) != 11 {
		t.Fatalf("plan = %+v", plan)
	}
	batch := plan.batch
	if err := func() error {
		p := batch
		p.ApprovalRevision, p.LeaseEpoch, p.TreeRevision = 1, 1, 1
		return p.Validate()
	}(); err != nil {
		t.Fatalf("translated batch invalid: %v", err)
	}
	find0 := batch.Steps[0]
	if find0.Kind != proto.ControlBatchKindFind || find0.ID != "s1_find" || find0.Role != "AXButton" || find0.Title != "Save" || find0.TimeoutMS != 250 {
		t.Fatalf("step 0 find = %+v", find0)
	}
	act0 := batch.Steps[1]
	if act0.Kind != proto.ControlBatchKindAct || act0.ID != "s1" || act0.Action == nil || act0.Action.Op != "click" ||
		act0.Action.Ref != "$s1_find" || act0.TimeoutMS != 0 {
		t.Fatalf("step 0 act = %+v", act0)
	}
	act1 := batch.Steps[2]
	if act1.Action == nil || act1.Action.Op != "double_click" || act1.Action.X != 10 || act1.Action.Y != 20 ||
		len(act1.Action.Modifiers) != 1 || act1.Action.Modifiers[0] != "cmd" {
		t.Fatalf("double click = %+v", act1.Action)
	}
	fill2, fillAct2 := batch.Steps[3], batch.Steps[4]
	if fill2.Kind != proto.ControlBatchKindFind || fill2.Role != "textfield" || fill2.Title != "Name" ||
		fillAct2.Action == nil || fillAct2.Action.Op != "fill" || fillAct2.Action.FillMode != proto.ControlFillModeTypeText ||
		fillAct2.Action.Text != " hello " || fillAct2.Action.Ref != "$s3_find" {
		t.Fatalf("fill = %+v / %+v", fill2, fillAct2.Action)
	}
	set3 := batch.Steps[5]
	if set3.Action == nil || set3.Action.Op != "fill" || set3.Action.FillMode != proto.ControlFillModeSetValue ||
		set3.Action.Ref != "e:7" || set3.Action.Text != "value" {
		t.Fatalf("set_value = %+v", set3.Action)
	}
	press4 := batch.Steps[6]
	if press4.Action == nil || press4.Action.Op != "press" || press4.Action.Key != "return" ||
		len(press4.Action.Modifiers) != 1 || press4.Action.Modifiers[0] != "shift" || press4.TimeoutMS != 100 {
		t.Fatalf("press = %+v", press4)
	}
	hotkey5 := batch.Steps[7]
	if hotkey5.Action == nil || hotkey5.Action.Op != "press" || hotkey5.Action.Key != "t" ||
		len(hotkey5.Action.Modifiers) != 2 || hotkey5.Action.Modifiers[0] != "cmd" || hotkey5.Action.Modifiers[1] != "shift" {
		t.Fatalf("hotkey = %+v", hotkey5.Action)
	}
	scroll6 := batch.Steps[8]
	if scroll6.Action == nil || scroll6.Action.Op != "scroll" || scroll6.Action.Direction != "down" || scroll6.Action.Amount != 3 {
		t.Fatalf("scroll = %+v", scroll6.Action)
	}
	find7, focus7 := batch.Steps[9], batch.Steps[10]
	if find7.Kind != proto.ControlBatchKindFind || find7.Query != "search" || focus7.Action == nil || focus7.Action.Op != "focus" || focus7.Action.Ref != "$s8_find" {
		t.Fatalf("focus = %+v / %+v", find7, focus7.Action)
	}
}

func TestPlanStepsFailClosedUnsupportedInvalidAndProtected(t *testing.T) {
	cases := []struct {
		name       string
		app        string
		steps      string
		wantCode   string
		fallback   bool
		wantReason string
	}{
		{"run_script step", "", `[{"run_script": {"script": "return 1"}}]`, planCodeUnsupported, true, "run_script"},
		{"launch app", "", `[{"launch_app": {"name": "Notes"}}]`, planCodeUnsupported, true, "launch_app"},
		{"element token", "", `[{"click": {"element_token": "s1:2"}}]`, planCodeUnsupported, true, "element_token"},
		{"wait_for", "", `[{"click": {"ref": "e:1"}, "wait_for": {"ms": 10}}]`, planCodeUnsupported, true, "wait_for"},
		{"multi action", "", `[{"click": {"ref": "e:1"}, "press_key": {"key": "return"}}]`, planCodeUnsupported, true, "multiple actions"},
		{"unknown field", "", `[{"click": {"ref": "e:1", "scope": "desktop"}}]`, planCodeUnsupported, true, "scope"},
		{"secret field", "Notes", `[{"type_text": {"role": "textfield", "secret": "op://x/y/z"}}]`, planCodeUnsupported, true, "secret"},
		{"multiple apps", "", `[{"click": {"app": "Notes", "ref": "e:1"}}, {"click": {"app": "Mail", "ref": "e:2"}}]`, planCodeUnsupported, true, "one app"},
		{"too many translated", "", manyLookupSteps(17), planCodeInvalid, true, "exceeds ControlBatch maximum"},
		{"bad coordinates", "", `[{"click": {"x": 0, "y": 5}}]`, planCodeInvalid, true, "positive x and y"},
		{"bad timeout", "", `[{"click": {"ref": "e:1"}, "timeout_ms": 70000}]`, planCodeInvalid, true, "timeout_ms"},
		{"missing fill text", "", `[{"type_text": {"ref": "e:1"}}]`, planCodeInvalid, true, "non-empty text"},
		{"set_value null", "", `[{"set_value": {"ref": "e:1", "value": null}}]`, planCodeInvalid, true, "value must be a string"},
		{"set_value missing value", "", `[{"set_value": {"ref": "e:1"}}]`, planCodeInvalid, true, "set_value requires value"},
		{"protected call app", "System Settings", `[{"click": {"ref": "e:1"}}]`, planCodeProtected, false, "System Settings"},
		{"protected step app", "", `[{"click": {"app": "com.apple.systempreferences", "ref": "e:1"}}]`, planCodeProtected, false, "never operates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := PlanSteps("Example Mac", tc.app, 0, 0, json.RawMessage(tc.steps))
			if err == nil {
				t.Fatal("expected refusal")
			}
			var pe *PlanError
			if !errors.As(err, &pe) {
				t.Fatalf("error type = %T %v", err, err)
			}
			if pe.code != tc.wantCode || pe.fallback != tc.fallback || !strings.Contains(pe.reason, tc.wantReason) {
				t.Fatalf("PlanError = %+v, want code=%s fallback=%v reason containing %q", pe, tc.wantCode, tc.fallback, tc.wantReason)
			}
			if CanFallback(err) != tc.fallback {
				t.Fatalf("CanFallback = %v, want %v", CanFallback(err), tc.fallback)
			}
		})
	}
	if _, err := PlanSteps("Example Mac", "", -1, 0, json.RawMessage(`[{"click":{"ref":"e:1"}}]`)); err == nil || CanFallback(err) != true {
		t.Fatalf("negative pid = %v", err)
	}
	if _, err := PlanSteps("Example Mac", "", 0, 0, json.RawMessage(`[]`)); err == nil {
		t.Fatal("empty steps accepted")
	}
}

func manyLookupSteps(n int) string {
	var parts []string
	for i := 0; i < n; i++ {
		parts = append(parts, `{"click": {"role": "button", "name": "Go"}}`)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestRunWriteLeaseTreeBatchRelease(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[{"click": {"role": "button", "name": "Go"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	var batchSeen proto.ControlBatch
	var batchArgs map[string]any
	call := func(tool string, args map[string]any) (*proto.ComputerResult, error) {
		tools = append(tools, tool)
		switch tool {
		case "open_lease":
			if args["app"] != "Example App" || args["approval_revision"] != int64(1) {
				t.Fatalf("open_lease args = %+v", args)
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: "open_lease", LeaseEpoch: 7, ApprovalRevision: 4}), nil
		case "tree":
			if args["app"] != "Example App" {
				t.Fatalf("tree args = %+v", args)
			}
			rev := int64(11)
			if len(tools) > 3 { // the observe follow-up read after batch
				rev = 12
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: "tree", Tree: &proto.PersonaControlTree{Revision: rev}}), nil
		case "batch":
			batchSeen, _ = args["batch"].(proto.ControlBatch)
			batchArgs = args
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: "batch", Batch: &proto.ControlBatchReceipt{
				OK: true, LeaseEpoch: 7, ApprovalRevision: 4, TreeRevision: 11,
			}}), nil
		case "release":
			if args["lease_epoch"] != int64(7) {
				t.Fatalf("release args = %+v", args)
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: "release"}), nil
		default:
			t.Fatalf("unexpected tool %q", tool)
			return nil, nil
		}
	}
	res, err := RunWrite(call, plan, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("RunWrite: %v", err)
	}
	if Failure(res) != nil {
		t.Fatalf("success reported failure: %+v", res)
	}
	if strings.Join(tools, ",") != "open_lease,tree,batch,tree,release" {
		t.Fatalf("call order = %v", tools)
	}
	if batchSeen.ApprovalRevision != 4 || batchSeen.LeaseEpoch != 7 || batchSeen.TreeRevision != 11 || len(batchSeen.Steps) != 2 {
		t.Fatalf("bound batch = %+v", batchSeen)
	}
	if _, ok := batchArgs["observe"]; ok {
		t.Fatalf("observe must not be sent to batch: %+v", batchArgs)
	}
	out, err := decodeControl(res)
	if err != nil || out.Observation == nil || out.Observation.Revision != 12 {
		t.Fatalf("observe follow-up tree missing: %+v err=%v", out, err)
	}
}

func TestRunWriteReleaseUsesDetachedContextAfterCancel(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[{"press_key": {"key": "return"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var sawRelease bool
	var releaseErr error
	var releaseBudget time.Duration
	_, err = RunWriteWithContext(ctx, func(callCtx context.Context, tool string, args map[string]any) (*proto.ComputerResult, error) {
		switch tool {
		case "open_lease":
			if callCtx.Err() != nil {
				t.Fatalf("open_lease context canceled early: %v", callCtx.Err())
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 3, ApprovalRevision: 1}), nil
		case "tree":
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 4}}), nil
		case "batch":
			cancel()
			return nil, callCtx.Err()
		case "release":
			sawRelease = true
			releaseErr = callCtx.Err()
			if deadline, ok := callCtx.Deadline(); ok {
				releaseBudget = time.Until(deadline)
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
		default:
			t.Fatalf("unexpected tool %q", tool)
			return nil, nil
		}
	}, plan, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunWriteWithContext error = %v, want context.Canceled", err)
	}
	if !sawRelease {
		t.Fatal("release was not called after request cancellation")
	}
	if releaseErr != nil {
		t.Fatalf("release context was canceled: %v", releaseErr)
	}
	if releaseBudget <= 0 || releaseBudget > nativeReleaseTimeout {
		t.Fatalf("release deadline budget = %v, want (0, %v]", releaseBudget, nativeReleaseTimeout)
	}
}

func TestRunWriteRefusalsReleaseAndPreserveCodes(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[{"press_key": {"key": "return"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("open lease refusal", func(t *testing.T) {
		calls := []string{}
		res, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
			calls = append(calls, tool)
			return rawResult(t, proto.PersonaControlResult{OK: false, Op: tool, Code: "ambiguous_target", Reason: "two processes"}), nil
		}, plan, nil)
		if err != nil || strings.Join(calls, ",") != "open_lease" {
			t.Fatalf("calls=%v err=%v", calls, err)
		}
		f := Failure(res)
		if f == nil || !strings.Contains(f.Content[0].Text, "ambiguous_target") {
			t.Fatalf("failure = %+v", f)
		}
	})
	for _, tc := range []struct {
		name, code string
		atTool     string
	}{
		{"tree refusal", "protected_app", "tree"},
		{"batch refusal", "human_preempted", "batch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := []string{}
			res, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
				calls = append(calls, tool)
				switch tool {
				case "open_lease":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 2, ApprovalRevision: 1}), nil
				case "tree":
					if tc.atTool == "tree" {
						return rawResult(t, proto.PersonaControlResult{OK: false, Op: tool, Code: tc.code, Reason: "refused"}), nil
					}
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 5}}), nil
				case "batch":
					return rawResult(t, proto.PersonaControlResult{OK: false, Op: tool, Code: tc.code, Reason: "refused"}), nil
				default:
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
				}
			}, plan, nil)
			if err != nil {
				t.Fatalf("RunWrite: %v", err)
			}
			if calls[len(calls)-1] != "release" {
				t.Fatalf("lease not released after refusal: %v", calls)
			}
			f := Failure(res)
			if f == nil || !strings.Contains(f.Content[0].Text, tc.code) {
				t.Fatalf("stable code %s not preserved: %+v", tc.code, f)
			}
		})
	}
	t.Run("transport and malformed responses", func(t *testing.T) {
		if _, err := RunWrite(func(string, map[string]any) (*proto.ComputerResult, error) {
			return nil, errors.New("node offline")
		}, plan, nil); err == nil || !strings.Contains(err.Error(), "node offline") {
			t.Fatalf("transport error = %v", err)
		}
		if _, err := RunWrite(func(string, map[string]any) (*proto.ComputerResult, error) {
			return rawResult(t, proto.PersonaControlResult{OK: true, LeaseEpoch: 0}), nil
		}, plan, nil); err == nil || !strings.Contains(err.Error(), "lease epoch") {
			t.Fatalf("missing lease epoch = %v", err)
		}
		calls := []string{}
		if _, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
			calls = append(calls, tool)
			switch tool {
			case "open_lease":
				return rawResult(t, proto.PersonaControlResult{OK: true, LeaseEpoch: 2, ApprovalRevision: 1}), nil
			case "tree":
				return rawResult(t, proto.PersonaControlResult{OK: true, Op: "tree", Tree: &proto.PersonaControlTree{Revision: 0}}), nil
			default:
				return rawResult(t, proto.PersonaControlResult{OK: true}), nil
			}
		}, plan, nil); err == nil || !strings.Contains(err.Error(), "revision") {
			t.Fatalf("missing tree revision = %v", err)
		}
		if calls[len(calls)-1] != "release" {
			t.Fatalf("lease not released after malformed tree: %v", calls)
		}
	})
}

func rawResult(t *testing.T, v proto.PersonaControlResult) *proto.ComputerResult {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &proto.ComputerResult{Output: b}
}

func TestResolveBatchCapabilitiesAndRefusalTexts(t *testing.T) {
	all := func(string) bool { return true }
	none := func(string) bool { return false }
	detectedNone := func() *proto.Computer { return nil }
	for _, missing := range []string{nodeproto.PersonaControlV1, nodeproto.PersonaHIDArbiterV1, nodeproto.PersonaBatchV1, nodeproto.PersonaNativeWriteV2} {
		capable := func(want string) bool { return want != missing }
		d := Resolve(nodeproto.PersonaControlBackend, "batch", capable, detectedNone)
		if !d.FailClosed || d.Backend != nodeproto.PersonaControlBackend || d.Reason == "" {
			t.Fatalf("missing %s: %+v", missing, d)
		}
		if a := Resolve("auto", "batch", capable, detectedNone); a.FailClosed || a.Backend == nodeproto.PersonaControlBackend {
			t.Fatalf("auto with %s missing must fall back: %+v", missing, a)
		}
	}
	if d := Resolve(nodeproto.PersonaControlBackend, "run_steps", all, detectedNone); !d.FailClosed || d.Code != "persona_native_tool_unsupported" {
		t.Fatalf("run_steps explicit native = %+v", d)
	}
	if d := Resolve("auto", "run_steps", all, detectedNone); d.FailClosed || d.Backend == nodeproto.PersonaControlBackend {
		t.Fatalf("auto run_steps must stay legacy: %+v", d)
	}
	if d := Resolve(nodeproto.PersonaControlBackend, "batch", none, detectedNone); !d.FailClosed {
		t.Fatalf("explicit native without capabilities = %+v", d)
	}
	if !strings.Contains(RunScriptRefusal(), "persona_native") || !strings.Contains(SecretRefusal(), "Nothing was filled") {
		t.Fatal("refusal text missing actionable context")
	}
}

func cpWin(pid, id int, app, title string, w, h, z int, current bool) string {
	return fmt.Sprintf(`{"window_id": %d, "pid": %d, "app_name": %q, "title": %q, "bounds": {"x": 0, "y": 0, "width": %d, "height": %d},
		"layer": 0, "z_index": %d, "is_on_screen": %v, "on_current_space": %v}`, id, pid, app, title, w, h, z, current, current)
}

func cpWindowsJSON(ws ...string) string { return `{"windows": [` + strings.Join(ws, ", ") + `]}` }

func cpParseWindows(t *testing.T, raw string) []CuaWindow {
	t.Helper()
	ws, ok := CuaWindows(json.RawMessage(raw))
	if !ok {
		t.Fatalf("not a list: %s", raw)
	}
	return ws
}

// Two processes of one app (#7591): another copy with its own profile, whose small untitled window and a titled one
// are stacked over the user's own. Stacking does not choose between them; a titled window, the current Space and
// the app active now do; what is left goes back as candidates.
func TestPickWindowBetweenProcesses(t *testing.T) {
	const edge = "Example Browser"
	other := []string{cpWin(2, 21, edge, "", 500, 336, 131, true), cpWin(2, 22, edge, "Other profile", 1200, 916, 128, true)}
	mine := cpWin(1, 11, edge, "Home", 1920, 960, 34, true)
	none := func(int) bool { return false }

	pick := PickWindow(cpParseWindows(t, cpWindowsJSON(append(other, mine)...)), edge, none)
	if pick.Processes != 2 || len(pick.Candidates) != 2 || pick.PID != 0 {
		t.Fatalf("both have titled windows on this Space, neither app is active: the model chooses: %+v", pick)
	}
	if c := pick.Candidates; c[0].PID != 1 || c[0].WindowID != 11 || c[0].Title != "Home" || c[0].Width != 1920 ||
		c[1].PID != 2 || c[1].WindowID != 22 {
		t.Fatalf("each process's best window, its titled one: %+v", c)
	}
	if pick := PickWindow(cpParseWindows(t, cpWindowsJSON(append(other, mine)...)), edge, func(pid int) bool { return pid == 1 }); pick.PID != 1 || pick.WindowID != 11 {
		t.Fatalf("the app active now: %+v", pick)
	}
	// As first reported: the other copy had only its small untitled window.
	if pick := PickWindow(cpParseWindows(t, cpWindowsJSON(other[0], mine)), edge, none); pick.PID != 1 || pick.WindowID != 11 || pick.Processes != 2 {
		t.Fatalf("a titled window over an untitled one: %+v", pick)
	}
	elsewhere := cpWin(1, 11, edge, "Home", 1920, 960, 34, false)
	if pick := PickWindow(cpParseWindows(t, cpWindowsJSON(other[1], elsewhere)), edge, none); pick.PID != 2 {
		t.Fatalf("the current Space over another: %+v", pick)
	}
}

func TestPickWindowWithinOneProcess(t *testing.T) {
	ws := cpParseWindows(t, cpWindowsJSON(
		cpWin(7, 1, "Notes", "", 300, 200, 90, true),
		cpWin(7, 2, "Notes", "Shopping", 800, 600, 50, true),
		cpWin(7, 3, "Notes", "Older", 800, 600, 40, true),
		`{"window_id": 4, "pid": 7, "app_name": "Notes", "title": "Menu", "layer": 101, "z_index": 99, "is_on_screen": true, "on_current_space": true}`,
		cpWin(8, 5, "Notes Helper Pro", "Elsewhere", 800, 600, 95, true), // matches "Notes" only as part of its name
	))
	pick := PickWindow(ws, "notes", nil)
	if pick.Processes != 1 || pick.PID != 7 || pick.WindowID != 2 {
		t.Fatalf("its titled window in front, not a menu's layer, not another app containing the name: %+v", pick)
	}
	// Named by bundle id: list_windows gives that app's windows only, and no name equals the id.
	byBundle := cpParseWindows(t, cpWindowsJSON(cpWin(8, 5, "Notes Helper Pro", "Elsewhere", 800, 600, 95, true)))
	if pick := PickWindow(byBundle, "com.example.notes-helper", nil); pick.Processes != 1 || pick.PID != 8 || pick.WindowID != 5 {
		t.Fatalf("no window names the app whole: what list_windows gave: %+v", pick)
	}
	if pick := PickWindow(nil, "Notes", nil); pick.Processes != 0 || pick.WindowID != 0 {
		t.Fatalf("no window: %+v", pick)
	}
}

func TestPlanStepsFillModesAndEmptySetValue(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[
		{"type_text": {"ref": "e:1", "text": "hello"}},
		{"set_value": {"ref": "e:2", "value": ""}}
	]`))
	if err != nil {
		t.Fatalf("PlanSteps: %v", err)
	}
	if len(plan.batch.Steps) != 2 {
		t.Fatalf("steps = %+v", plan.batch.Steps)
	}
	text := plan.batch.Steps[0].Action
	if text == nil || text.Op != "fill" || text.FillMode != proto.ControlFillModeTypeText || text.Text != "hello" {
		t.Fatalf("type_text action = %+v", text)
	}
	set := plan.batch.Steps[1].Action
	if set == nil || set.Op != "fill" || set.FillMode != proto.ControlFillModeSetValue || set.Text != "" || set.Ref != "e:2" {
		t.Fatalf("set_value empty action = %+v", set)
	}
}

func TestRunWriteTranslatesWindowLocalCoordinates(t *testing.T) {
	cases := []struct {
		name   string
		window *proto.PersonaControlWindow
		steps  string
		wantX  []int
		wantY  []int
	}{
		{"non-zero origin scale 1", &proto.PersonaControlWindow{X: 100, Y: 200, Width: 800, Height: 600, Scale: 1},
			`[{"click":{"x":30,"y":40}},{"focus":{"x":10,"y":20}}]`, []int{130, 110}, []int{240, 220}},
		{"retina scale 2", &proto.PersonaControlWindow{X: 100, Y: 50, Width: 800, Height: 600, Scale: 2},
			`[{"click":{"x":10,"y":20}},{"double_click":{"x":30,"y":40}}]`, []int{105, 115}, []int{60, 70}},
		{"fractional scale 1.5", &proto.PersonaControlWindow{X: 20, Y: 30, Width: 800, Height: 600, Scale: 1.5},
			`[{"click":{"x":30,"y":15}}]`, []int{40}, []int{40}},
		{"negative display origin scale 2", &proto.PersonaControlWindow{X: -100, Y: -50, Width: 800, Height: 600, Scale: 2},
			`[{"click":{"x":20,"y":10}}]`, []int{-90}, []int{-45}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(tc.steps))
			if err != nil {
				t.Fatalf("PlanSteps: %v", err)
			}
			var got proto.ControlBatch
			var sawBatch bool
			_, err = RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
				switch tool {
				case "open_lease":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 3, ApprovalRevision: 1}), nil
				case "tree":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 7, Window: tc.window}}), nil
				case "batch":
					got, _ = args["batch"].(proto.ControlBatch)
					sawBatch = true
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Batch: &proto.ControlBatchReceipt{OK: true}}), nil
				default:
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
				}
			}, plan, nil)
			if err != nil {
				t.Fatalf("RunWrite: %v", err)
			}
			if !sawBatch || len(got.Steps) != len(tc.wantX) {
				t.Fatalf("batch steps = %+v", got.Steps)
			}
			for i := range got.Steps {
				a := got.Steps[i].Action
				if a == nil || a.X != tc.wantX[i] || a.Y != tc.wantY[i] {
					t.Fatalf("step %d action = %+v, want (%d,%d)", i, a, tc.wantX[i], tc.wantY[i])
				}
			}
		})
	}
}

func TestRunWriteRejectsPartialLocalCoordinatesBeforeBinding(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[{"click":{"x":10,"y":20}}]`))
	if err != nil {
		t.Fatalf("PlanSteps: %v", err)
	}
	// Simulate a malformed window-local action missing its y coordinate: pre-translation validation must reject it
	// instead of letting rebinding turn y=0 into a valid-looking global coordinate.
	plan.batch.Steps[0].Action.Y = 0
	var tools []string
	res, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
		tools = append(tools, tool)
		switch tool {
		case "open_lease":
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 3, ApprovalRevision: 1}), nil
		case "tree":
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{
				Revision: 7, Window: &proto.PersonaControlWindow{X: -100, Y: -100, Width: 800, Height: 600, Scale: 2}}}), nil
		default:
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
		}
	}, plan, nil)
	if err == nil || !strings.Contains(err.Error(), "requires ref or x and y") || res != nil {
		t.Fatalf("partial local coordinates result=%+v err=%v", res, err)
	}
	if strings.Join(tools, ",") != "open_lease,tree,release" {
		t.Fatalf("calls = %v, want no batch", tools)
	}
}

func TestRunWritePreservesZeroGlobalCoordinatesFromNegativeOrigin(t *testing.T) {
	cases := []struct {
		name     string
		window   *proto.PersonaControlWindow
		steps    string
		wantX    int
		wantY    int
		wantJSON []string
	}{
		{"negative origin maps x to exact zero", &proto.PersonaControlWindow{X: -100, Y: 50, Width: 800, Height: 600, Scale: 2},
			`[{"click":{"x":200,"y":40}}]`, 0, 70, []string{`"x":0`, `"y":70`}},
		{"negative origin maps y to exact zero", &proto.PersonaControlWindow{X: 50, Y: -100, Width: 800, Height: 600, Scale: 2},
			`[{"click":{"x":20,"y":200}}]`, 60, 0, []string{`"x":60`, `"y":0`}},
		{"negative origin maps both axes to exact zero", &proto.PersonaControlWindow{X: -100, Y: -100, Width: 800, Height: 600, Scale: 2},
			`[{"focus":{"x":200,"y":200}}]`, 0, 0, []string{`"x":0`, `"y":0`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(tc.steps))
			if err != nil {
				t.Fatalf("PlanSteps: %v", err)
			}
			var got proto.ControlBatch
			var sawBatch bool
			_, err = RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
				switch tool {
				case "open_lease":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 3, ApprovalRevision: 1}), nil
				case "tree":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 7, Window: tc.window}}), nil
				case "batch":
					got, _ = args["batch"].(proto.ControlBatch)
					sawBatch = true
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Batch: &proto.ControlBatchReceipt{OK: true}}), nil
				default:
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
				}
			}, plan, nil)
			if err != nil {
				t.Fatalf("RunWrite: %v", err)
			}
			if !sawBatch || len(got.Steps) != 1 || got.Steps[0].Action == nil {
				t.Fatalf("bound batch = %+v", got.Steps)
			}
			a := got.Steps[0].Action
			if a.X != tc.wantX || a.Y != tc.wantY || !a.HasCoordinates() {
				t.Fatalf("bound action = %+v, want (%d,%d) with preserved presence", a, tc.wantX, tc.wantY)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal bound batch: %v", err)
			}
			for _, want := range tc.wantJSON {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("bound batch JSON %s does not contain %s", raw, want)
				}
			}
			var wire proto.ControlBatch
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("unmarshal bound batch: %v", err)
			}
			if err := wire.Validate(); err != nil {
				t.Fatalf("node rejected wire batch: %v (%s)", err, raw)
			}
			wa := wire.Steps[0].Action
			if wa == nil || wa.X != tc.wantX || wa.Y != tc.wantY || !wa.HasCoordinates() {
				t.Fatalf("wire action = %+v, want (%d,%d) with preserved presence", wa, tc.wantX, tc.wantY)
			}
			reencoded, err := json.Marshal(wire)
			if err != nil {
				t.Fatalf("re-encode wire batch: %v", err)
			}
			for _, want := range tc.wantJSON {
				if !strings.Contains(string(reencoded), want) {
					t.Fatalf("re-encoded batch JSON %s does not contain %s", reencoded, want)
				}
			}
		})
	}
}

func TestRunWriteCoordinateFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		window *proto.PersonaControlWindow
		steps  string
	}{
		{"missing window metadata", nil, `[{"click":{"x":10,"y":20}}]`},
		{"zero scale", &proto.PersonaControlWindow{X: 0, Y: 0, Width: 800, Height: 600, Scale: 0}, `[{"click":{"x":10,"y":20}}]`},
		{"zero width", &proto.PersonaControlWindow{X: 0, Y: 0, Width: 0, Height: 600, Scale: 2}, `[{"click":{"x":10,"y":20}}]`},
		{"outside window image", &proto.PersonaControlWindow{X: 0, Y: 0, Width: 100, Height: 100, Scale: 2}, `[{"click":{"x":300,"y":20}}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(tc.steps))
			if err != nil {
				t.Fatalf("PlanSteps: %v", err)
			}
			var tools []string
			res, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
				tools = append(tools, tool)
				switch tool {
				case "open_lease":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 3, ApprovalRevision: 1}), nil
				case "tree":
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 7, Window: tc.window}}), nil
				default:
					return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
				}
			}, plan, nil)
			if err != nil {
				t.Fatalf("RunWrite: %v", err)
			}
			f := Failure(res)
			if f == nil || !strings.Contains(f.Content[0].Text, "coordinate_unmapped") {
				t.Fatalf("failure = %+v", f)
			}
			if strings.Join(tools, ",") != "open_lease,tree,release" {
				t.Fatalf("calls = %v, want no batch", tools)
			}
		})
	}
}

func TestRunWriteObserveValidationAndFollowUpFailure(t *testing.T) {
	plan, err := PlanSteps("Example Mac", "Example App", 0, 0, json.RawMessage(`[{"press_key":{"key":"return"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err = RunWrite(func(string, map[string]any) (*proto.ComputerResult, error) {
		calls++
		return nil, nil
	}, plan, json.RawMessage(`{"screenshot":true}`))
	if err == nil || !strings.Contains(err.Error(), "unsupported observe options: screenshot") || calls != 0 {
		t.Fatalf("unsupported observe = %v calls=%d", err, calls)
	}
	if _, err := RunWrite(func(string, map[string]any) (*proto.ComputerResult, error) { return nil, nil }, plan, json.RawMessage(`"x"`)); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Fatalf("non-object observe = %v", err)
	}
	treeCalls := 0
	res, err := RunWrite(func(tool string, args map[string]any) (*proto.ComputerResult, error) {
		switch tool {
		case "open_lease":
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, LeaseEpoch: 2, ApprovalRevision: 1}), nil
		case "tree":
			treeCalls++
			if treeCalls > 1 {
				return rawResult(t, proto.PersonaControlResult{OK: false, Op: tool, Code: "unavailable", Reason: "node busy"}), nil
			}
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Tree: &proto.PersonaControlTree{Revision: 5}}), nil
		case "batch":
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool, Batch: &proto.ControlBatchReceipt{OK: true}}), nil
		default:
			return rawResult(t, proto.PersonaControlResult{OK: true, Op: tool}), nil
		}
	}, plan, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("RunWrite: %v", err)
	}
	out, err := decodeControl(res)
	if err != nil || out.Observation != nil || !strings.Contains(out.ObservationFailure, "observe read refused (unavailable)") {
		t.Fatalf("observe failure = %+v err=%v", out, err)
	}
}

func TestNativeScreenCheckBlocksProtectedUI(t *testing.T) {
	raw := json.RawMessage(`{"app":"Example App","steps":[{"click":{"ref":"e:1"}}]}`)
	benign := []proto.PersonaControlScreenApp{{Name: "Example App", Bundle: "com.example.app", PID: 42, Running: true, Active: true}}
	res := rawResult(t, proto.PersonaControlResult{OK: true, Screen: &proto.PersonaControlScreen{Apps: benign, Windows: []proto.PersonaControlScreenWindow{}}})
	if v, apps := NativeScreenCheck("Example Mac", res, "run_steps", raw); v.Why != "" || len(apps) != 1 || apps[0].BundleID != "com.example.app" {
		t.Fatalf("benign screen refused = %+v apps=%+v", v, apps)
	}
	front := []proto.PersonaControlScreenApp{
		{Name: "Example App", Bundle: "com.example.app", PID: 42, Running: true},
		{Name: "System Settings", Bundle: "com.apple.systempreferences", PID: 7, Running: true, Active: true},
	}
	res2 := rawResult(t, proto.PersonaControlResult{OK: true, Screen: &proto.PersonaControlScreen{Apps: front, Windows: []proto.PersonaControlScreenWindow{}}})
	if v, _ := NativeScreenCheck("Example Mac", res2, "run_steps", raw); v.Why == "" || !strings.Contains(v.Why, "System Settings") {
		t.Fatalf("frontmost protected app not refused = %+v", v)
	}
	z := 1
	promptWindow := proto.PersonaControlScreenWindow{WindowID: 9, PID: 99, AppName: "UserNotificationCenter", OnScreen: true,
		Bounds: &proto.PersonaControlScreenRect{X: 0, Y: 0, Width: 300, Height: 200}, Layer: 0, ZIndex: &z}
	res3 := rawResult(t, proto.PersonaControlResult{OK: true, Screen: &proto.PersonaControlScreen{Apps: benign, Windows: []proto.PersonaControlScreenWindow{promptWindow}}})
	if v, _ := NativeScreenCheck("Example Mac", res3, "run_steps", raw); v.Rule != "prompt" {
		t.Fatalf("prompt window not refused = %+v", v)
	}
	res4 := rawResult(t, proto.PersonaControlResult{OK: true})
	if v, _ := NativeScreenCheck("Example Mac", res4, "run_steps", raw); v.Rule != "unchecked" || v.Why == "" {
		t.Fatalf("missing screen not unchecked = %+v", v)
	}
}
