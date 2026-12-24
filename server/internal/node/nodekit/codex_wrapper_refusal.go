package nodekit

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Why a start through a Codex wrapper script is refused. The first three rule the script out for every session: Codex
// would run, or could run, where Persona cannot follow it. The others matter only where the script must be fully
// understood (read-only sessions, visitors, a launch hook). The words are node-codex-start.<reason>.
const (
	CodexWrapperRemote      = "wrapper_remote"      // it passes --remote
	CodexWrapperArguments   = "wrapper_arguments"   // it passes an argument only the run knows, which may be --remote
	CodexWrapperLookup      = "wrapper_lookup"      // it runs whichever codex a relative path, a changed PATH or an unset variable gives
	CodexWrapperPermissions = "wrapper_permissions" // it sets permission options of its own
	CodexWrapperUnverified  = "wrapper_unverified"  // it does more than the static audit can follow
)

var codexRemoteText = regexp.MustCompile("(^|[\\s\"'`=,(\\[])--remote(-auth-token-env)?($|[\\s\"'`=,)\\]])")

// CodexWrapperRefusal reads all of the wrapper script at path, and of the scripts it calls, and returns the first
// reason that rules it out for every session with the place ("<script>:<line>"), or two empty strings. The static
// audit answers another question, whether the script is certain to be safe, and reads only the head of the file.
func CodexWrapperRefusal(path, home string, maxSize int64, isCLI func(string) bool) (reason, where string) {
	size := int(maxSize)
	readAll := func(p string) (string, error) { return ReadScriptHead(p, size, size) }
	head, err := readAll(path)
	if err != nil {
		return "", ""
	}
	_, hasRemote, _, _, files := codexScriptStaticAuditWithCLI(path, head, home, readAll, maxSize, size, isCLI)
	found := map[string]string{}
	changesPath, bareCodex := false, ""
	for _, file := range files {
		src, err := readAll(file)
		if err != nil {
			continue
		}
		note := func(reason string, line uint) {
			if found[reason] == "" {
				found[reason] = fmt.Sprintf("%s:%d", file, line)
			}
		}
		setsPath, bareLine := scanCodexWrapper(src, home, note)
		changesPath = changesPath || setsPath
		if bareCodex == "" && bareLine != 0 {
			bareCodex = fmt.Sprintf("%s:%d", file, bareLine)
		}
	}
	if changesPath && bareCodex != "" && found[CodexWrapperLookup] == "" {
		found[CodexWrapperLookup] = bareCodex
	}
	if hasRemote && found[CodexWrapperRemote] == "" {
		found[CodexWrapperRemote] = path
	}
	for _, reason := range []string{CodexWrapperRemote, CodexWrapperArguments, CodexWrapperLookup} {
		if where := found[reason]; where != "" {
			return reason, where
		}
	}
	return "", ""
}

// scanCodexWrapper notes what in one script rules it out, and says whether the script changes PATH and on which line it
// calls a bare codex. A script that is not shell, or that does not parse, is searched for --remote as text.
func scanCodexWrapper(src, home string, note func(reason string, line uint)) (setsPath bool, bareCodex uint) {
	first, _, _ := strings.Cut(src, "\n")
	isShell := slices.ContainsFunc(strings.Fields(strings.TrimPrefix(first, "#!")), func(f string) bool {
		return slices.Contains([]string{"sh", "bash", "dash", "zsh", "ksh"}, filepath.Base(f))
	})
	var tree *syntax.File
	if isShell {
		tree, _ = syntax.NewParser().Parse(strings.NewReader(src), "")
	}
	if tree == nil {
		for i, line := range strings.Split(src, "\n") {
			if codexRemoteText.MatchString(line) {
				note(CodexWrapperRemote, uint(i+1))
			}
		}
		return false, 0
	}

	vars := codexWrapperVars{values: map[string][]*syntax.Word{}, last: map[string]uint{}}
	var calls []*syntax.CallExpr
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch x := node.(type) {
		case *syntax.Lit:
			if codexRemoteText.MatchString(x.Value) {
				note(CodexWrapperRemote, x.Pos().Line())
			}
		case *syntax.SglQuoted:
			if codexRemoteText.MatchString(x.Value) {
				note(CodexWrapperRemote, x.Pos().Line())
			}
		case *syntax.Assign:
			if x.Name == nil || x.Naked {
				break
			}
			if x.Name.Value == "PATH" {
				setsPath = true
			}
			words := []*syntax.Word{x.Value}
			if x.Array != nil {
				words = nil
				for _, elem := range x.Array.Elems {
					words = append(words, elem.Value)
				}
			}
			vars.assign(x.Name.Value, x.Pos().Offset(), words)
		case *syntax.WordIter:
			vars.assign(x.Name.Value, x.Pos().Offset(), x.Items)
		case *syntax.CallExpr:
			if len(x.Args) == 0 {
				break
			}
			calls = append(calls, x)
			if name := x.Args[0].Lit(); name == "." || name == "source" || name == "eval" {
				vars.sourced = append(vars.sourced, x.Pos().Offset())
			}
		}
		return true
	})

	for _, call := range calls {
		state := &codexASTState{vars: map[string]codexEvalVal{}, exported: map[string]bool{}, home: home, headSize: len(src)}
		idx, front, _, _, ok := state.splitCodexCallPrefix(call.Args)
		if !ok || idx < 0 || idx >= len(call.Args) {
			continue
		}
		words := call.Args[idx:]
		line := call.Pos().Line()
		if _, sets := front["PATH"]; sets {
			setsPath = true
		}
		program, exact, _ := state.evalWord(words[0], false, false)
		if exact && program == "codex" && bareCodex == 0 {
			bareCodex = line
		}
		if exact && program != "codex" && filepath.Base(program) == "codex" && !filepath.IsAbs(program) {
			note(CodexWrapperLookup, line)
		}
		// Only the call that hands on the script's own arguments starts Codex for Persona, whatever its program is named.
		if !slices.ContainsFunc(words, wordMentionsScriptArgs) {
			continue
		}
		if name, ok := wholeVariable(words[0]); ok && !vars.known(name, call.Pos().Offset()) {
			note(CodexWrapperLookup, line)
		}
		for i, w := range words[1:] {
			if codexWrapperValueFlags[words[i].Lit()] || !vars.unreadable(w, call.Pos().Offset(), 0) {
				continue
			}
			note(CodexWrapperArguments, line)
		}
	}
	return setsPath, bareCodex
}

// codexWrapperVars is what a script itself says about its variables.
type codexWrapperVars struct {
	values  map[string][]*syntax.Word
	last    map[string]uint // offset of the variable's last assignment
	sourced []uint          // offsets of the calls that may set any variable: source and eval
}

func (v codexWrapperVars) assign(name string, at uint, words []*syntax.Word) {
	v.values[name] = append(v.values[name], words...)
	v.last[name] = max(v.last[name], at)
}

// known: the script assigns name, and nothing it sources between that and its use at offset may have replaced it.
func (v codexWrapperVars) known(name string, use uint) bool {
	at, ok := v.last[name]
	return ok && !slices.ContainsFunc(v.sourced, func(s uint) bool { return at < s && s < use })
}

// unreadable: all of word is only known when the script runs, so it may be a flag. A word with text of its own is
// not: a flag in that text is found as text. Neither are the script's own arguments, which Persona passes.
func (v codexWrapperVars) unreadable(word *syntax.Word, use uint, depth int) bool {
	if word == nil {
		return false
	}
	if depth > 8 {
		return true
	}
	var parts []syntax.WordPart
	for _, part := range word.Parts {
		if quoted, ok := part.(*syntax.DblQuoted); ok {
			parts = append(parts, quoted.Parts...)
		} else {
			parts = append(parts, part)
		}
	}
	unknown := false
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.ParamExp:
			if p.Length || p.Param == nil || !syntax.ValidName(p.Param.Value) {
				continue // a number, or the script's own arguments
			}
			if p.Exp != nil && (p.Exp.Op == syntax.AlternateUnset || p.Exp.Op == syntax.AlternateUnsetOrNull) {
				unknown = unknown || v.unreadable(p.Exp.Word, use, depth+1) // ${X:+word}
				continue
			}
			unknown = unknown || !v.known(p.Param.Value, use) || slices.ContainsFunc(v.values[p.Param.Value], func(w *syntax.Word) bool {
				return v.unreadable(w, use, depth+1)
			})
		case *syntax.CmdSubst, *syntax.ProcSubst:
			unknown = true
		case *syntax.ArithmExp:
		default:
			return false
		}
	}
	return unknown
}

// wholeVariable is the name of the variable word consists of.
func wholeVariable(word *syntax.Word) (string, bool) {
	if len(word.Parts) != 1 {
		return "", false
	}
	part := word.Parts[0]
	if quoted, ok := part.(*syntax.DblQuoted); ok && len(quoted.Parts) == 1 {
		part = quoted.Parts[0]
	}
	p, ok := part.(*syntax.ParamExp)
	if !ok || p.Param == nil || !syntax.ValidName(p.Param.Value) {
		return "", false
	}
	return p.Param.Value, true
}
