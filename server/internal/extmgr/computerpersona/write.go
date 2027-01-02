package computerpersona

// write.go translates the assistant's structured computer_run steps (the run_steps DSL shape) into a bounded
// persona_native ControlBatch and drives the lease/tree/batch/release sequence on the node's existing control
// operations. It fails closed with an actionable PlanError for unsupported step types, secret references, multiple
// targets and protected apps; auto may fall back to the legacy backend for unsupported/invalid steps but never for
// a protected-app refusal or an explicitly pinned persona_native.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	planCodeProtected    = "protected_app"
	planCodeUnsupported  = "unsupported_step"
	planCodeInvalid      = "invalid_steps"
	planCodeCoordinate   = "coordinate_unmapped"
	nativeApprovalRev    = int64(1)
	nativeReleaseTimeout = 5 * time.Second
)

// PlanError is a deterministic refusal from step validation or translation.
type PlanError struct {
	code     string
	reason   string
	fallback bool
}

func (e *PlanError) Error() string { return e.reason }

func planErr(code string, fallback bool, format string, args ...any) *PlanError {
	return &PlanError{code: code, reason: fmt.Sprintf(format, args...), fallback: fallback}
}

func planErrText(code string, fallback bool, reason string) *PlanError {
	return &PlanError{code: code, reason: reason, fallback: fallback}
}

// CanFallback reports whether auto may fall back to the legacy run_steps backend for err. Protected-app refusals
// and explicitly pinned persona_native never fall back.
func CanFallback(err error) bool {
	var pe *PlanError
	return errors.As(err, &pe) && pe.fallback
}

// RunScriptRefusal is the actionable refusal for a script on an explicitly selected persona_native backend.
func RunScriptRefusal() string {
	return "persona_native is selected and serves the semantic tree and typed batch DSL, not run_script; give structured steps or switch Control Backend to cua or auto"
}

// SecretRefusal is the actionable refusal for secret-reference fills on an explicitly selected persona_native backend.
func SecretRefusal() string {
	return "Nothing was filled: persona_native does not support secret-reference fills; switch Control Backend to cua or auto"
}

// WritePlan is the translated computer_run write target and its unbound ControlBatch steps.
type WritePlan struct {
	app      string
	pid      int
	windowID int
	batch    proto.ControlBatch
}

// App is the app named by the computer_run call, or resolved from its target.
func (p *WritePlan) App() string { return p.app }

// PID is the pid named by the computer_run call, when any.
func (p *WritePlan) PID() int { return p.pid }

// WindowID is the window_id named by the computer_run call, when any.
func (p *WritePlan) WindowID() int { return p.windowID }

type rawObject map[string]json.RawMessage

type stepBuilder struct {
	machine string
	app     string
	pid     int
	window  int
	steps   []proto.ControlBatchStep
}

var nativeStepTargetFields = map[string]bool{"app": true, "bundle_id": true, "pid": true, "window_id": true}

// PlanSteps validates and translates computer_run's steps into ControlBatch steps for persona_native.
func PlanSteps(machine, app string, pid, windowID int, steps json.RawMessage) (*WritePlan, error) {
	if pid < 0 || windowID < 0 {
		return nil, planErr(planCodeInvalid, true, "pid and window_id must be non-negative")
	}
	var list []json.RawMessage
	if err := json.Unmarshal(steps, &list); err != nil || len(list) == 0 {
		return nil, planErr(planCodeInvalid, true, "steps must be a non-empty JSON array")
	}
	if len(list) > proto.ControlBatchMaxSteps {
		return nil, planErr(planCodeInvalid, true, "steps count %d exceeds ControlBatch maximum %d", len(list), proto.ControlBatchMaxSteps)
	}
	b := &stepBuilder{machine: machine, app: strings.TrimSpace(app), pid: pid, window: windowID}
	for i, raw := range list {
		if err := b.addStep(i+1, raw); err != nil {
			return nil, err
		}
	}
	if b.app != "" && isProtectedApp(b.app) {
		return nil, planErrText(planCodeProtected, false, protectedapps.Refusal(machine, "it would operate "+b.app))
	}
	if len(b.steps) > proto.ControlBatchMaxSteps {
		return nil, planErr(planCodeInvalid, true, "translated steps count %d exceeds ControlBatch maximum %d", len(b.steps), proto.ControlBatchMaxSteps)
	}
	batch := proto.ControlBatch{TotalTimeoutMS: proto.ControlBatchMaxTotalTimeoutMS, Steps: b.steps}
	// Validate the structural DSL now with placeholder positive bindings; the real bindings are filled from the
	// node's open_lease and tree responses immediately before execution.
	probe := batch
	probe.ApprovalRevision, probe.LeaseEpoch, probe.TreeRevision = 1, 1, 1
	if err := probe.Validate(); err != nil {
		return nil, planErr(planCodeInvalid, true, "translated ControlBatch is invalid: %v", err)
	}
	return &WritePlan{app: b.app, pid: b.pid, windowID: b.window, batch: batch}, nil
}

func isProtectedApp(app string) bool {
	return protectedapps.Is(app, app) || protectedapps.IsProtectedOrVaultApp(app, app)
}

func (b *stepBuilder) addStep(stepNo int, raw json.RawMessage) error {
	var fields rawObject
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return planErr(planCodeInvalid, true, "step %d must be a JSON object", stepNo)
	}
	tool, args, timeout, err := parseStepShape(stepNo, fields)
	if err != nil {
		return err
	}
	if err := b.applyTarget(stepNo, args); err != nil {
		return err
	}
	switch tool {
	case "click", "double_click", "right_click":
		return b.addClick(stepNo, tool, args, timeout)
	case "type_text", "set_value":
		return b.addFill(stepNo, tool, args, timeout)
	case "press_key", "hotkey":
		return b.addPress(stepNo, tool, args, timeout)
	case "scroll":
		return b.addScroll(stepNo, args, timeout)
	case "focus":
		return b.addFocus(stepNo, args, timeout)
	default:
		return planErr(planCodeUnsupported, true,
			"step %d: step %q is not supported by persona_native ControlBatch; supported steps are click, double_click, right_click, type_text, set_value, press_key, hotkey, scroll and focus", stepNo, tool)
	}
}

func parseStepShape(stepNo int, fields rawObject) (string, rawObject, int, error) {
	timeout := 0
	if n, ok, err := optInt(fields, "timeout_ms"); err != nil {
		return "", nil, 0, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	} else if ok {
		if n < 0 || n > proto.ControlBatchMaxStepTimeoutMS {
			return "", nil, 0, planErr(planCodeInvalid, true, "step %d: timeout_ms must be 0..%d", stepNo, proto.ControlBatchMaxStepTimeoutMS)
		}
		timeout = n
	}
	for _, k := range []string{"wait_for", "expect"} {
		if raw, ok := fields[k]; ok && !isJSONNull(raw) {
			return "", nil, 0, planErr(planCodeUnsupported, true, "step %d: %s is not supported by persona_native ControlBatch", stepNo, k)
		}
	}
	var tool string
	if raw, ok := fields["tool"]; ok {
		if err := json.Unmarshal(raw, &tool); err != nil || strings.TrimSpace(tool) == "" {
			return "", nil, 0, planErr(planCodeInvalid, true, "step %d: tool must be a non-empty string", stepNo)
		}
		tool = strings.TrimSpace(tool)
		for k := range fields {
			switch k {
			case "tool", "args", "timeout_ms", "wait_for", "expect":
			default:
				return "", nil, 0, planErr(planCodeUnsupported, true, "step %d: multiple actions in one step are not supported by persona_native ControlBatch", stepNo)
			}
		}
		args, err := decodeArgs(fields["args"])
		if err != nil {
			return "", nil, 0, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
		}
		return tool, args, timeout, nil
	}
	var keys []string
	for k := range fields {
		switch k {
		case "args", "timeout_ms", "wait_for", "expect":
		default:
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", nil, 0, planErr(planCodeInvalid, true, "step %d: action name is missing", stepNo)
	}
	if len(keys) > 1 {
		return "", nil, 0, planErr(planCodeUnsupported, true, "step %d: multiple actions in one step are not supported by persona_native ControlBatch", stepNo)
	}
	if _, hasArgs := fields["args"]; hasArgs {
		return "", nil, 0, planErr(planCodeInvalid, true, "step %d: args requires tool", stepNo)
	}
	tool = strings.TrimSpace(keys[0])
	if tool == "" {
		return "", nil, 0, planErr(planCodeInvalid, true, "step %d: action name is empty", stepNo)
	}
	args, err := decodeArgs(fields[keys[0]])
	if err != nil {
		return "", nil, 0, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	return tool, args, timeout, nil
}

func decodeArgs(raw json.RawMessage) (rawObject, error) {
	if len(raw) == 0 || isJSONNull(raw) {
		return rawObject{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, errors.New("action arguments must be a JSON object")
	}
	return rawObject(m), nil
}

func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func (b *stepBuilder) applyTarget(stepNo int, args rawObject) error {
	app, err := optString(args, "app", true)
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	bundle, err := optString(args, "bundle_id", true)
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if app != "" && bundle != "" && !strings.EqualFold(app, bundle) {
		return planErr(planCodeInvalid, true, "step %d: app and bundle_id name different targets", stepNo)
	}
	if app == "" {
		app = bundle
	}
	if app != "" {
		if isProtectedApp(app) {
			return planErrText(planCodeProtected, false, protectedapps.Refusal(b.machine, "it would operate "+app))
		}
		if b.app != "" && !strings.EqualFold(b.app, app) {
			return planErr(planCodeUnsupported, true, "step %d targets app %q but the call targets %q; persona_native ControlBatch acts on one app per call", stepNo, app, b.app)
		}
		if b.app == "" {
			b.app = app
		}
	}
	pid, ok, err := optInt(args, "pid")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if ok && pid < 0 {
		return planErr(planCodeInvalid, true, "step %d: pid must be non-negative", stepNo)
	}
	if ok && pid != 0 {
		if b.pid != 0 && b.pid != pid {
			return planErr(planCodeUnsupported, true, "step %d targets pid %d but the call targets pid %d", stepNo, pid, b.pid)
		}
		b.pid = pid
	}
	window, ok, err := optInt(args, "window_id")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if ok && window < 0 {
		return planErr(planCodeInvalid, true, "step %d: window_id must be non-negative", stepNo)
	}
	if ok && window != 0 {
		if b.window != 0 && b.window != window {
			return planErr(planCodeUnsupported, true, "step %d targets window_id %d but the call targets window_id %d", stepNo, window, b.window)
		}
		b.window = window
	}
	return nil
}

func (b *stepBuilder) addClick(stepNo int, tool string, args rawObject, timeout int) error {
	allowed := map[string]bool{"role": true, "name": true, "title": true, "query": true, "ref": true,
		"element_token": true, "x": true, "y": true, "button": true, "modifiers": true}
	if err := checkAllowed(stepNo, tool, args, allowed); err != nil {
		return err
	}
	if _, ok := args["element_token"]; ok {
		return planErr(planCodeUnsupported, true, "step %d: element_token is a Cua Driver token; persona_native uses ControlBatch find steps (role, name, title, query or ref)", stepNo)
	}
	lk, hasLookup, err := parseLookup(stepNo, args)
	if err != nil {
		return err
	}
	x, hasX, err := optInt(args, "x")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	y, hasY, err := optInt(args, "y")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if hasX != hasY || hasX && (x <= 0 || y <= 0) {
		return planErr(planCodeInvalid, true, "step %d: %s needs positive x and y coordinates", stepNo, tool)
	}
	if lk.ref != "" && hasX {
		return planErr(planCodeInvalid, true, "step %d: ref cannot be combined with x and y", stepNo)
	}
	if hasLookup && hasX {
		return planErr(planCodeInvalid, true, "step %d: element lookup cannot be combined with x and y", stepNo)
	}
	if lk.ref == "" && !hasLookup && !hasX {
		return planErr(planCodeInvalid, true, "step %d: %s requires ref, role/name/title/query or x and y", stepNo, tool)
	}
	button, err := optString(args, "button", true)
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if button != "" && button != "left" && button != "right" && button != "middle" {
		return planErr(planCodeInvalid, true, "step %d: unsupported button %q", stepNo, button)
	}
	mods, err := optModifiers(stepNo, args)
	if err != nil {
		return err
	}
	action := proto.PersonaControlAction{Op: tool, X: x, Y: y, Button: button, Modifiers: mods}
	return b.emitAction(stepNo, action, lk.ref, lk, hasLookup, timeout)
}

func (b *stepBuilder) addFill(stepNo int, tool string, args rawObject, timeout int) error {
	allowed := map[string]bool{"role": true, "name": true, "title": true, "query": true, "ref": true,
		"element_token": true, "text": true, "value": true}
	if err := checkAllowed(stepNo, tool, args, allowed); err != nil {
		return err
	}
	if _, ok := args["secret"]; ok {
		return planErr(planCodeUnsupported, true, "step %d: secret references are not supported by persona_native ControlBatch; switch Control Backend to cua or auto for secret fills", stepNo)
	}
	if _, ok := args["element_token"]; ok {
		return planErr(planCodeUnsupported, true, "step %d: element_token is a Cua Driver token; persona_native uses ControlBatch find steps (role, name, title, query or ref)", stepNo)
	}
	lk, hasLookup, err := parseLookup(stepNo, args)
	if err != nil {
		return err
	}
	if lk.ref == "" && !hasLookup {
		return planErr(planCodeInvalid, true, "step %d: %s requires an element ref or role/name/title/query target", stepNo, tool)
	}
	var text string
	if tool == "type_text" {
		text, err = optString(args, "text", false)
		if err != nil {
			return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
		}
		if text == "" {
			return planErr(planCodeInvalid, true, "step %d: type_text requires non-empty text", stepNo)
		}
	} else {
		raw, ok := args["value"]
		if !ok {
			return planErr(planCodeInvalid, true, "step %d: set_value requires value", stepNo)
		}
		if isJSONNull(raw) {
			return planErr(planCodeInvalid, true, "step %d: value must be a string", stepNo)
		}
		text, err = optString(args, "value", false)
		if err != nil {
			return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
		}
	}
	mode := proto.ControlFillModeTypeText
	if tool == "set_value" {
		mode = proto.ControlFillModeSetValue
	}
	action := proto.PersonaControlAction{Op: "fill", Text: text, FillMode: mode}
	return b.emitAction(stepNo, action, lk.ref, lk, hasLookup, timeout)
}

func (b *stepBuilder) addPress(stepNo int, tool string, args rawObject, timeout int) error {
	allowed := map[string]bool{"key": true, "keys": true, "modifiers": true}
	if err := checkAllowed(stepNo, tool, args, allowed); err != nil {
		return err
	}
	var key string
	var mods []string
	var err error
	if tool == "press_key" {
		if _, ok := args["keys"]; ok {
			return planErr(planCodeUnsupported, true, "step %d: press_key uses key, not keys; use hotkey for chords", stepNo)
		}
		key, mods, err = parseChordField(stepNo, args, "key")
	} else {
		if _, ok := args["key"]; ok {
			return planErr(planCodeInvalid, true, "step %d: hotkey uses keys, not key", stepNo)
		}
		keys, lerr := keyList(stepNo, args, "keys")
		if lerr != nil {
			return lerr
		}
		key, mods, err = splitChord(stepNo, keys)
	}
	if err != nil {
		return err
	}
	extra, err := optModifiers(stepNo, args)
	if err != nil {
		return err
	}
	mods = mergeModifiers(mods, extra)
	if key == "" {
		return planErr(planCodeInvalid, true, "step %d: %s requires a key", stepNo, tool)
	}
	action := proto.PersonaControlAction{Op: "press", Key: key, Modifiers: mods}
	return b.emitAction(stepNo, action, "", lookupSpec{}, false, timeout)
}

func (b *stepBuilder) addScroll(stepNo int, args rawObject, timeout int) error {
	allowed := map[string]bool{"direction": true, "amount": true, "modifiers": true}
	if err := checkAllowed(stepNo, "scroll", args, allowed); err != nil {
		return err
	}
	direction, err := optString(args, "direction", true)
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	switch direction {
	case "up", "down", "left", "right":
	default:
		return planErr(planCodeInvalid, true, "step %d: scroll requires direction up, down, left or right", stepNo)
	}
	amount := 1
	if n, ok, ierr := optInt(args, "amount"); ierr != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, ierr)
	} else if ok {
		amount = n
	}
	if amount <= 0 || amount > 1000 {
		return planErr(planCodeInvalid, true, "step %d: scroll amount must be 1..1000", stepNo)
	}
	mods, err := optModifiers(stepNo, args)
	if err != nil {
		return err
	}
	action := proto.PersonaControlAction{Op: "scroll", Direction: direction, Amount: amount, Modifiers: mods}
	return b.emitAction(stepNo, action, "", lookupSpec{}, false, timeout)
}

func (b *stepBuilder) addFocus(stepNo int, args rawObject, timeout int) error {
	allowed := map[string]bool{"role": true, "name": true, "title": true, "query": true, "ref": true,
		"element_token": true, "x": true, "y": true, "modifiers": true}
	if err := checkAllowed(stepNo, "focus", args, allowed); err != nil {
		return err
	}
	if _, ok := args["element_token"]; ok {
		return planErr(planCodeUnsupported, true, "step %d: element_token is a Cua Driver token; persona_native uses ControlBatch find steps (role, name, title, query or ref)", stepNo)
	}
	lk, hasLookup, err := parseLookup(stepNo, args)
	if err != nil {
		return err
	}
	x, hasX, err := optInt(args, "x")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	y, hasY, err := optInt(args, "y")
	if err != nil {
		return planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if hasX != hasY || hasX && (x <= 0 || y <= 0) {
		return planErr(planCodeInvalid, true, "step %d: focus needs positive x and y coordinates", stepNo)
	}
	if lk.ref != "" && hasX {
		return planErr(planCodeInvalid, true, "step %d: ref cannot be combined with x and y", stepNo)
	}
	if hasLookup && hasX {
		return planErr(planCodeInvalid, true, "step %d: element lookup cannot be combined with x and y", stepNo)
	}
	if lk.ref == "" && !hasLookup && !hasX {
		return planErr(planCodeInvalid, true, "step %d: focus requires ref, role/name/title/query or x and y", stepNo)
	}
	mods, err := optModifiers(stepNo, args)
	if err != nil {
		return err
	}
	action := proto.PersonaControlAction{Op: "focus", X: x, Y: y, Modifiers: mods}
	return b.emitAction(stepNo, action, lk.ref, lk, hasLookup, timeout)
}

type lookupSpec struct {
	ref   string
	query string
	title string
	role  proto.ControlBatchElementRole
}

func parseLookup(stepNo int, args rawObject) (lookupSpec, bool, error) {
	ref, err := optString(args, "ref", true)
	if err != nil {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	role, err := optString(args, "role", true)
	if err != nil {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	query, err := optString(args, "query", true)
	if err != nil {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	title, err := optString(args, "title", true)
	if err != nil {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	name, err := optString(args, "name", true)
	if err != nil {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: %v", stepNo, err)
	}
	if title != "" && name != "" && !strings.EqualFold(title, name) {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: title and name disagree", stepNo)
	}
	if title == "" {
		title = name
	}
	hasLookup := role != "" || query != "" || title != ""
	if ref != "" && hasLookup {
		return lookupSpec{}, false, planErr(planCodeInvalid, true, "step %d: ref cannot be combined with role, name, title or query", stepNo)
	}
	return lookupSpec{ref: ref, query: query, title: title, role: proto.ControlBatchElementRole(role)}, hasLookup, nil
}

func (b *stepBuilder) emitAction(stepNo int, action proto.PersonaControlAction, directRef string, lk lookupSpec, hasLookup bool, timeout int) error {
	if hasLookup {
		findID := fmt.Sprintf("s%d_find", stepNo)
		find := proto.ControlBatchStep{
			Kind: proto.ControlBatchKindFind, ID: proto.ControlBatchStepID(findID),
			Query: lk.query, Role: lk.role, Title: lk.title, TimeoutMS: timeout,
		}
		b.steps = append(b.steps, find)
		action.Ref = "$" + findID
		b.steps = append(b.steps, proto.ControlBatchStep{
			Kind: proto.ControlBatchKindAct, ID: proto.ControlBatchStepID(fmt.Sprintf("s%d", stepNo)),
			Action: &action,
		})
		return nil
	}
	action.Ref = directRef
	b.steps = append(b.steps, proto.ControlBatchStep{
		Kind: proto.ControlBatchKindAct, ID: proto.ControlBatchStepID(fmt.Sprintf("s%d", stepNo)),
		Action: &action, TimeoutMS: timeout,
	})
	return nil
}

func checkAllowed(stepNo int, tool string, args rawObject, allowed map[string]bool) error {
	for k := range args {
		if nativeStepTargetFields[k] || allowed[k] {
			continue
		}
		if k == "secret" {
			return planErr(planCodeUnsupported, true, "step %d: secret references are not supported by persona_native ControlBatch; switch Control Backend to cua or auto for secret fills", stepNo)
		}
		return planErr(planCodeUnsupported, true, "step %d: field %q is not supported by persona_native ControlBatch for %s", stepNo, k, tool)
	}
	return nil
}

func parseChordField(stepNo int, args rawObject, key string) (string, []string, error) {
	raw, ok := args[key]
	if !ok || isJSONNull(raw) {
		return "", nil, planErr(planCodeInvalid, true, "step %d: %s requires %s", stepNo, "press_key", key)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", nil, planErr(planCodeInvalid, true, "step %d: %s must be a string", stepNo, key)
	}
	parts := splitPlus(s)
	return splitChord(stepNo, parts)
}

func keyList(stepNo int, args rawObject, key string) ([]string, error) {
	raw, ok := args[key]
	if !ok || isJSONNull(raw) {
		return nil, planErr(planCodeInvalid, true, "step %d: hotkey requires keys", stepNo)
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		if len(list) == 0 {
			return nil, planErr(planCodeInvalid, true, "step %d: hotkey requires keys", stepNo)
		}
		return list, nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, planErr(planCodeInvalid, true, "step %d: keys must be a string or array of strings", stepNo)
	}
	parts := splitPlus(single)
	if len(parts) == 0 {
		return nil, planErr(planCodeInvalid, true, "step %d: hotkey requires keys", stepNo)
	}
	return parts, nil
}

func splitPlus(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "+") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitChord(stepNo int, parts []string) (string, []string, error) {
	var key string
	var mods []string
	for _, raw := range parts {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		if m, ok := normalizeModifier(p); ok {
			mods = appendUnique(mods, m)
			continue
		}
		if key != "" {
			return "", nil, planErr(planCodeInvalid, true, "step %d: hotkey has more than one non-modifier key", stepNo)
		}
		key = p
	}
	if key == "" {
		return "", nil, planErr(planCodeInvalid, true, "step %d: hotkey requires a non-modifier key", stepNo)
	}
	return key, mods, nil
}

func optModifiers(stepNo int, args rawObject) ([]string, error) {
	raw, ok := args["modifiers"]
	if !ok || isJSONNull(raw) {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		var single string
		if err2 := json.Unmarshal(raw, &single); err2 != nil {
			return nil, planErr(planCodeInvalid, true, "step %d: modifiers must be a string or array of strings", stepNo)
		}
		list = []string{single}
	}
	var out []string
	for _, item := range list {
		m, ok := normalizeModifier(item)
		if !ok {
			return nil, planErr(planCodeInvalid, true, "step %d: unsupported modifier %q", stepNo, item)
		}
		out = appendUnique(out, m)
	}
	return out, nil
}

func normalizeModifier(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "cmd", "command", "meta", "super":
		return "cmd", true
	case "option", "alt":
		return "option", true
	case "shift":
		return "shift", true
	case "ctrl", "control":
		return "ctrl", true
	default:
		return "", false
	}
}

func mergeModifiers(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return append([]string(nil), b...)
	}
	out := append([]string{}, a...)
	for _, m := range b {
		out = appendUnique(out, m)
	}
	return out
}

func appendUnique(list []string, v string) []string {
	if v == "" {
		return list
	}
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func optString(m rawObject, key string, trim bool) (string, error) {
	raw, ok := m[key]
	if !ok || isJSONNull(raw) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if trim {
		s = strings.TrimSpace(s)
	}
	return s, nil
}

func optInt(m rawObject, key string) (int, bool, error) {
	raw, ok := m[key]
	if !ok || isJSONNull(raw) {
		return 0, false, nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, true, fmt.Errorf("%s must be an integer", key)
	}
	return int(n), true, nil
}

// ValidateObserve checks computer_run's observe options for the native write path. The native kernel supports only
// the empty object {} (a follow-up semantic tree read after the batch); any other option is rejected before a lease
// opens so observe is never silently dropped.
func ValidateObserve(raw json.RawMessage) error {
	if !hasObserve(raw) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return errors.New("persona_native observe must be a JSON object ({} for a follow-up semantic tree read)")
	}
	if len(fields) == 0 {
		return nil
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Errorf("persona_native observe supports only {} (a follow-up semantic tree read); unsupported observe options: %s", strings.Join(keys, ", "))
}

func hasObserve(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

// NativeScreenCheck decodes a native screen snapshot and decides one native write against protectedapps.NativeCheck.
// A missing or unreadable snapshot fails closed with the unchecked refusal text.
func NativeScreenCheck(where string, res *proto.ComputerResult, tool string, args json.RawMessage) (protectedapps.Verdict, []protectedapps.App) {
	unchecked := func(cause string) (protectedapps.Verdict, []protectedapps.App) {
		return protectedapps.Verdict{Why: protectedapps.UncheckedBecause(cause), Rule: "unchecked"}, nil
	}
	out, err := decodeControl(res)
	if err != nil {
		return unchecked(err.Error())
	}
	if !out.OK {
		code := out.Code
		if code == "" {
			code = "refused"
		}
		reason := "persona_native screen read refused (" + code + ")"
		if out.Reason != "" {
			reason += ": " + out.Reason
		}
		return unchecked(reason)
	}
	if out.Screen == nil {
		return unchecked("persona_native screen read returned no screen snapshot")
	}
	var snap struct {
		Apps    []protectedapps.App    `json:"apps"`
		Windows []protectedapps.Window `json:"windows"`
	}
	raw, err := json.Marshal(out.Screen)
	if err != nil {
		return unchecked(err.Error())
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return unchecked(err.Error())
	}
	v := protectedapps.NativeCheck(where, snap.Apps, snap.Windows, tool, args)
	return v, snap.Apps
}

func refusalResult(op, code, reason string) *proto.ComputerResult {
	b, _ := json.Marshal(proto.PersonaControlResult{OK: false, Op: op, Code: code, Reason: reason})
	return &proto.ComputerResult{Output: b}
}

func cloneBatch(in proto.ControlBatch) proto.ControlBatch {
	out := in
	out.Steps = make([]proto.ControlBatchStep, len(in.Steps))
	for i := range in.Steps {
		out.Steps[i] = in.Steps[i]
		if in.Steps[i].Action != nil {
			act := *in.Steps[i].Action
			if act.Modifiers != nil {
				act.Modifiers = append([]string(nil), act.Modifiers...)
			}
			out.Steps[i].Action = &act
		}
	}
	return out
}

func actionHasCoordinates(a *proto.PersonaControlAction) bool {
	if a == nil || !a.HasAnyCoordinate() {
		return false
	}
	switch a.Op {
	case "click", "double_click", "right_click", "focus":
		return true
	default:
		return false
	}
}

func validWindow(w *proto.PersonaControlWindow) bool {
	if w == nil {
		return false
	}
	for _, v := range []float64{w.X, w.Y, w.Width, w.Height, w.Scale} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return w.Width > 0 && w.Height > 0 && w.Scale > 0
}

// bindBatch translates window-local screenshot pixel coordinates into global display points using the target
// window's resolved origin and display scale, failing closed when any coordinate action's window cannot be mapped.
func bindBatch(in proto.ControlBatch, tree *proto.PersonaControlTree) (proto.ControlBatch, *proto.PersonaControlResult) {
	batch := cloneBatch(in)
	needsWindow := false
	for i := range batch.Steps {
		if actionHasCoordinates(batch.Steps[i].Action) {
			needsWindow = true
			break
		}
	}
	if !needsWindow {
		return batch, nil
	}
	var w *proto.PersonaControlWindow
	if tree != nil {
		w = tree.Window
	}
	if !validWindow(w) {
		return batch, &proto.PersonaControlResult{OK: false, Op: "batch", Code: planCodeCoordinate,
			Reason: "persona_native cannot map window-local coordinates: the target window origin and scale could not be resolved"}
	}
	for i := range batch.Steps {
		act := batch.Steps[i].Action
		if !actionHasCoordinates(act) {
			continue
		}
		x, y := float64(act.X), float64(act.Y)
		if x < 0 || y < 0 || x > w.Width*w.Scale || y > w.Height*w.Scale {
			return batch, &proto.PersonaControlResult{OK: false, Op: "batch", Code: planCodeCoordinate,
				Reason: fmt.Sprintf("persona_native cannot map window-local coordinates (%d,%d): outside the target window image %.0fx%.0f", act.X, act.Y, w.Width*w.Scale, w.Height*w.Scale)}
		}
		act.X = int(math.Round(w.X + x/w.Scale))
		act.Y = int(math.Round(w.Y + y/w.Scale))
		// A negative display origin can put a valid positive window-local coordinate exactly on global zero; record
		// the resolved axes so validation and JSON encoding preserve the explicit zero.
		act.PreserveCoordinates()
	}
	return batch, nil
}

// RunWrite opens the node-side persona_native lease and tree revision, executes the bound ControlBatch and releases
// the lease. A node refusal (ok:false) is returned as its raw ComputerResult so Failure preserves its stable code.
func RunWrite(call func(tool string, args map[string]any) (*proto.ComputerResult, error), plan *WritePlan, observe json.RawMessage) (*proto.ComputerResult, error) {
	if call == nil {
		return nil, errors.New("persona_native write plan is missing")
	}
	return RunWriteWithContext(context.Background(), func(_ context.Context, tool string, args map[string]any) (*proto.ComputerResult, error) {
		return call(tool, args)
	}, plan, observe)
}

// RunWriteWithContext is RunWrite with the request context passed to every node operation. The deferred release
// uses a detached context with a short timeout so a canceled request cannot strand the node's single-writer lease.
func RunWriteWithContext(ctx context.Context, call func(ctx context.Context, tool string, args map[string]any) (*proto.ComputerResult, error), plan *WritePlan, observe json.RawMessage) (*proto.ComputerResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if plan == nil || call == nil {
		return nil, errors.New("persona_native write plan is missing")
	}
	if err := ValidateObserve(observe); err != nil {
		return nil, err
	}
	leaseArgs := map[string]any{"approval_revision": nativeApprovalRev}
	if plan.app != "" {
		leaseArgs["app"] = plan.app
	}
	if plan.pid != 0 {
		leaseArgs["pid"] = plan.pid
	}
	if plan.windowID != 0 {
		leaseArgs["window_id"] = plan.windowID
	}
	leaseRes, err := call(ctx, "open_lease", leaseArgs)
	if err != nil {
		return nil, err
	}
	lease, err := decodeControl(leaseRes)
	if err != nil {
		return nil, err
	}
	if !lease.OK {
		return leaseRes, nil
	}
	if lease.LeaseEpoch <= 0 {
		return nil, errors.New("persona_native open_lease returned no lease epoch")
	}
	approval := lease.ApprovalRevision
	if approval <= 0 {
		approval = nativeApprovalRev
	}
	defer func() {
		args := map[string]any{"lease_epoch": lease.LeaseEpoch}
		if plan.app != "" {
			args["app"] = plan.app
		}
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nativeReleaseTimeout)
		defer cancel()
		_, _ = call(releaseCtx, "release", args)
	}()

	targetArgs := map[string]any{}
	if plan.app != "" {
		targetArgs["app"] = plan.app
	}
	if plan.pid != 0 {
		targetArgs["pid"] = plan.pid
	}
	if plan.windowID != 0 {
		targetArgs["window_id"] = plan.windowID
	}
	treeRes, err := call(ctx, "tree", cloneArgs(targetArgs))
	if err != nil {
		return nil, err
	}
	tree, err := decodeControl(treeRes)
	if err != nil {
		return nil, err
	}
	if !tree.OK {
		return treeRes, nil
	}
	if tree.Tree == nil || tree.Tree.Revision <= 0 {
		return nil, errors.New("persona_native tree read returned no semantic tree revision")
	}
	// Validate the window-local input batch before rebinding. Translation can place a valid positive local
	// coordinate exactly on global zero, so the bound batch gets its own validation after PreserveCoordinates marks
	// the resolved axes.
	bound := plan.batch
	bound.ApprovalRevision = approval
	bound.LeaseEpoch = lease.LeaseEpoch
	bound.TreeRevision = tree.Tree.Revision
	if err := bound.Validate(); err != nil {
		return nil, fmt.Errorf("persona_native batch is invalid: %w", err)
	}
	batch, refusal := bindBatch(bound, tree.Tree)
	if refusal != nil {
		return refusalResult("batch", refusal.Code, refusal.Reason), nil
	}
	if err := batch.Validate(); err != nil {
		return nil, fmt.Errorf("persona_native batch is invalid: %w", err)
	}
	args := cloneArgs(targetArgs)
	args["batch"] = batch
	batchRes, err := call(ctx, "batch", args)
	if err != nil {
		return nil, err
	}
	if !hasObserve(observe) {
		return batchRes, nil
	}
	out, err := decodeControl(batchRes)
	if err != nil {
		return nil, err
	}
	if !out.OK {
		return batchRes, nil
	}
	obsRes, obsErr := call(ctx, "tree", cloneArgs(targetArgs))
	switch {
	case obsErr != nil:
		out.ObservationFailure = "observe read failed: " + obsErr.Error()
	default:
		obs, err := decodeControl(obsRes)
		switch {
		case err != nil:
			out.ObservationFailure = "observe read failed: " + err.Error()
		case !obs.OK:
			code := obs.Code
			if code == "" {
				code = "refused"
			}
			out.ObservationFailure = "observe read refused (" + code + ")"
			if obs.Reason != "" {
				out.ObservationFailure += ": " + obs.Reason
			}
		case obs.Tree == nil:
			out.ObservationFailure = "observe read returned no semantic tree"
		default:
			out.Observation = obs.Tree
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	res := *batchRes
	res.Output = raw
	return &res, nil
}

func cloneArgs(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func decodeControl(res *proto.ComputerResult) (*proto.PersonaControlResult, error) {
	if res == nil || len(res.Output) == 0 {
		return nil, errors.New("persona_native returned an empty response")
	}
	var out proto.PersonaControlResult
	if err := json.Unmarshal(res.Output, &out); err != nil {
		return nil, fmt.Errorf("persona_native returned an unreadable response: %w", err)
	}
	return &out, nil
}
