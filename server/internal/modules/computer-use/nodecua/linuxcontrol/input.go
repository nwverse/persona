package linuxcontrol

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

	"github.com/nwverse/persona/server/internal/proto"
)

// inputBackend is the low-level input executor: XDG Desktop Portal RemoteDesktop on Wayland or xdotool on X11.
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
		if ref := strings.TrimSpace(act.Ref); ref != "" {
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
