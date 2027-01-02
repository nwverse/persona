package cursor

import (
	"path/filepath"
	"strings"
)

// cursorTestReadonlyPolicy is the explicit test replacement for the former package-level probe callbacks. It has no
// function fields: each test selects the command set and path boundary it needs.
type cursorTestReadonlyPolicy struct {
	allowAllPaths bool
	sshDir        string
	commands      string
}

func (p *cursorTestReadonlyPolicy) PathAllowed(_, arg, baseCwd string, _ bool) bool {
	if p.allowAllPaths {
		return true
	}
	if p.sshDir == "" {
		return false
	}
	raw := arg
	if !filepath.IsAbs(raw) {
		if baseCwd == "" {
			return false
		}
		raw = filepath.Join(baseCwd, raw)
	}
	clean := filepath.Clean(raw)
	if clean == p.sshDir || strings.HasPrefix(clean, p.sshDir+string(filepath.Separator)) {
		return false
	}
	if resolved, ok := resolveCursorContainmentPath(raw); ok {
		if resolved == p.sshDir || strings.HasPrefix(resolved, p.sshDir+string(filepath.Separator)) {
			return false
		}
	}
	return true
}

func (p *cursorTestReadonlyPolicy) LocalBashAllowed(_, _, _, _ string) bool { return false }

func (p *cursorTestReadonlyPolicy) LocalCommandAllowed(_, name string, args []string, baseCwd string, _ bool) bool {
	switch p.commands {
	case "readonly-rules":
		switch name {
		case "pwd", "ls", "cat":
			return true
		case "git":
			return len(args) > 0 && (args[0] == "status" || args[0] == "log" || args[0] == "branch")
		default:
			return false
		}
	case "symlink-workspace":
		return name == "pwd" || (name == "git" && len(args) > 0 && args[0] == "status")
	case "realistic":
		switch name {
		case "pwd", "true", "false":
			return len(args) == 0
		case "git":
			return len(args) > 0 && (args[0] == "status" || args[0] == "log")
		case "cat":
			if len(args) == 0 {
				return false
			}
			for _, a := range args {
				if strings.HasPrefix(a, "-") || !p.PathAllowed("", a, baseCwd, false) {
					return false
				}
			}
			return true
		default:
			return false
		}
	default:
		return false
	}
}
