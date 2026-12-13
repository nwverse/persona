package readonlycmd

import (
	"os"
	"path/filepath"
	"strings"
)

// Only exact, standalone queries on known tools. Git topic help can launch
// an external viewer, so it is deliberately outside this grammar.
func metadataOnly(words []string) bool {
	if len(words) != 2 {
		return false
	}
	switch words[0] {
	case "git":
		if words[1] == "version" {
			return true
		}
	case "gh", "rg", "grep", "egrep", "fgrep", "find", "ls", "cat", "head", "tail", "wc":
	default:
		return false
	}
	return words[1] == "--version" || words[1] == "--help"
}

// Browsing has the reach of Read, while retaining the shell credential
// restrictions on both the spelling and the physical target. Git and
// commands with output operands keep their separate workspace checks.
func (policy scope) readPath(arg, cwd string) bool {
	if policy == workspaceCard {
		return safeReadonlyPath(arg, cwd)
	}
	if strings.HasPrefix(arg, "~") || hasWindowsDrivePrefix(arg) || isUnsafeCrossOSOrUNCPath(arg) || arg == "" || strings.ContainsRune(arg, '\\') {
		return false
	}
	target := arg
	if !filepath.IsAbs(arg) {
		if !filepath.IsAbs(cwd) {
			return safeReadonlyPath(arg, cwd)
		}
		target = cwd + string(filepath.Separator) + arg
	}
	if !validPathSyntax(filepath.Clean(target), cwd) || readonlyGuardedTarget(arg, cwd) {
		return false
	}
	physical, err := filepath.EvalSymlinks(target)
	if err != nil {
		// Missing operands cannot be read. Never fall back to a lexical
		// interpretation of parent traversal through a missing component.
		return os.IsNotExist(err) && validPathSyntax(arg, cwd)
	}
	return !readonlyGuardedDir(physical)
}

// Parse a small common BSD/GNU find grammar. Unknown actions, output files,
// follow modes and execution predicates never become path operands.
func safeFind(args []string, cwd string) bool {
	if !nodeDispatch.readPath(".", cwd) {
		return false
	}
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] == "!" || args[0] == "(" || args[0] == ")" || !nodeDispatch.readPath(args[0], cwd) {
			return false
		}
		args = args[1:]
	}
	for len(args) > 0 {
		switch args[0] {
		case "-print", "-print0", "-empty", "-a", "-o", "!", "(", ")":
		case "-name", "-iname", "-path", "-ipath", "-type", "-mindepth", "-maxdepth":
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return false
			}
			args = args[1:]
		default:
			return false
		}
		args = args[1:]
	}
	return true
}
