package larkgate

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// DirectDynamicName reports a command whose only reason for a card is a bare program name an expansion supplies ($TOOL,
// "$DIR/run"): nothing in it names a gate or lark-cli, it holds no gated or CLI call, no command or process
// substitution (so no command supplies its program name), no indirect execution wrapper (eval, source/., sh -c, ssh,
// env, sudo, exec, xargs, timeout, command, builtin, nohup, nice, stdbuf, time, setsid, busybox, …), and it sets no
// executable-loading environment. Such a command is no different from a script whose code it does not show, which the
// gate leaves to the usual permission flow; under the direct launch the dynamic name is treated the same way. held
// covers what always asks: a gate write, a call past its boundary, the gateway's owner approval, a space, remote or
// guest conversation, and the Inbox.
func DirectDynamicName(cfg proto.AssistantLark, v LarkVerdict, command string, held bool) bool {
	return !held && v.Dynamic && v.Deny == "" && !v.Unparsed && !v.Unsure && !v.CliWrite && !v.SuspectOutbound &&
		len(v.Calls) == 0 && len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv &&
		!TextMentionsGateOrCLI(cfg.Gates, command) && !ShellDisallowsDirectDynamic(command)
}

// ShellDisallowsDirectDynamic reports whether command holds anything DirectDynamicName must leave on the standard gate:
// unparsable shell syntax, a command or process substitution ($(…), `…`, <(…), >(…)), a time clause, or indirect
// execution through a command wrapper (env, sudo, exec, xargs, timeout, command, builtin, nohup, nice, stdbuf, setsid,
// busybox, …), eval, source/., a shell's -c/--command script, or ssh's remote command.
func ShellDisallowsDirectDynamic(command string) bool {
	return shellDisallowsDirectDynamicAt(command, 0, false)
}

// shellDisallowsDirectDynamicAt walks command's shell AST. When disallowBareDynamic is true (inside a nested shell -c or
// ssh remote command), even a bare expanded program name is disallowed so indirect shell execution always keeps the
// standard gate.
func shellDisallowsDirectDynamicAt(command string, depth int, disallowBareDynamic bool) bool {
	if depth > 8 {
		return true
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return true
	}
	disallowed := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if disallowed {
			return false
		}
		switch n := node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.TimeClause:
			disallowed = true
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := make([]string, len(n.Args))
			dyn := make([]bool, len(n.Args))
			for i, word := range n.Args {
				words[i], dyn[i] = ExecutionWord(word)
			}
			rest := words
			wrapped := false
			for len(rest) > 0 {
				rest[0] = strings.TrimPrefix(rest[0], "=")
				if _, ok := CommandWrappers[filepath.Base(rest[0])]; !ok {
					break
				}
				wrapped = true
				var parsed bool
				rest, parsed = UnwrapCommand(rest)
				if !parsed {
					// Unknown wrapper flag (such as env -S "$C" or env --unknown "$C"): keep the gate card.
					disallowed = true
					return false
				}
			}
			if len(rest) == 0 {
				return true // e.g. `command -v "$C"` (lookup only, runs nothing)
			}
			offset := len(words) - len(rest)
			if (wrapped || disallowBareDynamic) && (dyn[offset] || DynamicCommandName(rest[0])) {
				disallowed = true
				return false
			}
			base := filepath.Base(rest[0])
			switch {
			case base == "eval":
				disallowed = true
			case base == "source" || base == ".":
				for i, arg := range rest[1:] {
					if dyn[offset+1+i] || DynamicCommandName(arg) {
						disallowed = true
						break
					}
				}
			case ShellScriptIndex(rest) >= 0:
				idx := ShellScriptIndex(rest)
				if dyn[offset+idx] || shellDisallowsDirectDynamicAt(rest[idx], depth+1, true) {
					disallowed = true
				}
			case base == "ssh":
				if remote, ok := SshRemoteCommand(rest[1:]); ok && remote != "" {
					for i := 1; i < len(rest); i++ {
						if dyn[offset+i] || DynamicCommandName(rest[i]) {
							disallowed = true
							break
						}
					}
					if !disallowed && shellDisallowsDirectDynamicAt(remote, depth+1, true) {
						disallowed = true
					}
				}
			}
		}
		return !disallowed
	})
	return disallowed
}
