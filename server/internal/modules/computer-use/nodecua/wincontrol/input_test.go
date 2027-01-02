package wincontrol

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

var errInjectedInput = errors.New("injected input failure")

// fakeInputBackend records every input event and tracks physically down keys/buttons. failAt fails exactly one
// backend call (by 1-based operation index) to exercise error-path release without leaving sticky keys.
type fakeInputBackend struct {
	mu              sync.Mutex
	ops             int
	failAt          int
	failed          bool
	downKeys        map[string]bool
	downButtons     map[string]bool
	events          []string
	texts           []string
	closed          bool
	closedCh        chan struct{}
	rejectCancelled bool
	failRelease     bool
}

func newFakeInputBackend() *fakeInputBackend {
	return &fakeInputBackend{downKeys: map[string]bool{}, downButtons: map[string]bool{}, closedCh: make(chan struct{})}
}

func (f *fakeInputBackend) failNow() error {
	f.ops++
	if f.failAt > 0 && f.ops == f.failAt && !f.failed {
		f.failed = true
		return errInjectedInput
	}
	return nil
}

func (f *fakeInputBackend) Key(ctx context.Context, key string, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectCancelled && ctx.Err() != nil {
		return ctx.Err()
	}
	if !down && f.failRelease {
		return errInjectedInput
	}
	if err := f.failNow(); err != nil {
		return err
	}
	if down {
		f.downKeys[key] = true
		f.events = append(f.events, "keydown:"+key)
	} else {
		delete(f.downKeys, key)
		f.events = append(f.events, "keyup:"+key)
	}
	return nil
}

func (f *fakeInputBackend) TypeText(ctx context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectCancelled && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := f.failNow(); err != nil {
		return err
	}
	f.texts = append(f.texts, text)
	f.events = append(f.events, "type")
	return nil
}

func (f *fakeInputBackend) Move(ctx context.Context, x, y int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectCancelled && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := f.failNow(); err != nil {
		return err
	}
	f.events = append(f.events, fmt.Sprintf("move:%d,%d", x, y))
	return nil
}

func (f *fakeInputBackend) Button(ctx context.Context, button string, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectCancelled && ctx.Err() != nil {
		return ctx.Err()
	}
	if !down && f.failRelease {
		return errInjectedInput
	}
	if err := f.failNow(); err != nil {
		return err
	}
	if down {
		f.downButtons[button] = true
		f.events = append(f.events, "buttondown:"+button)
	} else {
		delete(f.downButtons, button)
		f.events = append(f.events, "buttonup:"+button)
	}
	return nil
}

func (f *fakeInputBackend) Scroll(ctx context.Context, direction string, amount int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectCancelled && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := f.failNow(); err != nil {
		return err
	}
	f.events = append(f.events, fmt.Sprintf("scroll:%s:%d", direction, amount))
	return nil
}

func (f *fakeInputBackend) Close(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.closedCh)
	}
	return nil
}

func (f *fakeInputBackend) closedSignal() <-chan struct{} {
	return f.closedCh
}

func (f *fakeInputBackend) snapshot() (downKeys, downButtons, events []string, texts []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.downKeys {
		downKeys = append(downKeys, k)
	}
	for b := range f.downButtons {
		downButtons = append(downButtons, b)
	}
	sort.Strings(downKeys)
	sort.Strings(downButtons)
	return downKeys, downButtons, append([]string(nil), f.events...), append([]string(nil), f.texts...)
}

func testLookup() elementLookup {
	el := proto.PersonaControlElement{Ref: "e_1234", Role: "entry", Title: "Save", Enabled: true, Settable: true, X: 10, Y: 20, Width: 100, Height: 40}
	return func(ref string) (proto.PersonaControlElement, bool) {
		if ref == el.Ref {
			return el, true
		}
		return proto.PersonaControlElement{}, false
	}
}

func TestInputActionMappingAndTransientModifiers(t *testing.T) {
	backend := newFakeInputBackend()
	ctrl := newInputController(backend)
	lookup := testLookup()
	ctx := context.Background()

	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "click", Ref: "e_1234", Modifiers: []string{"shift"}}, lookup); err != nil {
		t.Fatalf("click: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "press", Key: "ctrl+c"}, lookup); err != nil {
		t.Fatalf("press: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "fill", Ref: "e_1234", FillMode: proto.ControlFillModeSetValue, Text: "hello"}, lookup); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "scroll", Direction: "down", Amount: 5, X: 3, Y: 4}, lookup); err != nil {
		t.Fatalf("scroll: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "double_click", X: 5, Y: 6}, lookup); err != nil {
		t.Fatalf("double_click: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "right_click", X: 7, Y: 8}, lookup); err != nil {
		t.Fatalf("right_click: %v", err)
	}
	downKeys, downButtons, events, texts := backend.snapshot()
	if len(downKeys) != 0 || len(downButtons) != 0 {
		t.Fatalf("transient modifiers/buttons stuck: keys=%v buttons=%v", downKeys, downButtons)
	}
	joined := strings.Join(events, " ")
	for _, want := range []string{"move:60,40", "keydown:shift", "keyup:shift", "buttondown:left", "buttonup:left", "keydown:ctrl", "keyup:c", "keydown:a", "keyup:a", "scroll:down:5", "move:3,4", "buttondown:right", "buttonup:right"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing event %q in %s", want, joined)
		}
	}
	if len(texts) != 1 || texts[0] != "hello" {
		t.Fatalf("typed texts = %v", texts)
	}
	mods, buttons := ctrl.held()
	if len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("controller held keys=%v buttons=%v", mods, buttons)
	}
}

func TestInputRawHoldAndSafeRelease(t *testing.T) {
	backend := newFakeInputBackend()
	ctrl := newInputController(backend)
	ctx := context.Background()
	lookup := testLookup()

	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}}, lookup); err != nil {
		t.Fatalf("key_down: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "shift", Modifiers: []string{"shift"}}, lookup); err != nil {
		t.Fatalf("key_down shift: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "button_down", Button: "right"}, lookup); err != nil {
		t.Fatalf("button_down: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "click", X: 1, Y: 1, Modifiers: []string{"ctrl"}}, lookup); err != nil {
		t.Fatalf("click with held ctrl: %v", err)
	}
	// The already-held ctrl must stay held after the transient click; shift and left remain held too.
	mods, buttons := ctrl.held()
	if strings.Join(mods, ",") != "ctrl,shift" || strings.Join(buttons, ",") != "right" {
		t.Fatalf("held after click: mods=%v buttons=%v", mods, buttons)
	}
	releasedMods, releasedButtons := ctrl.safeRelease(ctx)
	if strings.Join(releasedMods, ",") != "ctrl,shift" || strings.Join(releasedButtons, ",") != "right" {
		t.Fatalf("safeRelease = %v %v", releasedMods, releasedButtons)
	}
	downKeys, downButtons, _, _ := backend.snapshot()
	if len(downKeys) != 0 || len(downButtons) != 0 {
		t.Fatalf("sticky input after safeRelease: keys=%v buttons=%v", downKeys, downButtons)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_up", Key: "ctrl"}, lookup); err != nil {
		t.Fatalf("key_up after release: %v", err)
	}
}

func TestInputErrorReleasesAllHeldInput(t *testing.T) {
	for failAt := 1; failAt <= 14; failAt++ {
		t.Run(fmt.Sprintf("failAt=%d", failAt), func(t *testing.T) {
			backend := newFakeInputBackend()
			backend.failAt = failAt
			ctrl := newInputController(backend)
			ctx := context.Background()
			lookup := testLookup()
			err1 := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}}, lookup)
			err2 := ctrl.execute(ctx, proto.PersonaControlAction{Op: "click", Ref: "e_1234", Modifiers: []string{"shift"}}, lookup)
			err3 := ctrl.execute(ctx, proto.PersonaControlAction{Op: "fill", Ref: "e_1234", FillMode: proto.ControlFillModeSetValue, Text: "secret-value"}, lookup)
			if err1 == nil && err2 == nil && err3 == nil {
				ctrl.safeRelease(ctx)
			}
			downKeys, downButtons, _, _ := backend.snapshot()
			if len(downKeys) != 0 || len(downButtons) != 0 {
				t.Fatalf("sticky input after error at op %d: keys=%v buttons=%v", failAt, downKeys, downButtons)
			}
			mods, buttons := ctrl.held()
			if len(mods) != 0 || len(buttons) != 0 {
				t.Fatalf("controller held after error at op %d: %v %v", failAt, mods, buttons)
			}
		})
	}
}

func TestInputRejectsInvalidActions(t *testing.T) {
	backend := newFakeInputBackend()
	ctrl := newInputController(backend)
	lookup := testLookup()
	cases := []proto.PersonaControlAction{
		{Op: "unknown"},
		{Op: "press"},
		{Op: "click"},
		{Op: "click", Ref: "e_missing"},
		{Op: "scroll", Direction: "diagonal"},
		{Op: "key_down"},
		{Op: "button_up", Button: "fourth"},
	}
	for i, act := range cases {
		err := ctrl.execute(context.Background(), act, lookup)
		if err == nil {
			t.Fatalf("case %d %+v succeeded", i, act)
		}
		var ae *actionError
		if !errors.As(err, &ae) {
			t.Fatalf("case %d error not actionError: %v", i, err)
		}
	}
	downKeys, downButtons, _, _ := backend.snapshot()
	if len(downKeys) != 0 || len(downButtons) != 0 {
		t.Fatalf("invalid actions left held input: %v %v", downKeys, downButtons)
	}
}

func TestReleaseUsesIndependentContextWhenRequestCancelled(t *testing.T) {
	backend := newFakeInputBackend()
	backend.rejectCancelled = true
	ctrl := newInputController(backend)
	ctx := context.Background()
	lookup := testLookup()

	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}}, lookup); err != nil {
		t.Fatalf("key_down: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "button_down", Button: "left"}, lookup); err != nil {
		t.Fatalf("button_down: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	mods, buttons := ctrl.safeRelease(cancelled)
	if strings.Join(mods, ",") != "ctrl" || strings.Join(buttons, ",") != "left" {
		t.Fatalf("safeRelease on cancelled context = %v %v", mods, buttons)
	}
	if keys, downButtons, _, _ := backend.snapshot(); len(keys) != 0 || len(downButtons) != 0 {
		t.Fatalf("cancelled context left sticky input: keys=%v buttons=%v", keys, downButtons)
	}
	if heldMods, heldButtons := ctrl.held(); len(heldMods) != 0 || len(heldButtons) != 0 {
		t.Fatalf("controller still tracks released input: %v %v", heldMods, heldButtons)
	}

	// An action whose request context is cancelled mid-flight must still release held input on its error path.
	backend2 := newFakeInputBackend()
	backend2.rejectCancelled = true
	ctrl2 := newInputController(backend2)
	if err := ctrl2.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}}, lookup); err != nil {
		t.Fatalf("key_down 2: %v", err)
	}
	cancelled2, cancel2 := context.WithCancel(ctx)
	cancel2()
	if err := ctrl2.execute(cancelled2, proto.PersonaControlAction{Op: "click", X: 5, Y: 5}, lookup); err == nil {
		t.Fatal("click on cancelled context succeeded")
	}
	if keys, downButtons, _, _ := backend2.snapshot(); len(keys) != 0 || len(downButtons) != 0 {
		t.Fatalf("cancelled action error left sticky input: keys=%v buttons=%v", keys, downButtons)
	}
	if heldMods, heldButtons := ctrl2.held(); len(heldMods) != 0 || len(heldButtons) != 0 {
		t.Fatalf("controller still tracks input after cancelled action: %v %v", heldMods, heldButtons)
	}
}

func TestReleaseFailureRetainsTrackingForRetry(t *testing.T) {
	backend := newFakeInputBackend()
	ctrl := newInputController(backend)
	ctx := context.Background()
	lookup := testLookup()

	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "ctrl", Modifiers: []string{"ctrl"}}, lookup); err != nil {
		t.Fatalf("key_down: %v", err)
	}
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "button_down", Button: "left"}, lookup); err != nil {
		t.Fatalf("button_down: %v", err)
	}
	backend.mu.Lock()
	backend.failRelease = true
	backend.mu.Unlock()
	mods, buttons := ctrl.safeRelease(ctx)
	if len(mods) != 0 || len(buttons) != 0 {
		t.Fatalf("failed releases reported as released: %v %v", mods, buttons)
	}
	heldMods, heldButtons := ctrl.held()
	if strings.Join(heldMods, ",") != "ctrl" || strings.Join(heldButtons, ",") != "left" {
		t.Fatalf("failed releases not retained: %v %v", heldMods, heldButtons)
	}
	if keys, downButtons, _, _ := backend.snapshot(); strings.Join(keys, ",") != "ctrl" || strings.Join(downButtons, ",") != "left" {
		t.Fatalf("backend still physically down: keys=%v buttons=%v", keys, downButtons)
	}
	backend.mu.Lock()
	backend.failRelease = false
	backend.mu.Unlock()
	mods, buttons = ctrl.safeRelease(ctx)
	if strings.Join(mods, ",") != "ctrl" || strings.Join(buttons, ",") != "left" {
		t.Fatalf("retry release = %v %v", mods, buttons)
	}
	if heldMods, heldButtons := ctrl.held(); len(heldMods) != 0 || len(heldButtons) != 0 {
		t.Fatalf("controller still tracks input after retry: %v %v", heldMods, heldButtons)
	}
	if keys, downButtons, _, _ := backend.snapshot(); len(keys) != 0 || len(downButtons) != 0 {
		t.Fatalf("backend still down after retry: keys=%v buttons=%v", keys, downButtons)
	}

	// Explicit release keys also stay tracked when their release fails.
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "key_down", Key: "shift", Modifiers: []string{"shift"}}, lookup); err != nil {
		t.Fatalf("key_down shift: %v", err)
	}
	backend.mu.Lock()
	backend.failRelease = true
	backend.mu.Unlock()
	if mods, _ := ctrl.releaseSpecific(ctx, []string{"shift"}, ""); len(mods) != 0 {
		t.Fatalf("failed explicit release reported released: %v", mods)
	}
	if heldMods, _ := ctrl.held(); strings.Join(heldMods, ",") != "shift" {
		t.Fatalf("failed explicit release not retained: %v", heldMods)
	}
	backend.mu.Lock()
	backend.failRelease = false
	backend.mu.Unlock()
	if mods, _ := ctrl.safeRelease(ctx); strings.Join(mods, ",") != "shift" {
		t.Fatalf("explicit release retry = %v", mods)
	}
}

func TestSetValueFailsClosedForNonSettableElements(t *testing.T) {
	backend := newFakeInputBackend()
	ctrl := newInputController(backend)
	ctx := context.Background()
	nonSettable := func(ref string) (proto.PersonaControlElement, bool) {
		if ref != "e_text" {
			return proto.PersonaControlElement{}, false
		}
		return proto.PersonaControlElement{Ref: "e_text", Role: "text", Title: "Document text", Enabled: true, X: 10, Y: 20, Width: 100, Height: 40}, true
	}
	cases := []struct {
		name   string
		action proto.PersonaControlAction
	}{
		{"non-settable ref empty value", proto.PersonaControlAction{Op: "fill", Ref: "e_text", FillMode: proto.ControlFillModeSetValue}},
		{"non-settable ref text value", proto.PersonaControlAction{Op: "fill", Ref: "e_text", FillMode: proto.ControlFillModeSetValue, Text: "replacement"}},
		{"missing ref", proto.PersonaControlAction{Op: "fill", FillMode: proto.ControlFillModeSetValue, Text: "replacement"}},
		{"coordinates only", proto.PersonaControlAction{Op: "fill", X: 5, Y: 5, FillMode: proto.ControlFillModeSetValue}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ctrl.execute(ctx, tc.action, nonSettable)
			if err == nil {
				t.Fatalf("set_value %+v succeeded", tc.action)
			}
			var ae *actionError
			if !errors.As(err, &ae) || ae.code != codeInvalidRequest {
				t.Fatalf("set_value error = %v, want invalid_request actionError", err)
			}
			downKeys, downButtons, events, _ := backend.snapshot()
			if len(downKeys) != 0 || len(downButtons) != 0 || len(events) != 0 {
				t.Fatalf("failed set_value emitted input: keys=%v buttons=%v events=%v", downKeys, downButtons, events)
			}
		})
	}

	// An explicitly settable element still replaces its value.
	if err := ctrl.execute(ctx, proto.PersonaControlAction{Op: "fill", Ref: "e_1234", FillMode: proto.ControlFillModeSetValue, Text: "ok"}, testLookup()); err != nil {
		t.Fatalf("settable set_value: %v", err)
	}
}

func TestWindowsWindowGeometryUsesPhysicalPixelSpace(t *testing.T) {
	window := controlWindowFromWinRect(winRect{Left: -100, Top: 20, Right: 300, Bottom: 220})
	if window == nil {
		t.Fatal("controlWindowFromWinRect returned nil")
	}
	if window.X != -100 || window.Y != 20 || window.Width != 400 || window.Height != 200 || window.Scale != 1 {
		t.Fatalf("window geometry = %+v, want physical pixels with scale 1", window)
	}
	inverted := controlWindowFromWinRect(winRect{Left: 300, Top: 200, Right: 100, Bottom: 50})
	if inverted.Width != 0 || inverted.Height != 0 || inverted.Scale != 1 {
		t.Fatalf("inverted window geometry = %+v", inverted)
	}
}

func TestRapidModifierReleaseZeroStickyKeys(t *testing.T) {
	ops := []string{"key_down", "key_up", "click", "press", "fill", "scroll", "button_down", "button_up", "release_keys"}
	modChoices := []string{"ctrl", "shift", "alt", "super"}
	buttons := []string{"left", "right", "middle"}
	keys := []string{"a", "return", "escape", "tab", "ctrl+c", "shift+alt+x"}
	rapid.Check(t, func(rt *rapid.T) {
		backend := newFakeInputBackend()
		if rapid.Bool().Draw(rt, "inject") {
			backend.failAt = rapid.IntRange(1, 24).Draw(rt, "failAt")
		}
		ctrl := newInputController(backend)
		lookup := testLookup()
		ctx := context.Background()
		steps := rapid.IntRange(0, 18).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.SampledFrom(ops).Draw(rt, "op")
			act := proto.PersonaControlAction{Op: op}
			if rapid.Bool().Draw(rt, "withmods") {
				n := rapid.IntRange(0, 3).Draw(rt, "nmods")
				for j := 0; j < n; j++ {
					act.Modifiers = append(act.Modifiers, rapid.SampledFrom(modChoices).Draw(rt, "mod"))
				}
			}
			switch op {
			case "click":
				if rapid.Bool().Draw(rt, "useRef") {
					act.Ref = "e_1234"
				} else {
					act.X = rapid.IntRange(0, 100).Draw(rt, "x")
					act.Y = rapid.IntRange(0, 100).Draw(rt, "y")
				}
			case "press":
				act.Key = rapid.SampledFrom(keys).Draw(rt, "key")
			case "fill":
				act.Ref = "e_1234"
				act.FillMode = rapid.SampledFrom([]proto.ControlFillMode{proto.ControlFillModeTypeText, proto.ControlFillModeSetValue}).Draw(rt, "mode")
				act.Text = rapid.StringMatching(`[a-zA-Z0-9]{0,12}`).Draw(rt, "text")
			case "scroll":
				act.Direction = rapid.SampledFrom([]string{"up", "down", "left", "right"}).Draw(rt, "dir")
				act.Amount = rapid.IntRange(0, 60).Draw(rt, "amount")
			case "key_down", "key_up":
				act.Key = rapid.SampledFrom([]string{"ctrl", "shift", "alt", "super", "a", "return"}).Draw(rt, "rawkey")
			case "button_down", "button_up":
				act.Button = rapid.SampledFrom(buttons).Draw(rt, "button")
			case "release_keys":
				act.Modifiers = []string{rapid.SampledFrom(modChoices).Draw(rt, "relmod")}
				act.Button = rapid.SampledFrom(buttons).Draw(rt, "relbutton")
			}
			err := ctrl.execute(ctx, act, lookup)
			// A backend failure releases everything immediately; a successful raw hold may remain until safe release.
			if err != nil {
				downKeys, downButtons, _, _ := backend.snapshot()
				if len(downKeys) != 0 || len(downButtons) != 0 {
					rt.Fatalf("sticky input after backend error: keys=%v buttons=%v", downKeys, downButtons)
				}
			}
		}
		ctrl.safeRelease(ctx)
		downKeys, downButtons, _, _ := backend.snapshot()
		if len(downKeys) != 0 || len(downButtons) != 0 {
			rt.Fatalf("sticky input after safe release: keys=%v buttons=%v", downKeys, downButtons)
		}
		mods, btns := ctrl.held()
		if len(mods) != 0 || len(btns) != 0 {
			rt.Fatalf("controller held after safe release: %v %v", mods, btns)
		}
	})
}

func TestWinInputABI64BitLayout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("Win32 INPUT layout assertion is defined for 64-bit targets")
	}
	if got := unsafe.Sizeof(winInput{}); got != 40 {
		t.Fatalf("unsafe.Sizeof(winInput{}) = %d, want 40", got)
	}
	if got := unsafe.Sizeof(winMouseInput{}); got != 32 {
		t.Fatalf("unsafe.Sizeof(winMouseInput{}) = %d, want 32", got)
	}
	if got := unsafe.Sizeof(winKeyboardInput{}); got != 24 {
		t.Fatalf("unsafe.Sizeof(winKeyboardInput{}) = %d, want 24", got)
	}
	if winInputExtraInfo == 0 {
		t.Fatal("dwExtraInfo marker must be non-zero")
	}
	in := newKeyInput(0x41, 0x1E, winKeyEventKeyUp)
	if in.Type != winInputKeyboard {
		t.Fatalf("keyboard input type = %d, want %d", in.Type, winInputKeyboard)
	}
	kb := (*winKeyboardInput)(unsafe.Pointer(&in.Mouse))
	if kb.Vk != 0x41 || kb.Scan != 0x1E || kb.Flags != winKeyEventKeyUp || kb.ExtraInfo != winInputExtraInfo {
		t.Fatalf("keyboard union = %+v", *kb)
	}
	mouse := newMouseInput(10, 20, 120, winMouseEventMove|winMouseEventAbsolute|winMouseEventVirtualDesk)
	if mouse.Type != winInputMouse || mouse.Mouse.Dx != 10 || mouse.Mouse.Dy != 20 ||
		mouse.Mouse.MouseData != 120 || mouse.Mouse.ExtraInfo != winInputExtraInfo {
		t.Fatalf("mouse input = %+v", mouse)
	}
}

func TestNormalizeAbsoluteMouseVirtualDesktop(t *testing.T) {
	screen := virtualScreen{X: -1920, Y: -200, Width: 3840, Height: 1280}
	cases := []struct {
		name         string
		x, y         int
		wantX, wantY int
	}{
		{"top-left", -1920, -200, 0, 0},
		{"bottom-right", 1919, 1079, 65535, 65535},
		{"center", 0, 440, 32776, 32793},
		{"clamped before origin", -5000, -5000, 0, 0},
		{"clamped past end", 9000, 9000, 65535, 65535},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotX, gotY, ok := normalizeAbsoluteMouse(tc.x, tc.y, screen)
			if !ok {
				t.Fatal("normalizeAbsoluteMouse returned not ok")
			}
			if gotX != tc.wantX || gotY != tc.wantY {
				t.Fatalf("normalizeAbsoluteMouse(%d, %d) = %d, %d; want %d, %d", tc.x, tc.y, gotX, gotY, tc.wantX, tc.wantY)
			}
		})
	}
	for _, bad := range []virtualScreen{{Width: 0, Height: 1080}, {Width: 1920, Height: 0}, {Width: -1, Height: -1}} {
		if _, _, ok := normalizeAbsoluteMouse(10, 10, bad); ok {
			t.Fatalf("normalizeAbsoluteMouse accepted zero-size screen %+v", bad)
		}
	}
	if x, y, ok := normalizeAbsoluteMouse(0, 0, virtualScreen{Width: 1, Height: 1}); !ok || x != 0 || y != 0 {
		t.Fatalf("single-pixel virtual screen = %d,%d ok=%v", x, y, ok)
	}
}

func TestKeyMappingVirtualKeysAndExtendedFlags(t *testing.T) {
	cases := []struct {
		name     string
		vk       uint16
		extended bool
	}{
		{"ctrl", 0x11, false},
		{"control", 0x11, false},
		{"shift", 0x10, false},
		{"alt", 0x12, false},
		{"option", 0x12, false},
		{"win", 0x5B, true},
		{"meta", 0x5B, true},
		{"cmd", 0x5B, true},
		{"return", 0x0D, false},
		{"enter", 0x0D, false},
		{"tab", 0x09, false},
		{"escape", 0x1B, false},
		{"esc", 0x1B, false},
		{"backspace", 0x08, false},
		{"delete", 0x2E, true},
		{"up", 0x26, true},
		{"down", 0x28, true},
		{"left", 0x25, true},
		{"right", 0x27, true},
		{"home", 0x24, true},
		{"end", 0x23, true},
		{"pageup", 0x21, true},
		{"pagedown", 0x22, true},
		{"f1", 0x70, false},
		{"f12", 0x7B, false},
		{"a", 0x41, false},
		{"Z", 0x5A, false},
		{"7", 0x37, false},
		{"-", 0xBD, false},
	}
	for _, tc := range cases {
		got, ok := keyMapping(tc.name)
		if !ok {
			t.Fatalf("keyMapping(%q) failed", tc.name)
		}
		if got.VK != tc.vk || got.Extended != tc.extended {
			t.Fatalf("keyMapping(%q) = %+v, want vk=0x%02X extended=%v", tc.name, got, tc.vk, tc.extended)
		}
	}
	for _, bad := range []string{"", " ", "not-a-key", "ctrl+shift"} {
		if _, ok := keyMapping(bad); ok {
			t.Fatalf("keyMapping(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestRapidNormalizeAbsoluteMouseAndKeyMapping(t *testing.T) {
	names := []string{"ctrl", "shift", "alt", "win", "return", "tab", "escape", "backspace", "delete",
		"up", "down", "left", "right", "home", "end", "pageup", "pagedown", "f1", "f6", "f12", "a", "z", "0", "9"}
	rapid.Check(t, func(rt *rapid.T) {
		for _, name := range names {
			ks, ok := keyMapping(name)
			if !ok {
				rt.Fatalf("keyMapping(%q) failed", name)
			}
			if ks.VK == 0 {
				rt.Fatalf("keyMapping(%q) returned zero VK", name)
			}
		}
		screen := virtualScreen{
			X:      rapid.IntRange(-4096, 0).Draw(rt, "sx"),
			Y:      rapid.IntRange(-4096, 0).Draw(rt, "sy"),
			Width:  rapid.IntRange(1, 8192).Draw(rt, "w"),
			Height: rapid.IntRange(1, 8192).Draw(rt, "h"),
		}
		x := rapid.IntRange(screen.X-100, screen.X+screen.Width+100).Draw(rt, "x")
		y := rapid.IntRange(screen.Y-100, screen.Y+screen.Height+100).Draw(rt, "y")
		nx, ny, ok := normalizeAbsoluteMouse(x, y, screen)
		if !ok {
			rt.Fatal("normalizeAbsoluteMouse rejected positive screen")
		}
		if nx < 0 || nx > winVirtualAxisMax || ny < 0 || ny > winVirtualAxisMax {
			rt.Fatalf("normalized coordinates out of range: %d,%d", nx, ny)
		}
	})
}
