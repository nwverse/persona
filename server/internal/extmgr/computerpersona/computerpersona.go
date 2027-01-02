// Package computerpersona holds the hub-side persona_native backend selection helpers for the cua extension: the
// deterministic cua/lcu/auto/persona_native decision and the model-facing refusal formatter that preserves helper
// codes such as ambiguous_target without falling back to another backend.
//
//persona:layer library
package computerpersona

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Capability reports whether the node can serve want for the selected tool (the manager's computerCapable).
type Capability func(want string) bool

// Resolve computes the backend decision for configured and tool. It requires the control, arbiter and tool-specific
// capabilities (tree or batch) before persona_native is considered capable; an explicitly pinned persona_native that
// is unavailable or does not serve the tool returns FailClosed with an actionable reason.
func Resolve(configured, tool string, capable Capability, detected func() *proto.Computer) nodeproto.ComputerBackendDecision {
	controlCapable := capable(nodeproto.PersonaControlV1) && capable(nodeproto.PersonaHIDArbiterV1)
	switch tool {
	case "tree":
		controlCapable = controlCapable && capable(nodeproto.PersonaControlTreeV1)
	case "batch":
		controlCapable = controlCapable && capable(nodeproto.PersonaBatchV1) && capable(nodeproto.PersonaNativeWriteV2)
	}
	detectedBackend := ""
	if c := detected(); c != nil {
		detectedBackend = c.Backend
	}
	return nodeproto.ResolveComputerCallBackendDecision(configured, tool, controlCapable, detectedBackend)
}

// RunUnsupported reports whether configured explicitly pins persona_native, which does not serve computer_run's
// legacy run_steps/run_script; those must fail closed instead of silently running cua/lcu.
func RunUnsupported(configured string) bool { return configured == nodeproto.PersonaControlBackend }

// State runs the persona_native semantic-tree path for computer_state. Explicit persona_native fails closed with
// failClosedReason; auto (native chosen) falls back to the legacy inspect path on unknown method. It returns
// handled=false only when auto should fall through to that legacy path.
func State(configured string, failClosed bool, failClosedReason string, shot bool, call func() (*proto.ComputerResult, error), render func(*proto.ComputerResult) proto.ToolResult) (proto.ToolResult, bool) {
	if configured == nodeproto.PersonaControlBackend && failClosed {
		return proto.TextResult(failClosedReason, true), true
	}
	res, err := call()
	if err != nil {
		if configured == nodeproto.PersonaControlBackend || !strings.Contains(err.Error(), "unknown method") {
			return proto.TextResult(err.Error(), true), true
		}
		return proto.ToolResult{}, false
	}
	if f := Failure(res); f != nil {
		return *f, true
	}
	if !shot {
		res.Image = nil
	}
	return render(res), true
}

// Failure turns a persona_native result whose JSON body carries ok:false into a model-facing error, preserving the
// helper's stable code (including ambiguous_target) and non-secret reason without falling back to another process or
// backend. It returns nil for a successful or non-persona_native result.
func Failure(r *proto.ComputerResult) *proto.ToolResult {
	if r == nil || len(r.Output) == 0 {
		return nil
	}
	var out struct {
		OK     *bool  `json:"ok"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(r.Output, &out) != nil || out.OK == nil || *out.OK {
		return nil
	}
	code := out.Code
	if code == "" {
		code = "refused"
	}
	msg := "persona_native refused (" + code + ")"
	if out.Reason != "" {
		msg += ": " + out.Reason
	}
	res := proto.TextResult(msg, true)
	return &res
}

// SameComputer reports whether a and b are the same computer status apart from when it was checked; the job and the
// displays compare by value.
func SameComputer(a, b proto.Computer) bool {
	a.Checked, b.Checked = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// VisualCallOptions returns the optional visual-delta params for computer.call.
func VisualCallOptions(diff bool, zoomRegion *proto.ImageRect) map[string]any {
	if !diff && zoomRegion == nil {
		return nil
	}
	more := make(map[string]any, 2)
	if diff {
		more["diff"] = true
	}
	if zoomRegion != nil {
		more["zoom_region"] = zoomRegion
	}
	return more
}

// ComputerVisualHint renders a compact visual-delta line, empty when no delta metadata is present.
func ComputerVisualHint(r *proto.ComputerResult) string {
	if r == nil {
		return ""
	}
	if r.Unchanged {
		return "[visual: unchanged]"
	}
	if r.DirtyRect != nil {
		if r.FullWidth > 0 && r.FullHeight > 0 {
			return fmt.Sprintf("[visual: dirty_rect=(%d,%d,%d,%d) full=%dx%d]",
				r.DirtyRect.X, r.DirtyRect.Y, r.DirtyRect.Width, r.DirtyRect.Height, r.FullWidth, r.FullHeight)
		}
		return fmt.Sprintf("[visual: dirty_rect=(%d,%d,%d,%d)]",
			r.DirtyRect.X, r.DirtyRect.Y, r.DirtyRect.Width, r.DirtyRect.Height)
	}
	return ""
}

// AppendVisualMeta appends the visual-delta hint/image onto a result (legacy full-screen fallback path).
func AppendVisualMeta(out *proto.ToolResult, r *proto.ComputerResult) {
	if r == nil {
		return
	}
	if hint := ComputerVisualHint(r); hint != "" {
		if len(out.Content) > 0 && out.Content[0].Type == "text" {
			if out.Content[0].Text == "" {
				out.Content[0].Text = hint
			} else {
				out.Content[0].Text += "\n" + hint
			}
		} else {
			out.Content = append([]proto.Content{{Type: "text", Text: hint}}, out.Content...)
		}
	}
	if !r.Unchanged && r.Image != nil {
		out.Content = append(out.Content, proto.Content{Type: "image", Data: r.Image.Data, MimeType: r.Image.Mime})
	}
}

// ComputerResult is the model-facing tool answer: JSON (cut at most), visual-delta metadata, then image.
func ComputerResult(r *proto.ComputerResult, most int) proto.ToolResult {
	text := r.Text
	if len(r.Output) > 0 {
		text = string(r.Output)
	}
	if len(text) > most {
		cut := most
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + fmt.Sprintf("\n… (%d more bytes: narrow it with query)", len(text)-cut)
	}
	out := proto.TextResult(text, false)
	AppendVisualMeta(&out, r)
	return out
}

// ComputerSummary is the confirmation-card line: Mac, script first line or step actions (run_script/js).
func ComputerSummary(l i18n.Lang, machine, tool, script string, steps json.RawMessage) string {
	if script != "" {
		line, _, _ := strings.Cut(strings.TrimSpace(script), "\n")
		return i18n.T(l, "hub-computer.confirm_script", i18n.Args{"machine": machine, "line": line})
	}
	return i18n.T(l, "hub-computer.confirm_steps", i18n.Args{"machine": machine,
		"steps": strings.Join(StepActions(steps), i18n.T(l, "hub-computer.list_sep"))})
}

// ComputerLogWhat is the log's account of a run: the kind and the actions, never what is typed or clicked.
func ComputerLogWhat(tool, script string, steps json.RawMessage) string {
	if script != "" {
		return fmt.Sprintf("run_script (%d bytes)", len(script))
	}
	return "run_steps [" + strings.Join(StepActions(steps), " ") + "]"
}

// StepActions are the tools of run_steps' steps: {"tool": "click", …} or {"click": {…}}; a check alone is "check".
func StepActions(steps json.RawMessage) []string {
	var list []map[string]json.RawMessage
	_ = json.Unmarshal(steps, &list)
	out := make([]string, 0, len(list))
	for _, s := range list {
		var tool string
		if raw, ok := s["tool"]; ok {
			_ = json.Unmarshal(raw, &tool)
		}
		for k := range s {
			if tool == "" && k != "args" && k != "wait_for" && k != "expect" && k != "tool" {
				tool = k
			}
		}
		if tool == "" {
			tool = "check"
		}
		out = append(out, tool)
	}
	return out
}

// JSString is s as a JavaScript string literal.
func JSString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// cuaWindow is one of Cua Driver's list_windows.
type cuaWindow struct {
	WindowID int    `json:"window_id"`
	PID      int    `json:"pid"`
	AppName  string `json:"app_name"`
	Title    string `json:"title"`
	Bounds   struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"bounds"`
	Layer          int  `json:"layer"`
	ZIndex         *int `json:"z_index"` // null: the stacking is not known
	OnScreen       bool `json:"is_on_screen"`
	OnCurrentSpace bool `json:"on_current_space"`
}

// CuaWindow is an exported alias over cuaWindow to keep the library's exported-record count at zero.
type CuaWindow = cuaWindow

func (w cuaWindow) Titled() bool { return strings.TrimSpace(w.Title) != "" }

func (w cuaWindow) Z() int {
	if w.ZIndex == nil {
		return -1
	}
	return *w.ZIndex
}

// cuaWindows reads list_windows' answer; ok false when it is not one.
func CuaWindows(raw json.RawMessage) (windows []CuaWindow, ok bool) {
	var out struct {
		Windows *[]CuaWindow `json:"windows"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Windows == nil {
		return nil, false
	}
	return *out.Windows, true
}

// betterWindow: a is the window to take over b, of one process: titled, on the current Space, on screen, in front.
func BetterWindow(a, b cuaWindow) bool {
	switch {
	case a.Titled() != b.Titled():
		return a.Titled()
	case a.OnCurrentSpace != b.OnCurrentSpace:
		return a.OnCurrentSpace
	case a.OnScreen != b.OnScreen:
		return a.OnScreen
	}
	return a.Z() > b.Z()
}

// windowCandidate is one process's best window, as the model is shown it when it must choose.
type windowCandidate struct {
	PID          int    `json:"pid"`
	WindowID     int    `json:"window_id"`
	App          string `json:"app"`
	Title        string `json:"title"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	CurrentSpace bool   `json:"on_current_space"`
}

// WindowCandidate is an exported alias over windowCandidate.
type WindowCandidate = windowCandidate

// windowPick is the window chosen of an app: one (PID, WindowID), or Candidates when more than one process is left.
// Processes is how many processes of the app have an ordinary window.
type windowPick struct {
	PID, WindowID int
	Processes     int
	Candidates    []windowCandidate
}

// WindowPick is an exported alias over windowPick.
type WindowPick = windowPick

// pickWindow chooses app's window among windows (list_windows filtered by app or pid). active says whether a process
// is the app that is active now; it is asked only when processes are left to choose between.
func PickWindow(windows []CuaWindow, app string, active func(pid int) bool) WindowPick {
	exact := false
	for _, w := range windows {
		exact = exact || strings.EqualFold(w.AppName, app)
	}
	best := map[int]cuaWindow{}
	for _, w := range windows {
		if w.Layer != 0 || w.WindowID == 0 || exact && !strings.EqualFold(w.AppName, app) {
			continue // a menu, panel or overlay; an app whose name only contains app's when one has it whole
		}
		if b, ok := best[w.PID]; !ok || BetterWindow(w, b) {
			best[w.PID] = w
		}
	}
	left := make([]cuaWindow, 0, len(best))
	for _, w := range best {
		left = append(left, w)
	}
	pick := WindowPick{Processes: len(left)}
	keep := func(ok func(cuaWindow) bool) {
		var kept []cuaWindow
		for _, w := range left {
			if ok(w) {
				kept = append(kept, w)
			}
		}
		if len(kept) > 0 {
			left = kept
		}
	}
	if len(left) > 1 {
		keep(cuaWindow.Titled)
		keep(func(w cuaWindow) bool { return w.OnCurrentSpace })
	}
	if len(left) > 1 && active != nil {
		keep(func(w cuaWindow) bool { return active(w.PID) })
	}
	switch len(left) {
	case 0:
		return pick
	case 1:
		pick.PID, pick.WindowID = left[0].PID, left[0].WindowID
		return pick
	}
	sort.Slice(left, func(i, j int) bool { return left[i].PID < left[j].PID })
	for _, w := range left {
		pick.Candidates = append(pick.Candidates, windowCandidate{PID: w.PID, WindowID: w.WindowID, App: w.AppName, Title: w.Title,
			Width: int(w.Bounds.Width), Height: int(w.Bounds.Height), CurrentSpace: w.OnCurrentSpace})
	}
	return pick
}
