package nodekit

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// VisitorLeft says whose request one from line (the process that asks, then its parents) is, when no session is known to
// run there: a command that has left the program of a visitor's session is that session's for as long as it runs, also
// once the session has ended (RunVisitor). It is unsure, of a session it cannot name, where the session is not known.
// An Agent in a terminal (inPane) is told by the terminal, whoever started the program that keeps the terminals.
func VisitorLeft(line []int, visitor func(session string) bool, inPane func(pid int) bool) (session string, unsure []string) {
	mark, below := detachedFrom(line)
	switch {
	case mark == "" || slices.ContainsFunc(below, inPane):
		return "", nil
	case visitor(mark):
		return mark, nil
	}
	return "", []string{mark, ""} // two: a request that names the only one there may be would be let through
}

// VisitorRunFeature is the node hello feature of a node that answers runtime.visitor_run.
const VisitorRunFeature = "visitor_run"

// VisitorRun answers a runtime that is about to start the program of a session's own process what to put in front of it:
// {"command": [...]}, empty for a session that is not a visitor's, or where the system needs none. loaded is why the
// records are not there, nil when they are.
func VisitorRun(params json.RawMessage, bin string, loaded error, visitor func(session string) bool) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := cmp.Or(loaded, json.Unmarshal(params, &p)); err != nil {
		return nil, err
	}
	return map[string]any{"command": VisitorArgv(bin, p.SessionID, []string{}, visitor)}, nil
}

// VisitorArgv is argv, the program of session, run as a visitor's when the session is one.
func VisitorArgv(bin, session string, argv []string, visitor func(session string) bool) []string {
	if !visitor(session) {
		return argv
	}
	return append(VisitorRunPrefix(bin, session), argv...)
}

// VisitorRunCommand is the personad command that stands before the program of a visitor's session (RunVisitor): personad
// visitor-run <mark> -- <program> [args…]. The mark is the session, or what else the program was started as.
const VisitorRunCommand = "visitor-run"

// VisitorTerminal is the mark of a program started in a terminal, whose session is not known before it runs.
const VisitorTerminal = "terminal"

const keepFlag = "--keep"

// VisitorRunPrefix is what goes in front of a program to run it as mark's with bin, this personad (nil where the system
// has no such parent: the program runs as it is).
func VisitorRunPrefix(bin, mark string) []string {
	if !keepsVisitors || bin == "" || mark == "" {
		return nil
	}
	return []string{bin, VisitorRunCommand, mark, "--"}
}

// VisitorTyped is command, as a shell reads it, run so as mark's when it is program itself with arguments. A launcher of
// another name may be one of the shell's own, which nothing but the shell can run: it stays as it is.
func VisitorTyped(bin, mark, command, program string, quote func(string) string) string {
	if command == program || strings.HasPrefix(command, program+" ") {
		for _, part := range slices.Backward(VisitorRunPrefix(bin, mark)) {
			command = quote(part) + " " + command
		}
	}
	return command
}

// detachedFrom says for line (a process, then its parents) whose the process is once it has left the program it was
// started by: mark, and below, the part of line under the parent kept for that ("" none, or it is still below the program). Of
// several such parents the outermost counts, which nothing below it can choose.
func detachedFrom(line []int) (mark string, below []int) {
	for i, pid := range slices.Backward(line) {
		if mark, program := keptVisitor(pid); mark != "" {
			if i == 0 || line[i-1] == program {
				return "", nil
			}
			return mark, line[:i]
		}
	}
	return "", nil
}
