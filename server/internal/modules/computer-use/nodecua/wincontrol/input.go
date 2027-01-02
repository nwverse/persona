package wincontrol

// input.go executes typed persona_native control actions against an inputBackend while tracking every held key and
// button. Transient modifiers are released after each action; raw key_down/button_down stay held until the matching
// up; preempt, lease release, session close and any backend error release everything deterministically (zero sticky
// keys).

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/proto"
)

// inputBackend is the low-level input executor: Win32 SendInput on Windows or a deterministic test fake.
type inputBackend interface {
	Key(ctx context.Context, key string, down bool) error
	TypeText(ctx context.Context, text string) error
	Move(ctx context.Context, x, y int) error
	Button(ctx context.Context, button string, down bool) error
	Scroll(ctx context.Context, direction string, amount int) error
	Close(ctx context.Context) error
}

const releaseTimeout = 2 * time.Second

// releaseContext returns an independent bounded context for releasing held keys and buttons. A cancelled or expired
// request context must never prevent keyup/mouseup delivery, or a timed-out action would leave sticky input.
func releaseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
}

type actionError struct {
	code   string
	reason string
}

func (e *actionError) Error() string { return e.reason }

func actionErr(code, reason string) error { return &actionError{code: code, reason: reason} }

// inputController serializes input execution and owns the held key/button sets.
type inputController struct {
	mu          sync.Mutex
	backend     inputBackend
	heldKeys    map[string]bool
	heldButtons map[string]bool
}

func newInputController(backend inputBackend) *inputController {
	return &inputController{
		mu:          sync.Mutex{},
		backend:     backend,
		heldKeys:    map[string]bool{},
		heldButtons: map[string]bool{},
	}
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *inputController) held() (mods, buttons []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return sortedSet(c.heldKeys), sortedSet(c.heldButtons)
}

// releaseKeyLocked sends one keyup on an independent bounded release context and retries once on backend failure. It
// returns nil only when the release succeeded.
func (c *inputController) releaseKeyLocked(ctx context.Context, key string) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		err = c.backend.Key(ctx, key, false)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return err
}

// releaseButtonLocked sends one button-up on an independent bounded release context and retries once on backend
// failure. It returns nil only when the release succeeded.
func (c *inputController) releaseButtonLocked(ctx context.Context, button string) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		err = c.backend.Button(ctx, button, false)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return err
}

// safeReleaseLocked releases every held key and button in deterministic sorted order using an independent bounded
// release context. A key or button is removed from the tracked sets only after its up call succeeds; failed releases
// stay tracked so a later preempt, release, close or disconnect can retry them.
func (c *inputController) safeReleaseLocked(ctx context.Context) (mods, buttons []string) {
	relCtx, cancel := releaseContext(ctx)
	defer cancel()
	for _, key := range sortedSet(c.heldKeys) {
		if err := c.releaseKeyLocked(relCtx, key); err != nil {
			continue
		}
		delete(c.heldKeys, key)
		mods = append(mods, key)
	}
	for _, button := range sortedSet(c.heldButtons) {
		if err := c.releaseButtonLocked(relCtx, button); err != nil {
			continue
		}
		delete(c.heldButtons, button)
		buttons = append(buttons, button)
	}
	return mods, buttons
}

// safeRelease releases all held input.
func (c *inputController) safeRelease(ctx context.Context) (mods, buttons []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.safeReleaseLocked(ctx)
}

// releaseSpecific releases the named keys/button even if not tracked as held, then releases all remaining held input.
// Failures stay tracked for a later retry.
func (c *inputController) releaseSpecific(ctx context.Context, keys []string, button string) (mods, buttons []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	relCtx, cancel := releaseContext(ctx)
	defer cancel()
	seenMod := map[string]bool{}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || seenMod[key] {
			continue
		}
		seenMod[key] = true
		if err := c.releaseKeyLocked(relCtx, key); err != nil {
			c.heldKeys[key] = true
			continue
		}
		delete(c.heldKeys, key)
		mods = append(mods, key)
	}
	if button = strings.TrimSpace(button); button != "" {
		if canonical, ok := canonicalButton(button); ok {
			if err := c.releaseButtonLocked(relCtx, canonical); err != nil {
				c.heldButtons[canonical] = true
			} else {
				delete(c.heldButtons, canonical)
				buttons = append(buttons, canonical)
			}
		}
	}
	moreMods, moreButtons := c.safeReleaseLocked(ctx)
	mods = mergeSorted(mods, moreMods)
	buttons = mergeSorted(buttons, moreButtons)
	return mods, buttons
}

func mergeSorted(a, b []string) []string {
	set := make(map[string]bool, len(a)+len(b))
	for _, v := range a {
		if v != "" {
			set[v] = true
		}
	}
	for _, v := range b {
		if v != "" {
			set[v] = true
		}
	}
	return sortedSet(set)
}

func backendFailed(err error) error {
	if err == nil {
		return nil
	}
	var ae *actionError
	if errors.As(err, &ae) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return actionErr(codeUnavailable, "input backend timed out")
	}
	return actionErr(codeUnavailable, "input backend failed")
}

func canonicalButton(button string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return "left", true
	case "right":
		return "right", true
	case "middle":
		return "middle", true
	default:
		return "", false
	}
}

func (c *inputController) keyDownLocked(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return actionErr(codeInvalidRequest, "key is required")
	}
	if c.heldKeys[key] {
		return nil
	}
	if err := c.backend.Key(ctx, key, true); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	c.heldKeys[key] = true
	return nil
}

func (c *inputController) keyUpLocked(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return actionErr(codeInvalidRequest, "key is required")
	}
	relCtx, cancel := releaseContext(ctx)
	defer cancel()
	if err := c.releaseKeyLocked(relCtx, key); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	delete(c.heldKeys, key)
	return nil
}

func (c *inputController) buttonDownLocked(ctx context.Context, button string) error {
	canonical, ok := canonicalButton(button)
	if !ok {
		return actionErr(codeInvalidRequest, "unknown button")
	}
	if c.heldButtons[canonical] {
		return nil
	}
	if err := c.backend.Button(ctx, canonical, true); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	c.heldButtons[canonical] = true
	return nil
}

func (c *inputController) buttonUpLocked(ctx context.Context, button string) error {
	canonical, ok := canonicalButton(button)
	if !ok {
		return actionErr(codeInvalidRequest, "unknown button")
	}
	relCtx, cancel := releaseContext(ctx)
	defer cancel()
	if err := c.releaseButtonLocked(relCtx, canonical); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	delete(c.heldButtons, canonical)
	return nil
}

func (c *inputController) tapKeyLocked(ctx context.Context, key string) error {
	if err := c.keyDownLocked(ctx, key); err != nil {
		return err
	}
	return c.keyUpLocked(ctx, key)
}

// withModifiersLocked presses modifiers not already held, runs fn, and releases only the modifiers it pressed. On
// error it releases every held key and button so no modifier stays stuck.
func (c *inputController) withModifiersLocked(ctx context.Context, mods []string, fn func() error) error {
	var newly []string
	seen := map[string]bool{}
	for _, mod := range mods {
		mod = strings.TrimSpace(mod)
		if mod == "" || seen[mod] {
			continue
		}
		seen[mod] = true
		if c.heldKeys[mod] {
			continue
		}
		if err := c.backend.Key(ctx, mod, true); err != nil {
			c.safeReleaseLocked(ctx)
			return backendFailed(err)
		}
		c.heldKeys[mod] = true
		newly = append(newly, mod)
	}
	runErr := fn()
	var releaseErr error
	relCtx, cancel := releaseContext(ctx)
	for i := len(newly) - 1; i >= 0; i-- {
		mod := newly[i]
		if err := c.releaseKeyLocked(relCtx, mod); err != nil {
			if releaseErr == nil {
				releaseErr = err
			}
			continue
		}
		delete(c.heldKeys, mod)
	}
	cancel()
	if runErr != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(runErr)
	}
	if releaseErr != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(releaseErr)
	}
	return nil
}

func (c *inputController) moveLocked(ctx context.Context, x, y int) error {
	if err := c.backend.Move(ctx, x, y); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	return nil
}

func (c *inputController) typeTextLocked(ctx context.Context, text string) error {
	if err := c.backend.TypeText(ctx, text); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	return nil
}

func (c *inputController) scrollLocked(ctx context.Context, direction string, amount int) error {
	if err := c.backend.Scroll(ctx, direction, amount); err != nil {
		c.safeReleaseLocked(ctx)
		return backendFailed(err)
	}
	return nil
}

func parseKeyCombo(combo string) (mods []string, key string) {
	parts := strings.Split(combo, "+")
	if len(parts) == 1 {
		return nil, strings.TrimSpace(parts[0])
	}
	for i := 0; i < len(parts)-1; i++ {
		if p := strings.TrimSpace(parts[i]); p != "" {
			mods = append(mods, p)
		}
	}
	return mods, strings.TrimSpace(parts[len(parts)-1])
}

type elementLookup func(ref string) (proto.PersonaControlElement, bool)

func resolveCoordinates(act proto.PersonaControlAction, lookup elementLookup) (x, y int, ok bool, err error) {
	if ref := strings.TrimSpace(act.Ref); ref != "" {
		if lookup == nil {
			return 0, 0, false, actionErr(codeElementNotFound, "element not found: "+ref)
		}
		el, found := lookup(ref)
		if !found {
			return 0, 0, false, actionErr(codeElementNotFound, "element not found: "+ref)
		}
		x = el.X
		y = el.Y
		if el.Width > 0 {
			x += el.Width / 2
		}
		if el.Height > 0 {
			y += el.Height / 2
		}
		return x, y, true, nil
	}
	if act.HasAnyCoordinate() {
		return act.X, act.Y, true, nil
	}
	return 0, 0, false, nil
}

// execute runs one typed control action. The caller holds no controller lock. Any error releases every held key and
// button so a failed action never leaves sticky input behind.
func (c *inputController) execute(ctx context.Context, act proto.PersonaControlAction, lookup elementLookup) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		if err != nil {
			c.safeReleaseLocked(ctx)
		}
	}()

	switch act.Op {
	case "click", "double_click", "right_click", "focus":
		x, y, ok, err := resolveCoordinates(act, lookup)
		if err != nil {
			return err
		}
		if !ok {
			return actionErr(codeInvalidRequest, "action requires an element ref or coordinates")
		}
		button := "left"
		if act.Op == "right_click" {
			button = "right"
		}
		count := 1
		if act.Op == "double_click" {
			count = 2
		}
		return c.withModifiersLocked(ctx, act.Modifiers, func() error {
			if err := c.moveLocked(ctx, x, y); err != nil {
				return err
			}
			for i := 0; i < count; i++ {
				if err := c.buttonDownLocked(ctx, button); err != nil {
					return err
				}
				if err := c.buttonUpLocked(ctx, button); err != nil {
					return err
				}
			}
			return nil
		})

	case "fill":
		ref := strings.TrimSpace(act.Ref)
		if act.FillMode == proto.ControlFillModeSetValue {
			if ref == "" {
				return actionErr(codeInvalidRequest, "set_value requires an element ref")
			}
			if lookup == nil {
				return actionErr(codeElementNotFound, "element not found: "+ref)
			}
			el, found := lookup(ref)
			if !found {
				return actionErr(codeElementNotFound, "element not found: "+ref)
			}
			if !el.Settable {
				return actionErr(codeInvalidRequest, "set_value target is not settable")
			}
		}
		if ref != "" {
			x, y, ok, err := resolveCoordinates(act, lookup)
			if err != nil {
				return err
			}
			if ok {
				if err := c.moveLocked(ctx, x, y); err != nil {
					return err
				}
				if err := c.buttonDownLocked(ctx, "left"); err != nil {
					return err
				}
				if err := c.buttonUpLocked(ctx, "left"); err != nil {
					return err
				}
			}
		}
		if act.FillMode == proto.ControlFillModeSetValue {
			if err := c.withModifiersLocked(ctx, []string{"ctrl"}, func() error {
				return c.tapKeyLocked(ctx, "a")
			}); err != nil {
				return err
			}
			if act.Text == "" {
				return c.tapKeyLocked(ctx, "backspace")
			}
			return c.typeTextLocked(ctx, act.Text)
		}
		return c.typeTextLocked(ctx, act.Text)

	case "press":
		combo := strings.TrimSpace(act.Key)
		if combo == "" {
			return actionErr(codeInvalidRequest, "press requires a key")
		}
		mods, key := parseKeyCombo(combo)
		mods = append(mods, act.Modifiers...)
		if key == "" {
			return actionErr(codeInvalidRequest, "press requires a key")
		}
		return c.withModifiersLocked(ctx, mods, func() error {
			return c.tapKeyLocked(ctx, key)
		})

	case "scroll":
		direction := strings.ToLower(strings.TrimSpace(act.Direction))
		switch direction {
		case "up", "down", "left", "right":
		default:
			return actionErr(codeInvalidRequest, "scroll requires direction up, down, left or right")
		}
		amount := act.Amount
		if amount <= 0 {
			amount = 3
		}
		if amount > 50 {
			amount = 50
		}
		x, y, hasCoords, err := resolveCoordinates(act, lookup)
		if err != nil {
			return err
		}
		return c.withModifiersLocked(ctx, act.Modifiers, func() error {
			if hasCoords {
				if err := c.moveLocked(ctx, x, y); err != nil {
					return err
				}
			}
			return c.scrollLocked(ctx, direction, amount)
		})

	case "key_down":
		key := strings.TrimSpace(act.Key)
		if key == "" && len(act.Modifiers) > 0 {
			key = strings.TrimSpace(act.Modifiers[0])
		}
		if key == "" {
			return actionErr(codeInvalidRequest, "key_down requires a key")
		}
		if err := c.keyDownLocked(ctx, key); err != nil {
			return err
		}
		for _, mod := range act.Modifiers {
			if strings.TrimSpace(mod) == key {
				continue
			}
			if err := c.keyDownLocked(ctx, mod); err != nil {
				return err
			}
		}
		return nil

	case "key_up":
		key := strings.TrimSpace(act.Key)
		if key == "" && len(act.Modifiers) > 0 {
			key = strings.TrimSpace(act.Modifiers[0])
		}
		if key == "" {
			return actionErr(codeInvalidRequest, "key_up requires a key")
		}
		if err := c.keyUpLocked(ctx, key); err != nil {
			return err
		}
		for _, mod := range act.Modifiers {
			if strings.TrimSpace(mod) == key {
				continue
			}
			if err := c.keyUpLocked(ctx, mod); err != nil {
				return err
			}
		}
		return nil

	case "button_down", "mouse_down":
		button, ok := canonicalButton(act.Button)
		if !ok {
			return actionErr(codeInvalidRequest, "unknown button")
		}
		x, y, hasCoords, err := resolveCoordinates(act, lookup)
		if err != nil {
			return err
		}
		return c.withModifiersLocked(ctx, act.Modifiers, func() error {
			if hasCoords {
				if err := c.moveLocked(ctx, x, y); err != nil {
					return err
				}
			}
			return c.buttonDownLocked(ctx, button)
		})

	case "button_up", "mouse_up":
		return c.buttonUpLocked(ctx, act.Button)

	case "release_keys":
		for _, mod := range act.Modifiers {
			if err := c.keyUpLocked(ctx, mod); err != nil {
				return err
			}
		}
		if strings.TrimSpace(act.Button) != "" {
			return c.buttonUpLocked(ctx, act.Button)
		}
		return nil

	case "wait":
		return nil

	default:
		return actionErr(codeInvalidRequest, "unknown action op "+act.Op)
	}
}

// Win32 SendInput constants, input type identifiers and the non-zero dwExtraInfo marker tagged on every injected
// event. The marker lets the low-level human-input hooks ignore events this backend synthesized.
const (
	winInputMouse    = 0
	winInputKeyboard = 1

	winMouseEventMove        = 0x0001
	winMouseEventLeftDown    = 0x0002
	winMouseEventLeftUp      = 0x0004
	winMouseEventRightDown   = 0x0008
	winMouseEventRightUp     = 0x0010
	winMouseEventMiddleDown  = 0x0020
	winMouseEventMiddleUp    = 0x0040
	winMouseEventWheel       = 0x0800
	winMouseEventHWheel      = 0x01000
	winMouseEventVirtualDesk = 0x4000
	winMouseEventAbsolute    = 0x8000

	winKeyEventExtendedKey = 0x0001
	winKeyEventKeyUp       = 0x0002
	winKeyEventUnicode     = 0x0004

	winInputExtraInfo uintptr = 0x50455253 // "PERS"
	winWheelDelta             = 120
	winVirtualAxisMax         = 65535
)

// winMouseInput mirrors Win32 MOUSEINPUT. On a 64-bit target the pointer-aligned dwExtraInfo field follows four
// DWORDs and one DWORD of padding, giving 32 bytes.
type winMouseInput struct {
	Dx        int32
	Dy        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	_         uint32
	ExtraInfo uintptr
}

// winKeyboardInput mirrors Win32 KEYBDINPUT. On a 64-bit target dwExtraInfo follows the four DWORDs and one DWORD
// of padding, giving 24 bytes.
type winKeyboardInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	_         uint32
	ExtraInfo uintptr
}

// winInput mirrors the 64-bit Win32 INPUT union used by SendInput. Its total size is 40 bytes: a 4-byte type,
// 4 bytes of alignment padding and the 32-byte mouse union member.
type winInput struct {
	Type  uint32
	_     uint32
	Mouse winMouseInput
}

// virtualScreen is the DPI-aware virtual desktop bounds returned by GetSystemMetrics(SM_*VIRTUALSCREEN).
type virtualScreen struct {
	X      int
	Y      int
	Width  int
	Height int
}

// normalizeAbsoluteMouse converts virtual-screen pixel coordinates into the 0..65535 absolute range required by
// MOUSEEVENTF_ABSOLUTE with MOUSEEVENTF_VIRTUALDESK. A zero or negative width or height fails closed.
func normalizeAbsoluteMouse(x, y int, screen virtualScreen) (int, int, bool) {
	if screen.Width <= 0 || screen.Height <= 0 {
		return 0, 0, false
	}
	maxX := screen.Width - 1
	if maxX <= 0 {
		maxX = 1
	}
	maxY := screen.Height - 1
	if maxY <= 0 {
		maxY = 1
	}
	nx := int(int64(x-screen.X) * int64(winVirtualAxisMax) / int64(maxX))
	ny := int(int64(y-screen.Y) * int64(winVirtualAxisMax) / int64(maxY))
	return clampInt(nx, 0, winVirtualAxisMax), clampInt(ny, 0, winVirtualAxisMax), true
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

// keyStroke is one mapped Windows virtual key and whether it is an extended key that needs KEYEVENTF_EXTENDEDKEY.
type keyStroke struct {
	VK       uint16
	Extended bool
}

// winRect mirrors Win32 RECT in physical screen pixels.
type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// controlWindowFromWinRect converts a Win32 window rectangle into the protocol window geometry. Windows uses one
// DPI-aware physical-pixel coordinate space for GetWindowRect, UI Automation bounds and SendInput virtual-screen
// normalization, so the reported point geometry is in those same physical pixels with Scale 1. This keeps hub
// window-local coordinate translation and grounding frame mapping consistent on scaled displays.
func controlWindowFromWinRect(rect winRect) *proto.PersonaControlWindow {
	width := rect.Right - rect.Left
	height := rect.Bottom - rect.Top
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	return &proto.PersonaControlWindow{
		X:      float64(rect.Left),
		Y:      float64(rect.Top),
		Width:  float64(width),
		Height: float64(height),
		Scale:  1,
	}
}

// newMouseInput builds one tagged mouse INPUT event.
func newMouseInput(dx, dy int, mouseData, flags uint32) winInput {
	return winInput{
		Type: winInputMouse,
		Mouse: winMouseInput{
			Dx:        int32(dx),
			Dy:        int32(dy),
			MouseData: mouseData,
			Flags:     flags,
			ExtraInfo: winInputExtraInfo,
		},
	}
}

// newKeyInput builds one tagged keyboard INPUT event, overlaying the keyboard union member onto the input buffer.
func newKeyInput(vk, scan uint16, flags uint32) winInput {
	in := winInput{Type: winInputKeyboard}
	kb := (*winKeyboardInput)(unsafe.Pointer(&in.Mouse))
	kb.Vk = vk
	kb.Scan = scan
	kb.Flags = flags
	kb.ExtraInfo = winInputExtraInfo
	return in
}

var winNamedKeys = map[string]keyStroke{
	"ctrl":         {VK: 0x11},
	"control":      {VK: 0x11},
	"shift":        {VK: 0x10},
	"alt":          {VK: 0x12},
	"option":       {VK: 0x12},
	"win":          {VK: 0x5B, Extended: true},
	"meta":         {VK: 0x5B, Extended: true},
	"cmd":          {VK: 0x5B, Extended: true},
	"command":      {VK: 0x5B, Extended: true},
	"super":        {VK: 0x5B, Extended: true},
	"lwin":         {VK: 0x5B, Extended: true},
	"rwin":         {VK: 0x5C, Extended: true},
	"return":       {VK: 0x0D},
	"enter":        {VK: 0x0D},
	"tab":          {VK: 0x09},
	"escape":       {VK: 0x1B},
	"esc":          {VK: 0x1B},
	"backspace":    {VK: 0x08},
	"back_space":   {VK: 0x08},
	"delete":       {VK: 0x2E, Extended: true},
	"del":          {VK: 0x2E, Extended: true},
	"insert":       {VK: 0x2D, Extended: true},
	"ins":          {VK: 0x2D, Extended: true},
	"space":        {VK: 0x20},
	"spacebar":     {VK: 0x20},
	"up":           {VK: 0x26, Extended: true},
	"arrowup":      {VK: 0x26, Extended: true},
	"arrow_up":     {VK: 0x26, Extended: true},
	"down":         {VK: 0x28, Extended: true},
	"arrowdown":    {VK: 0x28, Extended: true},
	"arrow_down":   {VK: 0x28, Extended: true},
	"left":         {VK: 0x25, Extended: true},
	"arrowleft":    {VK: 0x25, Extended: true},
	"arrow_left":   {VK: 0x25, Extended: true},
	"right":        {VK: 0x27, Extended: true},
	"arrowright":   {VK: 0x27, Extended: true},
	"arrow_right":  {VK: 0x27, Extended: true},
	"home":         {VK: 0x24, Extended: true},
	"end":          {VK: 0x23, Extended: true},
	"pageup":       {VK: 0x21, Extended: true},
	"page_up":      {VK: 0x21, Extended: true},
	"prior":        {VK: 0x21, Extended: true},
	"pagedown":     {VK: 0x22, Extended: true},
	"page_down":    {VK: 0x22, Extended: true},
	"next":         {VK: 0x22, Extended: true},
	"capslock":     {VK: 0x14},
	"caps_lock":    {VK: 0x14},
	"numlock":      {VK: 0x90, Extended: true},
	"num_lock":     {VK: 0x90, Extended: true},
	"scrolllock":   {VK: 0x91},
	"scroll_lock":  {VK: 0x91},
	"printscreen":  {VK: 0x2C, Extended: true},
	"print_screen": {VK: 0x2C, Extended: true},
	"snapshot":     {VK: 0x2C, Extended: true},
	"pause":        {VK: 0x13},
	"apps":         {VK: 0x5D, Extended: true},
	"contextmenu":  {VK: 0x5D, Extended: true},
	"menu":         {VK: 0x5D, Extended: true},
	"f1":           {VK: 0x70},
	"f2":           {VK: 0x71},
	"f3":           {VK: 0x72},
	"f4":           {VK: 0x73},
	"f5":           {VK: 0x74},
	"f6":           {VK: 0x75},
	"f7":           {VK: 0x76},
	"f8":           {VK: 0x77},
	"f9":           {VK: 0x78},
	"f10":          {VK: 0x79},
	"f11":          {VK: 0x7A},
	"f12":          {VK: 0x7B},
}

var winPunctuationKeys = map[rune]uint16{
	'`':  0xC0,
	'-':  0xBD,
	'=':  0xBB,
	'[':  0xDB,
	']':  0xDD,
	'\\': 0xDC,
	';':  0xBA,
	'\'': 0xDE,
	',':  0xBC,
	'.':  0xBE,
	'/':  0xBF,
}

// keyMapping maps a persona_native key name to a Windows virtual key and extended-key flag.
func keyMapping(name string) (keyStroke, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return keyStroke{}, false
	}
	if ks, ok := winNamedKeys[lower]; ok {
		return ks, true
	}
	runes := []rune(lower)
	if len(runes) != 1 {
		return keyStroke{}, false
	}
	r := runes[0]
	switch {
	case r >= 'a' && r <= 'z':
		return keyStroke{VK: uint16(r-'a') + 0x41}, true
	case r >= '0' && r <= '9':
		return keyStroke{VK: uint16(r)}, true
	default:
		if vk, ok := winPunctuationKeys[r]; ok {
			return keyStroke{VK: vk}, true
		}
		return keyStroke{}, false
	}
}
