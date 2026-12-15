package shellread

import (
	"github.com/nwverse/persona/server/internal/lazyre"
	"strings"
)

var (
	gwCmdNameRe = lazyre.New(`^[A-Za-z0-9._-]+$`)
	gwPsColsRe  = lazyre.New(`^[A-Za-z0-9_,=%:-]+$`)
	gwPsPIDsRe  = lazyre.New(`^[0-9]+(?:,[0-9]+)*$`)
)

func isCommandLookupFlag(word string) (lookup, valid bool) {
	if !strings.HasPrefix(word, "-") || len(word) < 2 || strings.HasPrefix(word, "--") {
		return false, false
	}
	for i := 1; i < len(word); i++ {
		switch word[i] {
		case 'p':
		case 'v', 'V':
			lookup = true
		default:
			return false, false
		}
	}
	return lookup, true
}

func proveWhichArgs(args []string) bool {
	if len(args) == 0 || len(args) > 16 {
		return false
	}
	seenName := false
	for _, a := range args {
		if a == "-a" && !seenName {
			continue
		}
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
		seenName = true
	}
	return seenName
}

func proveCommandVArgs(args []string) bool {
	if len(args) < 2 {
		return false
	}
	i := 0
	lookup := false
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		isLookup, valid := isCommandLookupFlag(a)
		if !valid {
			return false
		}
		lookup = lookup || isLookup
		i++
	}
	names := args[i:]
	if !lookup || len(names) == 0 || len(names) > 16 {
		return false
	}
	for _, a := range names {
		if strings.HasPrefix(a, "-") || !gwCmdNameRe.MatchString(a) {
			return false
		}
	}
	return true
}

func provePsArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "aux", "ax", "-ef", "-e", "-f", "-A", "--no-headers":
			continue
		case "-o":
			if i+1 >= len(args) || !gwPsColsRe.MatchString(args[i+1]) {
				return false
			}
			i++
		case "-p":
			if i+1 >= len(args) || !gwPsPIDsRe.MatchString(args[i+1]) {
				return false
			}
			i++
		default:
			if val, ok := strings.CutPrefix(a, "-o"); ok && val != "" && gwPsColsRe.MatchString(val) {
				continue
			}
			if val, ok := strings.CutPrefix(a, "-p"); ok && val != "" && gwPsPIDsRe.MatchString(val) {
				continue
			}
			// Reject BSD `e` (environment dump, e.g., `ps auxe`, `ps eww`, `ps e`) and all other unknown flags.
			return false
		}
	}
	return true
}

var (
	gwJqSafeIdentRe  = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	gwJqSafeBuiltins = map[string]bool{
		"keys": true, "keys_unsorted": true, "length": true, "type": true,
		"values": true, "empty": true, "first": true, "last": true,
		"reverse": true, "sort": true, "unique": true, "add": true,
		"min": true, "max": true, "tonumber": true, "tostring": true,
		"not": true, "ascii_downcase": true, "ascii_upcase": true,
		"flatten": true, "to_entries": true, "from_entries": true,
	}
)

// stdinJq permits jq ONLY as a pure stdin filter with safe output
// formatting flags (no -n/--null-input, no -L/--library-path, no file flags),
// zero file operands, and a strictly allowlisted read-only filter expression.
func stdinJq(args []string) bool {
	// Deliberately excludes -n/--null-input, -L/--library-path, -f/--from-file,
	// --rawfile, --slurpfile, --argfile, --arg, --argjson.
	const shortBool = "rceSMas"
	afterEnd := false
	filterSeen := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "--") {
			switch a {
			case "--raw-output", "--compact-output", "--exit-status", "--sort-keys",
				"--monochrome-output", "--ascii-output", "--slurp":
				continue
			default:
				return false
			}
		}
		if !afterEnd && !filterSeen && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortBool, rune(a[j])) {
					return false
				}
			}
			continue
		}
		if !filterSeen {
			if !isSafeJqFilterExpr(a) {
				return false
			}
			filterSeen = true
			continue
		}
		// Any positional argument after the filter is a file operand: rejected for Tier 0.
		return false
	}
	return filterSeen
}

// isSafeJqFilterExpr enforces a strict allowlisted pure read-only jq subset
// (field/index traversal and pure read-only builtins separated by `|`).
// Rejects all module imports/includes (with or without whitespace), quotes,
// semicolons, `::`, `$` variables, and unsafe builtins.
func isSafeJqFilterExpr(expr string) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" || len(expr) > 256 {
		return false
	}
	// Reject quotes, semicolons, module separators, variables, escapes, control chars.
	if strings.ContainsAny(expr, `"'`+";$\\`\n\r\x00") || strings.Contains(expr, "::") {
		return false
	}
	// Every stage must be either an allowlisted pure read-only builtin or a strict
	// `.field` / `[index]` JSON path (where identifiers after `.` are object keys,
	// not jq builtin calls such as `env`, `error`, `debug`, or `input`).
	for _, stage := range strings.Split(expr, "|") {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			return false
		}
		if gwJqSafeBuiltins[stage] {
			continue
		}
		if !isSafeJqFieldPath(stage) {
			return false
		}
	}
	return true
}

// isSafeJqFieldPath accepts pure JSON path projections such as `.`, `.name`,
// `.data.id`, `.items[]`, `.items[0].name`, `.a?.b`.
func isSafeJqFieldPath(s string) bool {
	if s == "." {
		return true
	}
	if !strings.HasPrefix(s, ".") {
		return false
	}
	i := 0
	for i < len(s) {
		switch s[i] {
		case '.':
			i++
			if i == len(s) {
				return false
			}
			if s[i] == '[' {
				continue
			}
			start := i
			for i < len(s) && ((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= '0' && s[i] <= '9') || s[i] == '_') {
				i++
			}
			if i == start || !gwJqSafeIdentRe.MatchString(s[start:i]) {
				return false
			}
		case '[':
			i++
			if i < len(s) && s[i] == ']' {
				i++
			} else {
				start := i
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				if i == start || i >= len(s) || s[i] != ']' {
					return false
				}
				i++
			}
		case '?':
			i++
		default:
			return false
		}
	}
	return true
}

func CommandLookup(w []string) bool {
	if len(w) < 2 {
		return false
	}
	switch w[0] {
	case "which", "type":
		return proveWhichArgs(w[1:])
	case "command":
		return proveCommandVArgs(w[1:])
	}
	return false
}
func ProcessQuery(w []string) bool {
	return len(w) > 0 && (w[0] == "ps" && provePsArgs(w[1:]) || w[0] == "docker" && len(w) > 1 && w[1] == "ps" && ContainerQuery(w))
}
func YqQuery(w []string) bool {
	if len(w) < 2 || w[0] != "yq" {
		return false
	}
	a := w[1:]
	if a[0] == "eval" || a[0] == "e" {
		a = a[1:]
	}
	return len(a) == 1 && strings.HasPrefix(a[0], ".") && isSafeJqFilterExpr(a[0])
}
func ContainerQuery(w []string) bool {
	if len(w) < 2 || w[0] != "docker" {
		return false
	}
	if w[1] == "network" || w[1] == "volume" {
		return len(w) == 3 && w[2] == "ls"
	}
	if w[1] == "compose" {
		return len(w) == 3 && w[2] == "ps"
	}
	switch w[1] {
	case "ps", "images", "logs", "inspect", "version", "info", "stats":
	default:
		return false
	}
	for _, a := range w[2:] {
		switch a {
		case "-a", "--all", "-q", "--quiet", "--no-trunc", "--no-stream", "--tail", "--since", "--format":
			continue
		}
		if strings.HasPrefix(a, "--tail=") && digits(a[7:]) {
			continue
		}
		if !BareName(a) && !(strings.HasPrefix(a, "{{.") && strings.HasSuffix(a, "}}")) {
			return false
		}
	}
	return true
}
func KubeQuery(w []string) bool {
	if len(w) < 2 || w[0] != "kubectl" {
		return false
	}
	switch w[1] {
	case "get", "describe", "logs", "explain", "version", "top", "api-resources":
	default:
		return false
	}
	for _, a := range w[2:] {
		for _, part := range strings.FieldsFunc(strings.ToLower(a), func(r rune) bool { return strings.ContainsRune(",./=:", r) }) {
			if part == "secret" || part == "secrets" || part == "sec" {
				return false
			}
		}
		if strings.HasPrefix(a, "-") {
			k, _, _ := strings.Cut(a, "=")
			switch k {
			case "-A", "--all-namespaces", "-n", "--namespace", "-o", "--output", "--tail", "--since", "--client", "--no-headers", "-l", "--selector", "-c", "--container":
			default:
				return false
			}
		}
		if strings.Contains(a, "template") || strings.Contains(a, "file") || strings.Contains(a, "..") {
			return false
		}
	}
	return true
}

var lsofFlag = lazyre.New("^(-[nPiU]+|-i(TCP|UDP)?(:[0-9]+)?|-sTCP:LISTEN|-p[0-9]+)$")

func LsofQuery(w []string) bool {
	if len(w) < 1 || w[0] != "lsof" {
		return false
	}
	for i := 1; i < len(w); i++ {
		if w[i] == "-p" && i+1 < len(w) && digits(w[i+1]) {
			i++
			continue
		}
		if !lsofFlag.MatchString(w[i]) {
			return false
		}
	}
	return true
}

var treeFlag = lazyre.New("^-[adfspugDhxNCncrQvq]+$")

func TreeReads(w []string) bool {
	if len(w) == 0 || w[0] != "tree" {
		return false
	}
	for i := 1; i < len(w); i++ {
		if w[i] == "-L" && i+1 < len(w) && digits(w[i+1]) {
			i++
			continue
		}
		if strings.HasPrefix(w[i], "-") && !treeFlag.MatchString(w[i]) {
			return false
		}
	}
	return true
}
