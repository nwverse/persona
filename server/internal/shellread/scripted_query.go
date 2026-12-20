package shellread

import (
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const scriptedQueryMaxDepth = 4

var queryPipeFilters = map[string]bool{
	"jq": true, "head": true, "grep": true, "egrep": true, "fgrep": true,
	"tail": true, "sort": true, "uniq": true, "cut": true, "tr": true,
	"column": true, "wc": true,
}

var querySeparateCommands = map[string]bool{
	"bash": true, "break": true, "builtin": true, "cd": true, "command": true,
	"continue": true, "dash": true, "date": true, "dirname": true, "echo": true,
	"else": true, "eval": true, "exit": true, "export": true, "false": true,
	"fi": true, "for": true, "if": true, "ksh": true, "local": true, "nl": true,
	"printf": true, "pwd": true, "readlink": true, "realpath": true, "return": true,
	"seq": true, "set": true, "shift": true, "sh": true, "sleep": true, "test": true,
	"then": true, "true": true, "type": true, "unset": true, "which": true, "zsh": true,
}

var queryMutatingCommands = map[string]bool{
	"chmod": true, "chown": true, "cp": true, "dd": true, "install": true,
	"mkdir": true, "mv": true, "rm": true, "rmdir": true, "tee": true,
	"touch": true, "truncate": true, "xargs": true,
}

// ScriptedReadOnlyQuery reports whether line clearly invokes command with a literal
// GET or HEAD method through dynamic shell construction: a variable executable,
// command or argument substitution, a loop, an inline script, or an unapproved
// pipeline stage. It is a denial classifier, not a proof that the query is safe:
// explicit write methods, file-producing redirections and separate mutating commands
// are left to the ordinary approval and write-boundary paths.
func ScriptedReadOnlyQuery(line, command string) bool {
	line = strings.TrimSpace(line)
	command = strings.ToLower(strings.TrimSpace(command))
	if line == "" || command == "" || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	result := scanScriptedQuery(line, command, 0)
	return result.found && result.scripted && !result.unsafe
}

type querySpan struct{ start, end uint }

type queryPipe struct {
	span     querySpan
	scripted bool
}

type queryScan struct {
	command    string
	depth      int
	vars       map[string]string
	subst      []querySpan
	pipes      []*queryPipe
	loops      []querySpan
	queryPipes []int
	found      bool
	scripted   bool
	unsafe     bool
}

func scanScriptedQuery(line, command string, depth int) queryScan {
	s := queryScan{command: command, depth: depth, vars: map[string]string{}}
	if depth > scriptedQueryMaxDepth {
		s.unsafe = true
		return s
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		s.unsafe = depth > 0
		return s
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil && n.Value != nil {
				s.vars[n.Name.Value] = wordText(n.Value)
			}
		case *syntax.CmdSubst:
			s.subst = append(s.subst, nodeSpan(n.Pos(), n.End()))
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				s.pipes = append(s.pipes, &queryPipe{span: nodeSpan(n.Pos(), n.End())})
			}
		case *syntax.ForClause, *syntax.WhileClause:
			s.loops = append(s.loops, nodeSpan(n.Pos(), n.End()))
		case *syntax.Redirect:
			if queryUnsafeRedirect(n) {
				s.unsafe = true
			}
		}
		return true
	})
	syntax.Walk(file, func(node syntax.Node) bool {
		if s.unsafe {
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok {
			s.scanCall(call)
		}
		return true
	})
	for _, index := range s.queryPipes {
		if s.pipes[index].scripted {
			s.scripted = true
		}
	}
	return s
}

func nodeSpan(start, end syntax.Pos) querySpan {
	return querySpan{start: start.Offset(), end: end.Offset()}
}

func (s *queryScan) inside(spans []querySpan, pos syntax.Pos) bool {
	at := pos.Offset()
	for _, span := range spans {
		if at >= span.start && at <= span.end {
			return true
		}
	}
	return false
}

func (s *queryScan) pipeIndices(pos syntax.Pos) []int {
	at := pos.Offset()
	var indices []int
	for i, pipe := range s.pipes {
		span := pipe.span
		if at >= span.start && at <= span.end {
			indices = append(indices, i)
		}
	}
	return indices
}

func (s *queryScan) pipeIndex(pos syntax.Pos) int {
	indices := s.pipeIndices(pos)
	if len(indices) == 0 {
		return -1
	}
	return indices[len(indices)-1]
}

func queryUnsafeRedirect(r *syntax.Redirect) bool {
	literal := func(word *syntax.Word) (string, bool) {
		if word == nil || wordHasExpansion(word) {
			return "", false
		}
		return wordText(word), true
	}
	switch r.Op {
	case syntax.DplIn, syntax.DplOut:
		target, ok := literal(r.Word)
		return !ok || target != "-" && !digits(target)
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		target, ok := literal(r.Word)
		if !ok || target != "/dev/null" {
			return true
		}
		return r.N != nil && r.N.Value != "1" && r.N.Value != "2"
	default:
		return true
	}
}

func (s *queryScan) scanCall(call *syntax.CallExpr) {
	values := wordTexts(call.Args)
	if len(values) == 0 {
		return
	}
	inSubst := s.inside(s.subst, call.Pos())
	pipe := s.pipeIndex(call.Pos())
	inLoop := s.inside(s.loops, call.Pos())
	if shell := canonicalBinary(values[0]); queryShellNames[shell] || shell == "eval" {
		s.scanNestedShell(call, values, shell)
		return
	}
	start, split, ok := commandStart(values)
	if split != "" {
		s.mergeNested(split)
		return
	}
	if !ok || start >= len(values) {
		return
	}
	executable := values[start]
	if s.isQueryCommand(executable, 0) {
		s.scanQueryCall(call, values, start, inSubst || inLoop)
		return
	}
	name := canonicalBinary(executable)
	if queryMutatingCommands[name] {
		s.unsafe = true
		return
	}
	if inSubst {
		return
	}
	if pipe >= 0 {
		if !queryPipeFilters[name] || callHasExpansion(call) {
			s.pipes[pipe].scripted = true
		}
		if name == "sed" && querySedWrites(values[start+1:]) {
			s.unsafe = true
		}
		return
	}
	if !querySeparateCommands[name] && !queryPipeFilters[name] {
		s.unsafe = true
	}
}

var queryShellNames = map[string]bool{
	"bash": true, "dash": true, "ksh": true, "sh": true, "zsh": true,
}

func (s *queryScan) scanNestedShell(call *syntax.CallExpr, values []string, shell string) {
	if shell == "eval" {
		if len(values) < 2 {
			return
		}
		if callHasExpansionFrom(call, 1) {
			s.unsafe = true
			return
		}
		s.mergeNested(strings.Join(values[1:], " "))
		return
	}
	for i := 1; i < len(values); i++ {
		arg := values[i]
		compact := strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(strings.TrimPrefix(arg, "-"), 'c')
		if arg != "-c" && !compact {
			continue
		}
		if i+1 >= len(values) {
			s.unsafe = true
			return
		}
		if i+1 < len(call.Args) && wordHasExpansion(call.Args[i+1]) {
			s.unsafe = true
			return
		}
		s.mergeNested(values[i+1])
		return
	}
	// A script file or an unrecognized shell invocation can run anything.
	s.unsafe = true
}

func (s *queryScan) mergeNested(script string) {
	child := scanScriptedQuery(script, s.command, s.depth+1)
	s.found = s.found || child.found
	s.scripted = s.scripted || child.scripted
	s.unsafe = s.unsafe || child.unsafe
}

func (s *queryScan) scanQueryCall(call *syntax.CallExpr, values []string, start int, scriptedContext bool) {
	args := values[start+1:]
	if len(args) == 0 {
		return
	}
	method := strings.ToUpper(args[0])
	if queryWriteMethods[method] {
		s.unsafe = true
		return
	}
	if method != "GET" && method != "HEAD" || len(args) < 2 {
		return
	}
	if queryWriteFlag(args[1:]) {
		s.unsafe = true
		return
	}
	s.found = true
	s.queryPipes = append(s.queryPipes, s.pipeIndices(call.Pos())...)
	dynamic := scriptedContext || start > 0 && canonicalBinary(values[0]) == "xargs"
	for i := range call.Args {
		if wordHasExpansion(call.Args[i]) {
			dynamic = true
		}
	}
	for _, assign := range call.Assigns {
		if assign.Value != nil && wordHasExpansion(assign.Value) {
			dynamic = true
		}
	}
	if dynamic {
		s.scripted = true
	}
}

var queryWriteMethods = map[string]bool{
	"POST": true, "PUT": true, "PATCH": true, "DELETE": true,
}

var querySafeFlags = map[string]bool{
	"-G": true, "--get": true,
	"-i": true, "--include": true,
	"-m": true, "--max-time": true,
	"-s": true, "-S": true, "-f": true, "--fail": true, "--compressed": true,
	"-H": true, "--header": true, "--url-query": true,
}

func queryWriteFlag(args []string) bool {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		if strings.HasPrefix(arg, "-X") && len(arg) > 2 {
			name, value, inline = "-X", arg[2:], true
		}
		switch name {
		case "-X", "--request":
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			method := strings.ToUpper(value)
			if method != "GET" && method != "HEAD" {
				return true
			}
		default:
			if !querySafeFlags[name] {
				return true
			}
		}
	}
	if len(args) > 1 {
		body := args[1]
		if strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[") || strings.HasPrefix(body, "@") {
			return true
		}
	}
	return false
}

func querySedWrites(args []string) bool {
	for _, arg := range args {
		if arg == "-i" || arg == "--in-place" || strings.HasPrefix(arg, "-i") && len(arg) > 2 {
			return true
		}
	}
	return false
}

func (s *queryScan) isQueryCommand(text string, depth int) bool {
	if depth > 4 {
		return false
	}
	base := canonicalBinary(text)
	if base == s.command || base == s.command+".exe" {
		return true
	}
	if name := queryParamName(text); name != "" {
		if value := s.vars[name]; value != "" && s.isQueryCommand(value, depth+1) {
			return true
		}
		upper := strings.ToUpper(name)
		return upper == "OL" || strings.HasPrefix(upper, "OL_") || strings.HasSuffix(upper, "_OL")
	}
	return queryLookupCommand(text, s.command)
}

func queryParamName(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "${") && strings.HasSuffix(text, "}") {
		text = text[2 : len(text)-1]
	} else if strings.HasPrefix(text, "$") {
		text = text[1:]
	} else {
		return ""
	}
	for i, r := range text {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			text = text[:i]
			break
		}
	}
	if text == "" || text[0] >= '0' && text[0] <= '9' {
		return ""
	}
	return text
}

func queryLookupCommand(text, command string) bool {
	text = strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(text, "$(") && strings.HasSuffix(text, ")"):
		text = text[2 : len(text)-1]
	case strings.HasPrefix(text, "`") && strings.HasSuffix(text, "`"):
		text = text[1 : len(text)-1]
	default:
		return false
	}
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return false
	}
	switch filepath.Base(fields[0]) {
	case "which", "type", "command":
	default:
		return false
	}
	return canonicalBinary(fields[len(fields)-1]) == command
}

func callHasExpansion(call *syntax.CallExpr) bool {
	return callHasExpansionFrom(call, 0)
}

func callHasExpansionFrom(call *syntax.CallExpr, start int) bool {
	for i := start; i < len(call.Args); i++ {
		if wordHasExpansion(call.Args[i]) {
			return true
		}
	}
	return false
}

func wordHasExpansion(word *syntax.Word) bool {
	if word == nil {
		return false
	}
	var dynamic bool
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ArithmExp, *syntax.ProcSubst:
			dynamic = true
		}
		return !dynamic
	})
	return dynamic
}
