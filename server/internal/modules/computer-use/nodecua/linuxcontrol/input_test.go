package linuxcontrol

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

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
	el := proto.PersonaControlElement{Ref: "e_1234", Role: "push button", Title: "Save", Enabled: true, X: 10, Y: 20, Width: 100, Height: 40}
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
