package shellread

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"mvdan.cc/sh/v3/syntax"
)

// This guard stops an Agent from replacing missing Persona MCP tools with a hand-written
// JSON-RPC or node-protocol session on a local personad stdio endpoint. The supported one-shot
// CLI (`personad tool ...`, `personad status`, ...) is intentionally not a raw RPC endpoint and
// stays allowed; the hook layer turns a positive result into model-facing remediation.
//
// Only execution positions are inspected. Text inside an ordinary commit message, PR body or
// search pattern is data, not a shell invocation, and must not trigger the guard.

const personadBypassMaxDepth = 4

var (
	jsonRPCMarkerPattern = regexp.MustCompile(`(?i)("?jsonrpc"?\s*[:=]|notifications/initialized|tools/(call|list)|"kind"\s*:\s*"mcp\.)`)
	personaSocketMarker  = regexp.MustCompile(`(?i)(node|hub|personad?|jarvisd)\.sock|\.(?:persona|jarvis)[\\/][^\s"']*\.sock`)
	socketClientWords    = []string{
		"curl ", "nc ", "ncat ", "socat ", "netcat ", "/dev/tcp/",
		"python ", "python3 ", "perl ", "ruby ", "node ",
	}
	pythonListRPCPattern    = regexp.MustCompile(`(?i)(?:run|Popen|call|check_call|check_output)\s*\(\s*\[\s*["'][^"']*(?:personad|jarvisd|persona-node)(?:\.exe)?["']\s*,\s*["'](?:mcp|node)["']`)
	interpreterShellPattern = regexp.MustCompile(`(?i)(?:system|exec|execSync|spawn|spawnSync)\s*\(\s*["'` + "`" + `][^"'` + "`" + `]{0,180}(?:personad|jarvisd|persona-node)[^"'` + "`" + `]{0,40}\s+mcp\b`)
)

var personadNames = map[string]bool{
	"personad": true, "personad.exe": true,
	"persona-node": true, "persona-node.exe": true,
	strings.ToLower(compat.DaemonBinary):          true,
	strings.ToLower(compat.DaemonBinary) + ".exe": true,
}

var personadWrapperCommands = map[string]bool{
	"command": true, "doas": true, "env": true, "exec": true, "nice": true,
	"nohup": true, "sudo": true, "stdbuf": true, "timeout": true, "xargs": true,
}

var shellCommands = map[string]bool{
	"bash": true, "dash": true, "ksh": true, "sh": true, "zsh": true,
}

// PersonadJSONRPCBypass reports whether line executes a raw local personad protocol endpoint
// from a shell, or tunnels JSON-RPC to a Persona socket through a local socket client. It is a
// conservative deny check, not a general parser policy: ordinary personad CLI subcommands and
// pipelines that only format their output remain allowed.
func PersonadJSONRPCBypass(line string) bool {
	return personadJSONRPCBypass(line, 0)
}

func personadJSONRPCBypass(line string, depth int) bool {
	line = strings.TrimSpace(line)
	if line == "" || depth > personadBypassMaxDepth || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil {
		// Unparseable shell is left to the ordinary command gates. Do not substring-match
		// personad mcp here: that text may be a commit message, PR body or search pattern.
		return rawSocketJSONRPCBypass(line)
	}
	v := rpcBypassVisitor{depth: depth}
	syntax.Walk(file, func(node syntax.Node) bool {
		if v.blocked {
			return false
		}
		switch n := node.(type) {
		case *syntax.CallExpr:
			if v.callBlocked(n) {
				v.blocked = true
				return false
			}
		case *syntax.Stmt:
			if v.stdinScriptBlocked(n) {
				v.blocked = true
				return false
			}
		case *syntax.BinaryCmd:
			if (n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && v.pipeScriptBlocked(n) {
				v.blocked = true
				return false
			}
		}
		return true
	})
	return v.blocked || rawSocketJSONRPCBypass(line)
}

type rpcBypassVisitor struct {
	depth   int
	blocked bool
}

func (v *rpcBypassVisitor) nested(script string) bool {
	return personadJSONRPCBypass(script, v.depth+1)
}

// callBlocked inspects only command-position executables and the script arguments of shells,
// eval and inline interpreters.
func (v *rpcBypassVisitor) callBlocked(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	values := make([]string, len(call.Args))
	for i, arg := range call.Args {
		values[i] = wordText(arg)
	}
	exe := canonicalBinary(values[0])

	if shellCommands[exe] {
		if script, ok := inlineShellScript(values[1:]); ok {
			return v.nested(script)
		}
		return false
	}
	if exe == "eval" {
		return v.nested(strings.Join(values[1:], " "))
	}
	if script, ok := interpreterCode(exe, values[1:]); ok {
		return interpreterRPCScript(script)
	}

	idx, query := wrapperExecutableIndex(values)
	if query || idx >= len(values) {
		return false
	}
	if canonicalBinary(values[0]) == "env" {
		for i := 1; i < idx && i+1 < len(values); i++ {
			if values[i] == "-S" || values[i] == "--split-string" {
				return v.nested(values[i+1])
			}
		}
	}
	exeWord := call.Args[idx]
	exe = canonicalBinary(values[idx])
	if shellCommands[exe] {
		if script, ok := inlineShellScript(values[idx+1:]); ok {
			return v.nested(script)
		}
		return false
	}
	if exe == "eval" {
		return v.nested(strings.Join(values[idx+1:], " "))
	}
	dynamic := wordHasExpansion(exeWord)
	if dynamic {
		if idx+1 < len(values) {
			switch strings.ToLower(strings.Trim(values[idx+1], `"'`)) {
			case "mcp", "node":
				return true
			}
		}
		return false
	}
	if !personadNames[exe] {
		return false
	}
	subcommand, rest := personadArguments(values[idx+1:])
	switch subcommand {
	case "tool":
		// The documented one-shot tool CLI takes the tool name and JSON arguments as argv.
		return false
	case "mcp":
		return !hasHelpFlag(rest)
	case "node":
		return personadNodeRawStdio(rest) && !hasHelpFlag(rest)
	}
	return false
}

// stdinScriptBlocked handles a shell whose script arrives through a quoted heredoc or process
// substitution. Heredocs belonging to cat, editors or other commands are not inspected.
func (v *rpcBypassVisitor) stdinScriptBlocked(st *syntax.Stmt) bool {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || !shellReadsStdin(call) {
		return false
	}
	for _, redir := range st.Redirs {
		if redir.Hdoc != nil {
			if v.nested(wordText(redir.Hdoc)) {
				return true
			}
		}
		if redir.Word != nil && redir.Op == syntax.RdrIn {
			word := wordText(redir.Word)
			if strings.Contains(word, "(") && v.nested(word) {
				return true
			}
		}
	}
	return false
}

// pipeScriptBlocked handles `printf ... | bash` and `echo personad mcp | bash -s`. Only the
// words following the left command are treated as the script text.
func (v *rpcBypassVisitor) pipeScriptBlocked(binary *syntax.BinaryCmd) bool {
	right, ok := binary.Y.Cmd.(*syntax.CallExpr)
	if !ok || !shellReadsStdin(right) {
		return false
	}
	left, ok := binary.X.Cmd.(*syntax.CallExpr)
	if !ok || len(left.Args) < 2 {
		return false
	}
	words := make([]string, 0, len(left.Args)-1)
	for _, arg := range left.Args[1:] {
		words = append(words, wordText(arg))
	}
	return v.nested(strings.Join(words, " "))
}

func wordHasExpansion(word *syntax.Word) bool {
	dynamic := false
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ParamExp:
			dynamic = true
			return false
		}
		return !dynamic
	})
	return dynamic
}

func canonicalBinary(token string) string {
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower == "" {
		return ""
	}
	if name := filepath.Base(strings.ReplaceAll(lower, "\\", "/")); name != "." && name != "/" && name != "" {
		if personadNames[name] {
			return name
		}
		compact := strings.ReplaceAll(lower, "\\", "")
		if personadNames[compact] {
			return compact
		}
		return name
	}
	// A quoted/escaped executable such as pers\onad loses its backslash before
	// Lit.Value reaches us on some parser paths.
	return strings.ReplaceAll(lower, "\\", "")
}

// wordText reconstructs the literal text of a shell word, dropping quote syntax. Parameter
// expansions stay in their printed form; callers detect them separately where it matters.
func wordText(word *syntax.Word) string {
	var out strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			out.WriteString(p.Value)
		case *syntax.SglQuoted:
			out.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				if lit, ok := inner.(*syntax.Lit); ok {
					out.WriteString(lit.Value)
					continue
				}
				var printed strings.Builder
				if err := syntax.NewPrinter().Print(&printed, inner); err == nil {
					out.WriteString(printed.String())
				}
			}
		default:
			var printed strings.Builder
			if err := syntax.NewPrinter().Print(&printed, part); err == nil {
				out.WriteString(printed.String())
			}
		}
	}
	return out.String()
}

// wrapperExecutableIndex skips only the wrapper's own options and positional options (timeout's
// duration, sudo's -u user, and so on). It returns the first executable position; later words
// are never searched for a personad token.
func wrapperExecutableIndex(values []string) (int, bool) {
	if len(values) == 0 {
		return 0, false
	}
	base := canonicalBinary(values[0])
	if !personadWrapperCommands[base] {
		return 0, false
	}
	i := 1
	for i < len(values) {
		arg := values[i]
		if arg == "--" {
			i++
			break
		}
		if strings.HasPrefix(arg, "-") {
			if base == "command" && (arg == "-v" || arg == "-V") {
				return 0, true
			}
			if wrapperOptionTakesValue(base, arg) {
				i += 2
				continue
			}
			if base == "env" && strings.Contains(arg, "=") {
				i++
				continue
			}
			if strings.Contains(arg, "=") && (strings.HasPrefix(arg, "--") || base == "env") {
				i++
				continue
			}
			i++
			continue
		}
		break
	}
	if base == "timeout" && i < len(values) {
		// timeout DURATION COMMAND [ARGS…]
		i++
	}
	if i >= len(values) {
		return 0, false
	}
	return i, false
}

func wrapperOptionTakesValue(base, arg string) bool {
	switch base {
	case "sudo", "doas":
		switch arg {
		case "-u", "--user", "-g", "--group", "-C", "-r", "-t", "-p", "--prompt", "-U":
			return true
		}
	case "timeout":
		switch arg {
		case "-k", "--kill-after", "-s", "--signal":
			return true
		}
	case "nice":
		return arg == "-n" || arg == "--adjustment"
	case "stdbuf":
		switch arg {
		case "-i", "--input", "-o", "--output", "-e", "--error":
			return true
		}
	case "xargs":
		switch arg {
		case "-I", "-L", "-n", "-P", "-s", "-d", "-E",
			"--max-args", "--max-lines", "--max-procs", "--max-chars", "--delimiter", "-eof":
			return true
		}
	case "env":
		switch arg {
		case "-u", "--unset", "-C", "--chdir":
			return true
		}
	}
	return false
}

// personadArguments skips global flags and their separate values, returning the first
// positional subcommand and all remaining words.
func personadArguments(values []string) (string, []string) {
	skip := false
	for i, value := range values {
		if skip {
			skip = false
			continue
		}
		if value == "" {
			continue
		}
		if !strings.HasPrefix(value, "-") {
			return strings.ToLower(value), values[i+1:]
		}
		switch value {
		case "--persona-home", "--home", "--config", "--profile":
			skip = true
		}
	}
	return "", values
}

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// personadNodeRawStdio recognizes `personad node` with no subcommand (which defaults to the
// stdio protocol) or with explicit --stdio. Resident and diagnostic subcommands such as
// `node --attach` and `node doctor` stay allowed.
func personadNodeRawStdio(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for _, arg := range args {
		if arg == "--stdio" {
			return true
		}
	}
	return false
}

// inlineShellScript extracts the script of shell -c/-lc/-ec/-ic and similar short-option
// combinations. It never treats a script filename as inline code.
func inlineShellScript(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-o" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') {
			if at := strings.IndexRune(arg[1:], 'c'); at >= 0 {
				rest := arg[at+2:]
				if rest != "" {
					return rest, true
				}
			}
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		if arg == "-s" {
			return "", false
		}
		if !strings.HasPrefix(arg, "-") {
			return "", false // a script filename, not text we should inspect
		}
	}
	return "", false
}

func shellReadsStdin(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 || !shellCommands[canonicalBinary(wordText(call.Args[0]))] {
		return false
	}
	args := make([]string, 0, len(call.Args)-1)
	for _, arg := range call.Args[1:] {
		args = append(args, wordText(arg))
	}
	if _, inline := inlineShellScript(args); inline {
		return false
	}
	for _, arg := range args {
		if arg == "-s" {
			return true
		}
		if !strings.HasPrefix(arg, "-") && arg != "-" {
			return false // script file
		}
	}
	return true
}

func interpreterCode(exe string, args []string) (string, bool) {
	switch exe {
	case "python", "python3", "perl", "ruby":
		for i := 0; i < len(args); i++ {
			if args[i] == "-c" && i+1 < len(args) {
				return args[i+1], true
			}
			if !strings.HasPrefix(args[i], "-") {
				return "", false
			}
		}
	case "node", "nodejs":
		for i := 0; i < len(args); i++ {
			if (args[i] == "-e" || args[i] == "--eval") && i+1 < len(args) {
				return args[i+1], true
			}
			if !strings.HasPrefix(args[i], "-") {
				return "", false
			}
		}
	}
	return "", false
}

func interpreterRPCScript(script string) bool {
	return pythonListRPCPattern.MatchString(script) || interpreterShellPattern.MatchString(script)
}

func rawSocketJSONRPCBypass(line string) bool {
	if !jsonRPCMarkerPattern.MatchString(line) || !personaSocketMarker.MatchString(line) {
		return false
	}
	lower := strings.ToLower(line)
	for _, word := range socketClientWords {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}
