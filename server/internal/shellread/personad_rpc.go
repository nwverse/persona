package shellread

import (
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// This guard stops an Agent from replacing missing Persona MCP tools with a hand-written
// JSON-RPC or node-protocol session on a local personad stdio endpoint. The supported one-shot
// CLI (`personad tool ...`, `personad status`, ...) is intentionally not a raw RPC endpoint and
// stays allowed; the hook layer turns a positive result into model-facing remediation.

var (
	rawMCPProtocolPattern  = regexp.MustCompile(`\bpersonad(\.exe)?(\s+--?[a-z0-9][a-z0-9-]*(\s+\S+)?)*\s+mcp\b`)
	rawNodeStdioPattern    = regexp.MustCompile(`\bpersonad(\.exe)?(\s+--?[a-z0-9][a-z0-9-]*(\s+\S+)?)*\s+node\s+--stdio\b`)
	jsonRPCMarkerPattern   = regexp.MustCompile(`(?i)("?jsonrpc"?\s*[:=]|notifications/initialized|tools/(call|list))`)
	personaSocketMarker    = regexp.MustCompile(`(?i)(node|hub|personad?)\.sock|\.persona[\\/][^\s"']*\.sock`)
	localSocketClientWords = []string{"curl ", "nc ", "ncat ", "socat ", "netcat ", "/dev/tcp/"}
)

// PersonadJSONRPCBypass reports whether line invokes a raw local personad protocol endpoint
// from a shell, or tunnels JSON-RPC to a Persona socket through a local socket client. It is a
// conservative deny check, not a general parser policy: ordinary personad CLI subcommands and
// pipelines that only format their output remain allowed.
func PersonadJSONRPCBypass(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil {
		return rawWrappedProtocolBypass(line) || rawSocketJSONRPCBypass(line)
	}
	blocked := false
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		subcommand, rest, invoked := personadInvocation(call.Args)
		if !invoked {
			return true
		}
		switch subcommand {
		case "tool":
			// The documented one-shot tool CLI takes the tool name and JSON arguments as argv.
			return true
		case "mcp":
			if !hasHelpFlag(rest) {
				blocked = true
				return false
			}
		case "node":
			if personadNodeRawStdio(rest) && !hasHelpFlag(rest) {
				blocked = true
				return false
			}
		}
		return true
	})
	if blocked {
		return true
	}
	// A nested shell (`bash -c '... personad mcp ...'`) hides its inner call from the AST walk.
	if wrapsNestedShell(line) && rawWrappedProtocolBypass(line) {
		return true
	}
	return rawSocketJSONRPCBypass(line)
}

func isPersonadExecutable(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	lower := strings.ToLower(token)
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(token, "\\", "/")))
	if name == "personad" || name == "personad.exe" {
		return true
	}
	// A POSIX shell parser may consume the backslashes in a Windows path before
	// Lit.Value reaches us; the drive colon and exact suffix still identify it.
	return strings.HasSuffix(lower, "personad.exe") ||
		(strings.HasSuffix(lower, "personad") && strings.Contains(lower, ":"))
}

// wordText reconstructs just the literal text of a shell word, dropping quote syntax. Parameter
// expansions stay in their printed form; they cannot make an executable look like personad.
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

var personadWrapperCommands = map[string]bool{
	"command": true, "doas": true, "env": true, "exec": true, "nice": true,
	"nohup": true, "sudo": true, "stdbuf": true, "timeout": true, "xargs": true,
}

// personadInvocation finds personad either directly or behind a small execution wrapper and
// returns its first positional subcommand and the remaining arguments.
func personadInvocation(args []*syntax.Word) (string, []string, bool) {
	values := make([]string, 0, len(args))
	for _, arg := range args {
		values = append(values, wordText(arg))
	}
	start := -1
	if isPersonadExecutable(values[0]) {
		start = 0
	} else if personadWrapperCommands[strings.ToLower(filepath.Base(strings.ReplaceAll(values[0], "\\", "/")))] {
		for i := 1; i < len(values); i++ {
			if isPersonadExecutable(values[i]) {
				start = i
				break
			}
		}
	}
	if start < 0 {
		return "", nil, false
	}
	subcommand, rest := personadArguments(values[start+1:])
	return subcommand, rest, true
}

// personadArguments skips global flags and their separate values, returning the first positional
// subcommand and all remaining words.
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

func wrapsNestedShell(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{
		"bash -c", "sh -c", "zsh -c", "dash -c", "eval ", "command eval",
		"python -c", "python3 -c", "node -e", "perl -e", "ruby -e",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func rawWrappedProtocolBypass(line string) bool {
	normalized := strings.ToLower(strings.NewReplacer("'", " ", `"`, " ", "`", " ").Replace(line))
	normalized = strings.Join(strings.Fields(normalized), " ")
	if !strings.Contains(normalized, "personad") {
		return false
	}
	if rawMCPProtocolPattern.MatchString(normalized) && !rawMCPHelp(normalized) {
		return true
	}
	return rawNodeStdioPattern.MatchString(normalized)
}

func rawMCPHelp(normalized string) bool {
	loc := rawMCPProtocolPattern.FindStringIndex(normalized)
	if loc == nil {
		return false
	}
	tail := normalized[loc[1]:]
	if end := strings.IndexAny(tail, "|&;()\n"); end >= 0 {
		tail = tail[:end]
	}
	return strings.Contains(tail, "--help") || strings.Contains(tail, " -h ") || strings.HasSuffix(strings.TrimSpace(tail), " -h")
}

func rawSocketJSONRPCBypass(line string) bool {
	if !jsonRPCMarkerPattern.MatchString(line) || !personaSocketMarker.MatchString(line) {
		return false
	}
	lower := strings.ToLower(line)
	for _, word := range localSocketClientWords {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}
