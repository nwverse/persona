package voice

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
)

// The tool inputs classifyCallApproval lets a spoken answer approve: every key of the input is read, and a key the hub
// does not know keeps the request on screen, so a field the read-back does not name cannot change what runs or reads.

// What one key of a read-only tool's input holds.
const (
	readInputUnknown = iota // a key the hub does not know: it may name a file
	readInputPath           // a file or directory: inside the workspace, no dot-prefixed segment
	readInputGlob           // a glob of names: inside the workspace, naming no hidden file (globNamesHidden)
	readInputRegex          // Grep's pattern, a regular expression: only the outside-the-workspace checks
	readInputOption         // a flag, a count or a mode: names no file
)

// maxGlobExpansions bounds the brace expansions globNamesHidden checks; a glob with more stays on screen.
const maxGlobExpansions = 64

// readOnlyInputKey says what key of a read-only tool's input holds: the keys of Claude Code's Read, Grep, Glob and LS,
// and opencode's filePath and include, compared in lower case without "_".
func readOnlyInputKey(tool, key string) int {
	switch strings.ReplaceAll(strings.ToLower(key), "_", "") {
	case "filepath", "path", "notebookpath":
		return readInputPath
	case "glob", "include":
		return readInputGlob
	case "pattern":
		if tool == "grep" {
			return readInputRegex
		}
		return readInputGlob
	case "type", "outputmode", "-i", "-n", "-a", "-b", "-c", "context", "multiline", "headlimit", "offset", "limit", "pages":
		return readInputOption
	default:
		return readInputUnknown
	}
}

// isSafeReadOnlyToolInput ensures read-only tools (Read, Grep, Glob, LS) stay inside cwd, never traverse outside via a
// glob or pattern (L-6), and never name a hidden file such as .env or .git/config, whichever key holds it: every path
// key is checked, not only the first ({"file_path":"README.md","path":".env"}), and an input that is not an object or
// has a key readOnlyInputKey does not know is not safe. tool is the lower-case tool name: Grep's pattern is a regular
// expression, not a path, so only the outside-the-workspace checks see it.
func isSafeReadOnlyToolInput(cwd, tool string, raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return false
	}
	for key, val := range input {
		kind := readOnlyInputKey(tool, key)
		switch kind {
		case readInputUnknown:
			return false
		case readInputOption:
			if !jsonScalar(val) {
				return false
			}
			continue
		}
		var s string
		if json.Unmarshal(val, &s) != nil {
			return false
		}
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if kind == readInputPath {
			if !pathWithinWorkspace(cwd, s) || hasDotSegment(cwd, s) {
				return false
			}
			continue
		}
		if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || filepath.IsAbs(s) ||
			strings.Contains(s, "..") || strings.ContainsRune(s, '\x00') {
			return false
		}
		if kind == readInputGlob && globNamesHidden(s) {
			return false
		}
	}
	return true
}

// jsonScalar: raw is a string, number, boolean or null, not an object or array.
func jsonScalar(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] != '{' && raw[0] != '['
}

// globNamesHidden reports whether a glob may name a hidden (dot-prefixed) file or directory, failing closed. Braces are
// expanded first ("{,}.env" is ".env", "**/*.{ts,tsx}" is "**/*.ts" and "**/*.tsx"), and a segment of an expansion
// counts when it starts with a dot (".env", "**/.env*", ".git/**"; "." alone is the current directory, and ".." is
// refused before this) or uses what the hub would have to evaluate the way the matcher does: a character class other
// than letters, digits and ranges within a-z, A-Z or 0-9 ("[.]env", "*[.]env", "[].]env", "[,-0]env", "[^a-z]env"), an
// escape ("\.env"), negation or extended-glob syntax ("[!a-z]env", "@(.env)"), or braces it cannot expand (nested,
// unbalanced, more than maxGlobExpansions alternatives).
//
// Wildcards do not count: "*" and "?" match a leading dot only as they match any character ("*.go"). A search with no
// glob reaches hidden files as well when the runtime includes them (Claude Code's Grep and Glob do), so this keeps on
// screen a request that names a hidden file, not every search that could reach one.
func globNamesHidden(pattern string) bool {
	if strings.ContainsAny(pattern, `\!()|`) {
		return true
	}
	expansions, ok := expandGlobBraces(pattern)
	if !ok {
		return true
	}
	for _, p := range expansions {
		for _, seg := range strings.Split(p, "/") {
			if globSegmentHidden(seg) {
				return true
			}
		}
	}
	return false
}

// expandGlobBraces expands a glob's brace alternatives, which may hold "/" and may be empty; false when a brace is
// unbalanced or nested (ripgrep refuses nested ones) or the expansions pass maxGlobExpansions.
func expandGlobBraces(pattern string) ([]string, bool) {
	open, closing := strings.IndexByte(pattern, '{'), strings.IndexByte(pattern, '}')
	if open < 0 {
		return []string{pattern}, closing < 0
	}
	if closing < open || strings.IndexByte(pattern[open+1:closing], '{') >= 0 {
		return nil, false
	}
	rests, ok := expandGlobBraces(pattern[closing+1:])
	if !ok {
		return nil, false
	}
	var out []string
	for _, alt := range strings.Split(pattern[open+1:closing], ",") {
		for _, rest := range rests {
			if len(out) == maxGlobExpansions {
				return nil, false
			}
			out = append(out, pattern[:open]+alt+rest)
		}
	}
	return out, true
}

// globSegmentHidden: one segment of a brace-free glob may match a dot-prefixed name (globNamesHidden).
func globSegmentHidden(seg string) bool {
	if seg == "" || seg == "." || seg == "**" {
		return false
	}
	if strings.HasPrefix(seg, ".") {
		return true
	}
	for i := 0; i < len(seg); i++ {
		switch seg[i] {
		case '[':
			end := strings.IndexByte(seg[i+1:], ']')
			if end < 0 || !plainGlobClass(seg[i+1:i+1+end]) {
				return true
			}
			i += 1 + end
		case ']', '{', '}':
			return true
		}
	}
	return false
}

// plainGlobClass: the inside of a character class is letters, digits and ranges within a-z, A-Z or 0-9 ("a-z0-9"),
// which never match a dot; a leading "^" (negation), "]" or any other character is not plain.
func plainGlobClass(class string) bool {
	if class == "" {
		return false
	}
	for i := 0; i < len(class); i++ {
		lo := class[i]
		if asciiAlnumRun(lo) == 0 {
			return false
		}
		if i+2 < len(class) && class[i+1] == '-' {
			hi := class[i+2]
			if asciiAlnumRun(hi) != asciiAlnumRun(lo) || hi < lo {
				return false
			}
			i += 2
		}
	}
	return true
}

// asciiAlnumRun: 1 for a-z, 2 for A-Z, 3 for 0-9, 0 for any other byte.
func asciiAlnumRun(c byte) int {
	switch {
	case c >= 'a' && c <= 'z':
		return 1
	case c >= 'A' && c <= 'Z':
		return 2
	case c >= '0' && c <= '9':
		return 3
	default:
		return 0
	}
}

// shellToolCommand is the one command a shell permission's input runs, and false when the input could make it run
// anything else or anywhere else than the read-back says: an input that is not an object, both "command" and "cmd" (a
// runtime may run the one the read-back does not name), a working directory other than the session's (cwd), an
// environment, or any key other than a description, a timeout or running in the background.
func shellToolCommand(cwd string, raw json.RawMessage) (string, bool) {
	var input map[string]json.RawMessage
	if json.Unmarshal(raw, &input) != nil {
		return "", false
	}
	command, commands := "", 0
	for key, val := range input {
		switch strings.ReplaceAll(strings.ToLower(key), "_", "") {
		case "command", "cmd":
			commands++
			if json.Unmarshal(val, &command) != nil {
				return "", false
			}
		case "cwd", "workdir", "workingdirectory":
			var dir string
			if json.Unmarshal(val, &dir) != nil {
				return "", false
			}
			if dir = strings.TrimSpace(dir); dir != "" && (cwd == "" || filepath.Clean(dir) != filepath.Clean(cwd)) {
				return "", false
			}
		case "description", "timeout", "timeoutms", "runinbackground":
			if !jsonScalar(val) {
				return "", false
			}
		default:
			return "", false
		}
	}
	return strings.TrimSpace(command), commands == 1
}
