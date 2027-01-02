package demo

import (
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// key is one key of a combination, as the DevTools protocol wants it.
type key struct {
	Label    string
	Key      string
	Code     string
	VK       int
	Text     string
	Modifier int // Alt 1, Ctrl 2, Meta 4, Shift 8
}

var namedKeys = map[string]key{
	"enter": {"Enter", "Enter", "Enter", 13, "\r", 0}, "tab": {"Tab", "Tab", "Tab", 9, "", 0},
	"escape": {"Esc", "Escape", "Escape", 27, "", 0}, "esc": {"Esc", "Escape", "Escape", 27, "", 0},
	"backspace": {"Backspace", "Backspace", "Backspace", 8, "", 0}, "delete": {"Delete", "Delete", "Delete", 46, "", 0},
	"space": {"Space", " ", "Space", 32, " ", 0}, "home": {"Home", "Home", "Home", 36, "", 0},
	"end": {"End", "End", "End", 35, "", 0}, "pageup": {"PageUp", "PageUp", "PageUp", 33, "", 0},
	"pagedown": {"PageDown", "PageDown", "PageDown", 34, "", 0}, "up": {"Up", "ArrowUp", "ArrowUp", 38, "", 0},
	"down": {"Down", "ArrowDown", "ArrowDown", 40, "", 0}, "left": {"Left", "ArrowLeft", "ArrowLeft", 37, "", 0},
	"right": {"Right", "ArrowRight", "ArrowRight", 39, "", 0},
}

var modifierKeys = map[string]key{
	"ctrl": {"Ctrl", "Control", "ControlLeft", 17, "", 2}, "shift": {"Shift", "Shift", "ShiftLeft", 16, "", 8},
	"alt": {"Alt", "Alt", "AltLeft", 18, "", 1}, "cmd": {"Cmd", "Meta", "MetaLeft", 91, "", 4},
}

// parseKeys reads "Enter", "Ctrl+K" or "Mod+Enter" (Mod is Cmd on a Mac and Ctrl elsewhere).
func parseKeys(s string) ([]key, error) {
	parts := strings.Split(s, "+")
	var out []key
	for i, p := range parts {
		name := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p), "Arrow"))
		if name == "mod" {
			name = "ctrl"
			if runtime.GOOS == "darwin" {
				name = "cmd"
			}
		}
		if i < len(parts)-1 {
			k, ok := modifierKeys[name]
			if !ok {
				return nil, fail(exitScript, "script_invalid", "press 里不认识的组合键：%s", quote(p, 40))
			}
			out = append(out, k)
			continue
		}
		if k, ok := namedKeys[name]; ok {
			out = append(out, k)
			continue
		}
		r, n := utf8.DecodeRuneInString(name)
		if n == 0 || n != len(name) || r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '/') {
			return nil, fail(exitScript, "script_invalid", "press 里不认识的键：%s", quote(p, 40))
		}
		up := strings.ToUpper(name)
		k := key{Label: up, Key: name, Code: "Key" + up, VK: int(up[0]), Text: name}
		if unicode.IsDigit(r) {
			k.Code = "Digit" + up
		} else if r == '/' {
			k.Code, k.VK = "Slash", 191
		}
		out = append(out, k)
	}
	return out, nil
}
