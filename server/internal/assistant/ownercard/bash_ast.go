package ownercard

import (
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
	"mvdan.cc/sh/v3/syntax"
)

const maxBashASTBytes = 16 << 10

// bashRiskText parses a Bash command into an AST and returns a risk-scannable text representation that omits
// natural-language message arguments and read-only inspection/test arguments of recognized ordinary local
// development commands while strictly preserving all destructive/outward redlines.
//
// Fail-closed contract: if the command cannot be cleanly parsed into a list/pipeline of simple commands (for
// example, on syntax errors, subshells, loops, conditionals, arbitrary command substitutions, dynamic redirects,
// or unknown constructs), it returns ("", false) so the caller falls back to full-text keyword scanning.
func bashRiskText(cmd string) (string, bool) {
	if strings.TrimSpace(cmd) == "" || len(cmd) > maxBashASTBytes || strings.ContainsRune(cmd, 0) {
		return "", false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil || len(file.Stmts) == 0 {
		return "", false
	}
	var calls []*syntax.CallExpr
	var redirs [][]*syntax.Redirect
	for _, st := range file.Stmts {
		if !collectSimpleCalls(st, &calls, &redirs) {
			return "", false
		}
	}
	if len(calls) == 0 {
		return "", false
	}
	var parts []string
	for i, call := range calls {
		callText, ok := simpleCallRiskText(call, redirs[i])
		if !ok {
			return "", false
		}
		if callText != "" {
			parts = append(parts, callText)
		}
	}
	return strings.Join(parts, "\n"), true
}

func collectSimpleCalls(st *syntax.Stmt, calls *[]*syntax.CallExpr, redirs *[][]*syntax.Redirect) bool {
	if st == nil || st.Background || st.Coprocess {
		return false
	}
	switch c := st.Cmd.(type) {
	case *syntax.CallExpr:
		*calls = append(*calls, c)
		*redirs = append(*redirs, st.Redirs)
		return true
	case *syntax.BinaryCmd:
		if len(st.Redirs) > 0 {
			return false
		}
		switch c.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return collectSimpleCalls(c.X, calls, redirs) && collectSimpleCalls(c.Y, calls, redirs)
		}
	}
	return false
}

// bashSafeEnvVar reports whether an inline env assignment before a command is a benign local/build setting.
func bashSafeEnvVar(name string) bool {
	switch name {
	case "LANG", "LANGUAGE", "LC_ALL", "LC_COLLATE", "LC_CTYPE", "LC_MESSAGES", "LC_NUMERIC", "LC_TIME", "TZ",
		"NO_COLOR", "CLICOLOR", "FORCE_COLOR", "TERM",
		"CGO_ENABLED", "GOOS", "GOARCH", "GOFLAGS", "GOTOOLCHAIN", "GOPROXY", "GOWORK", "GOEXPERIMENT",
		"CI", "NODE_ENV", "VITEST", "VITE_CONFIG_NATIVE_IGNORE_WARNING", "RUST_LOG", "RUST_BACKTRACE",
		"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy",
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE", "GIT_PAGER", "GIT_TERMINAL_PROMPT":
		return true
	}
	return strings.HasPrefix(name, "LC_")
}

// simpleCallRiskText classifies one simple command AST node into the text that should be scanned by
// userApprovalMatchWords. Returning ("", true) means the command is a recognized safe local/read-only command
// with no owner-risk action; returning (non-empty, true) preserves exact tokens (including synthetic redline
// tokens such as "delete" or "send" for git redlines) for keyword scanning; returning ("", false) fails closed.
func simpleCallRiskText(call *syntax.CallExpr, redirs []*syntax.Redirect) (string, bool) {
	if len(call.Args) == 0 {
		return "", false
	}
	// Check redirects first: safe commands only allow benign redirects (stdout/stderr to /dev/null or fd dup,
	// or plain local file input redirect without /dev/tcp or /dev/udp).
	hasSafeRedirs := true
	for _, r := range redirs {
		if !isBenignRedirect(r) {
			hasSafeRedirs = false
			break
		}
	}
	// Check inline env assignments.
	hasSafeAssigns := true
	var assignTexts []string
	for _, a := range call.Assigns {
		if a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Name == nil {
			return "", false
		}
		val, ok := literalWordValue(a.Value)
		if !ok {
			return "", false
		}
		if !bashSafeEnvVar(a.Name.Value) {
			hasSafeAssigns = false
		}
		assignTexts = append(assignTexts, a.Name.Value+"="+val)
	}

	// Extract command name (must be a pure literal word).
	prog, ok := literalWordValue(call.Args[0])
	if !ok || prog == "" {
		return "", false
	}

	// Try recognized local development commands when redirects and inline env assignments are benign.
	if hasSafeRedirs && hasSafeAssigns && !strings.ContainsAny(prog, `/\`) {
		if prog == "git" {
			return gitCallRiskText(call.Args[1:])
		}
		// Any other command with strictly literal arguments.
		if args, allLit := literalWords(call.Args[1:]); allLit {
			if text, handled := knownLocalDevCallRiskText(prog, args, redirs); handled {
				return text, true
			}
		}
	}

	// For any unrecognized command (or unsafe redirects/env), require all arguments to be literal
	// (no hidden command substitutions or dynamic expansions) so we can still scan them safely;
	// if any argument has dynamic shell expansion/substitution, fail closed to full-text scanning.
	args, allLit := literalWords(call.Args[1:])
	if !allLit {
		return "", false
	}
	var rawTokens []string
	rawTokens = append(rawTokens, assignTexts...)
	rawTokens = append(rawTokens, prog)
	rawTokens = append(rawTokens, args...)
	for _, r := range redirs {
		target, ok := literalWordValue(r.Word)
		if !ok {
			return "", false
		}
		if r.Hdoc != nil {
			return "", false
		}
		rawTokens = append(rawTokens, target)
	}
	return strings.Join(rawTokens, " "), true
}

func isBenignRedirect(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil {
		return false
	}
	if r.N != nil && !isASCIIDigits(r.N.Value) {
		return false
	}
	target, ok := literalWordValue(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.RdrIn:
		return !strings.HasPrefix(target, "/dev/tcp/") && !strings.HasPrefix(target, "/dev/udp/")
	case syntax.DplIn, syntax.DplOut:
		return target == "-" || isASCIIDigits(target)
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return target == "/dev/null"
	}
	return false
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// gitCallRiskText evaluates a `git ...` AST call.
//
// Redlines preserved strictly:
//   - git send-email -> outward ("send")
//   - git branch -d / -D / --delete -> irreversible ("delete")
//   - git tag -d / --delete -> irreversible ("delete")
//   - git push --delete / -d / :<ref> / +:<ref> / -f / --force / --force-with-lease / --force-if-includes / +<refspec> -> irreversible ("delete")
//   - git push --exec / --receive-pack -> fail closed
//   - git clean with -f / --force -> irreversible ("delete")
//   - git reset --hard -> irreversible ("delete")
//   - git rm -> irreversible ("delete")
//   - git diff/log/show/... with --output / --ext-diff / --textconv -> fail closed
//   - git submodule / git bisect / git am / git apply / unknown subcommands -> fail closed
//   - Any non-literal argument other than a single-quoted literal `$(cat <<'EOF' ... EOF)` (or `<<-'EOF'`)
//     in a `-m` / `--message` value -> fail closed.
//   - Any `-c` config override that could execute hooks/commands or unrecognized subcommand -> fail closed
//     (except safe read-only/proxy `-c` such as `http.proxy=...` / `https.proxy=...` / `core.quotepath=...` / `color.ui=...`).
func gitCallRiskText(argWords []*syntax.Word) (string, bool) {
	i := 0
	for i < len(argWords) {
		w, ok := literalWordValue(argWords[i])
		if !ok {
			return "", false
		}
		if !strings.HasPrefix(w, "-") {
			break
		}
		switch w {
		case "-C":
			if i+1 >= len(argWords) {
				return "", false
			}
			if _, ok := literalWordValue(argWords[i+1]); !ok {
				return "", false
			}
			i += 2
		case "-c":
			if i+1 >= len(argWords) {
				return "", false
			}
			cfg, ok := literalWordValue(argWords[i+1])
			if !ok || !isBenignGitConfigOverride(cfg) {
				return "", false
			}
			i += 2
		case "--no-pager", "--paginate", "-p", "--bare", "--no-replace-objects", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs":
			i++
		default:
			if strings.HasPrefix(w, "--git-dir=") || strings.HasPrefix(w, "--work-tree=") {
				i++
				continue
			}
			return "", false
		}
	}
	if i >= len(argWords) {
		return "", false
	}
	sub, ok := literalWordValue(argWords[i])
	if !ok {
		return "", false
	}
	rest := argWords[i+1:]

	switch sub {
	case "send-email":
		return "git send-email", true

	case "rm":
		return "git delete", true

	case "status", "diff", "log", "show", "blame", "shortlog", "rev-parse", "rev-list",
		"describe", "ls-files", "ls-tree", "cat-file", "merge-base", "name-rev",
		"check-ignore", "for-each-ref", "show-ref", "symbolic-ref", "grep", "reflog", "whatchanged":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		if gitReadCommandHasUnsafeFlag(args) {
			return "", false
		}
		return "", true

	case "checkout", "switch":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "-f" || a == "--force" {
				return "git " + sub + " delete", true
			}
		}
		return "", true

	case "add", "stage", "restore", "fetch", "pull", "merge", "rebase",
		"cherry-pick", "revert", "format-patch", "worktree":
		// merge/revert may carry -m; handle message-bearing subcommands safely.
		if sub == "merge" || sub == "revert" {
			return gitMessageCommandRiskText(rest, false)
		}
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		// Check redlines on subcommands that can delete or discard work.
		if sub == "worktree" && len(args) > 0 && (args[0] == "remove" || args[0] == "prune") {
			return "git worktree delete", true
		}
		if sub == "rebase" {
			for _, a := range args {
				if a == "-x" || a == "--exec" || strings.HasPrefix(a, "--exec=") || strings.HasPrefix(a, "-x") {
					return "", false
				}
			}
		}
		if sub == "fetch" || sub == "pull" {
			for _, a := range args {
				if a == "--" {
					break
				}
				if a == "--upload-pack" || strings.HasPrefix(a, "--upload-pack=") {
					return "", false
				}
			}
		}
		return "", true

	case "commit":
		return gitMessageCommandRiskText(rest, true)

	case "tag":
		if hasGitDeleteFlag(rest, true) {
			return "git tag delete", true
		}
		return gitMessageCommandRiskText(rest, false)

	case "notes":
		return gitNotesRiskText(rest)

	case "stash":
		if len(rest) > 0 {
			if first, ok := literalWordValue(rest[0]); ok && (first == "drop" || first == "clear") {
				return "git stash delete", true
			}
		}
		return gitMessageCommandRiskText(rest, false)

	case "branch":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--delete" || a == "-d" || a == "-D" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "dD")) {
				return "git branch delete", true
			}
		}
		return "", true

	case "push":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		return gitPushRiskText(args)

	case "clean":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--force" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'f')) {
				return "git clean delete", true
			}
		}
		return "", true

	case "reset":
		args, allLit := literalWords(rest)
		if !allLit {
			return "", false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			if a == "--hard" {
				return "git reset delete", true
			}
		}
		return "", true
	}

	// Unknown or arbitrary-exec git subcommands (e.g., submodule, bisect, am, apply): fail closed.
	return "", false
}

// gitReadCommandHasUnsafeFlag reports whether a normally read-only git subcommand (diff/log/show/...)
// carries a flag that writes a file (--output) or invokes an external diff/textconv helper.
func gitReadCommandHasUnsafeFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--output" || strings.HasPrefix(a, "--output=") ||
			a == "--ext-diff" || a == "--textconv" {
			return true
		}
	}
	return false
}

func isBenignGitConfigOverride(cfg string) bool {
	key, _, hasEq := strings.Cut(cfg, "=")
	if !hasEq {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "http.proxy", "https.proxy", "http.sslverify", "core.quotepath", "color.ui",
		"user.name", "user.email", "commit.gpgsign", "tag.gpgsign", "fetch.prune",
		"advice.detachedhead", "diff.noprefix":
		return true
	}
	return false
}

func hasGitDeleteFlag(words []*syntax.Word, allowShortD bool) bool {
	for _, w := range words {
		val, ok := literalWordValue(w)
		if !ok {
			continue
		}
		if val == "--" {
			break
		}
		if val == "--delete" || (allowShortD && (val == "-d" || val == "-D" || (strings.HasPrefix(val, "-") && !strings.HasPrefix(val, "--") && strings.ContainsAny(val[1:], "dD")))) {
			return true
		}
	}
	return false
}

// gitPushRiskText inspects `git push` arguments:
//   - `--exec` / `--receive-pack` (separate or `=value`) can execute arbitrary programs -> fail closed.
//   - Ref deletion (`--delete`, `-d`, bundled `-d`, `:ref`, `+:ref`) or force-push (`-f`, bundled `-f`,
//     `--force`, `--force-with-lease`, `--force-with-lease=...`, `--force-if-includes`, `+refspec`)
//     -> irreversible redline ("git push delete").
//   - Ordinary non-force push -> safe for supervisor ("", true).
func gitPushRiskText(args []string) (string, bool) {
	afterDashDash := false
	skipNext := false
	hasIrreversible := false
	for _, a := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if !afterDashDash {
			if a == "--" {
				afterDashDash = true
				continue
			}
			if a == "--exec" || strings.HasPrefix(a, "--exec=") ||
				a == "--receive-pack" || strings.HasPrefix(a, "--receive-pack=") {
				return "", false
			}
			if a == "--delete" || a == "-d" ||
				a == "--force" || a == "-f" ||
				a == "--force-with-lease" || strings.HasPrefix(a, "--force-with-lease=") ||
				a == "--force-if-includes" {
				hasIrreversible = true
				continue
			}
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "df") {
				hasIrreversible = true
				continue
			}
			if a == "-o" || a == "--push-option" || a == "--repo" {
				skipNext = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		// Refspec: `:<dst>` / `+:<dst>` deletes, `+<src>:<dst>` or `+<branch>` force-updates.
		if strings.HasPrefix(a, "+") && len(a) > 1 {
			hasIrreversible = true
			continue
		}
		if strings.HasPrefix(a, ":") && a != ":" {
			hasIrreversible = true
			continue
		}
	}
	if hasIrreversible {
		return "git push delete", true
	}
	return "", true
}

// gitMessageCommandRiskText validates arguments for `git commit` or `git tag`, allowing literal message
// arguments as well as the standard single-quoted literal heredoc form `"$(cat <<'EOF'\n...\nEOF\n)"`
// (and `<<-'EOF'`) on `-m` / `--message`. Any other command substitution or expansion fails closed.
func gitMessageCommandRiskText(words []*syntax.Word, isCommit bool) (string, bool) {
	afterDashDash := false
	for i := 0; i < len(words); i++ {
		if !afterDashDash {
			if lit, ok := literalWordValue(words[i]); ok {
				if lit == "--" {
					afterDashDash = true
					continue
				}
				if lit == "-m" || lit == "--message" {
					if i+1 >= len(words) {
						return "", false
					}
					if !isSafeMessageWord(words[i+1]) {
						return "", false
					}
					i++
					continue
				}
				// Handle bundled short flags ending in 'm', e.g., -am "msg" or -sm "msg" for git commit,
				// or -am "msg" for git tag.
				if strings.HasPrefix(lit, "-") && !strings.HasPrefix(lit, "--") && len(lit) > 2 && lit[len(lit)-1] == 'm' {
					if !isSafeShortMessageCluster(lit[1:len(lit)-1], isCommit) {
						return "", false
					}
					if i+1 >= len(words) {
						return "", false
					}
					if !isSafeMessageWord(words[i+1]) {
						return "", false
					}
					i++
					continue
				}
				// Literal `-m<msg>` or `--message=<msg>` is already a pure literal word.
				continue
			}
			// Non-literal word: only allow `--message="$(cat <<'EOF'...)"` or `-m"$(cat <<'EOF'...)"`.
			if isSafePrefixedMessageWord(words[i]) {
				continue
			}
			return "", false
		}
		if _, ok := literalWordValue(words[i]); !ok {
			return "", false
		}
	}
	return "", true
}

func isSafeShortMessageCluster(flags string, isCommit bool) bool {
	allowed := "asf"
	if isCommit {
		allowed = "asnvqe"
	}
	for i := 0; i < len(flags); i++ {
		if !strings.ContainsRune(allowed, rune(flags[i])) {
			return false
		}
	}
	return true
}

func gitNotesRiskText(words []*syntax.Word) (string, bool) {
	for i := 0; i < len(words); i++ {
		lit, ok := literalWordValue(words[i])
		if ok {
			if i == 0 && (lit == "remove" || lit == "prune") {
				return "git notes delete", true
			}
			if lit == "-m" || lit == "--message" {
				if i+1 >= len(words) || !isSafeMessageWord(words[i+1]) {
					return "", false
				}
				i++
				continue
			}
			continue
		}
		if isSafePrefixedMessageWord(words[i]) {
			continue
		}
		return "", false
	}
	return "", true
}

// isSafeMessageWord reports whether w is either a pure literal word or a single-quoted literal heredoc
// command substitution `$(cat <<'EOF' ... EOF)` / `"$(cat <<'EOF' ... EOF)"` (also accepting `<<-'EOF'`).
func isSafeMessageWord(w *syntax.Word) bool {
	if w == nil {
		return false
	}
	if _, ok := literalWordValue(w); ok {
		return true
	}
	return isLiteralCatHeredocWord(w)
}

// isSafePrefixedMessageWord handles `--message="$(cat <<'EOF' ... EOF)"` or `-m"$(cat <<'EOF' ... EOF)"`.
func isSafePrefixedMessageWord(w *syntax.Word) bool {
	if w == nil || len(w.Parts) != 2 {
		return false
	}
	lit, ok := w.Parts[0].(*syntax.Lit)
	if !ok || (lit.Value != "--message=" && lit.Value != "-m") {
		return false
	}
	return isLiteralCatHeredocPart(w.Parts[1])
}

func isLiteralCatHeredocWord(w *syntax.Word) bool {
	if w == nil || len(w.Parts) != 1 {
		return false
	}
	return isLiteralCatHeredocPart(w.Parts[0])
}

func isLiteralCatHeredocPart(part syntax.WordPart) bool {
	var cs *syntax.CmdSubst
	switch p := part.(type) {
	case *syntax.CmdSubst:
		cs = p
	case *syntax.DblQuoted:
		if p.Dollar || len(p.Parts) != 1 {
			return false
		}
		var ok bool
		cs, ok = p.Parts[0].(*syntax.CmdSubst)
		if !ok {
			return false
		}
	default:
		return false
	}
	if cs == nil || cs.TempFile || cs.ReplyVar || len(cs.Stmts) != 1 {
		return false
	}
	st := cs.Stmts[0]
	if st == nil || st.Background || st.Coprocess || st.Negated || len(st.Redirs) != 1 {
		return false
	}
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) != 1 {
		return false
	}
	prog, ok := literalWordValue(call.Args[0])
	if !ok || prog != "cat" {
		return false
	}
	r := st.Redirs[0]
	if r == nil || r.N != nil || (r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc) {
		return false
	}
	// Require a single-quoted delimiter (e.g., <<'EOF' or <<-'EOF') so the shell performs zero expansion
	// inside the heredoc body.
	if !isSingleQuotedDelimiter(r.Word) {
		return false
	}
	if r.Hdoc == nil {
		return true
	}
	for _, hp := range r.Hdoc.Parts {
		if _, ok := hp.(*syntax.Lit); !ok {
			return false
		}
	}
	return true
}

func isSingleQuotedDelimiter(w *syntax.Word) bool {
	if w == nil || len(w.Parts) != 1 {
		return false
	}
	sq, ok := w.Parts[0].(*syntax.SglQuoted)
	return ok && !sq.Dollar && sq.Value != ""
}

// knownLocalDevCallRiskText handles non-git ordinary local development and read-only commands inside
// simple/compound Bash pipelines so natural-language test names, search patterns, or echo messages
// (e.g., `go test -run TestDelete ... && git status`, `rg delete ./internal && git diff`) do not
// falsely trigger owner-only escalation.
func knownLocalDevCallRiskText(prog string, args []string, redirs []*syntax.Redirect) (string, bool) {
	// 1. Read-only inspection commands proven by shellread (e.g., rg, grep, cat, ls, head, tail, jq, wc, diff, cd, echo, printf).
	if shellreadCommandAllows(prog, args) {
		return "", true
	}
	// 2. Ordinary local test/build/lint commands.
	switch prog {
	case "go":
		if len(args) > 0 {
			switch args[0] {
			case "test", "vet", "build", "fmt", "list", "doc", "version", "env", "mod":
				for _, a := range args[1:] {
					if a == "-exec" || strings.HasPrefix(a, "-exec=") || a == "-toolexec" || strings.HasPrefix(a, "-toolexec=") {
						return "", false
					}
				}
				if args[0] == "mod" {
					if len(args) <= 1 {
						return "", false
					}
					switch args[1] {
					case "tidy", "download", "verify", "graph", "why":
						return "", true
					default:
						return "", false
					}
				}
				return "", true
			}
		}
	case "gofmt":
		return "", true
	case "cargo":
		if len(args) > 0 {
			switch args[0] {
			case "test", "check", "clippy", "build", "fmt":
				return "", true
			}
		}
	case "swift":
		if len(args) > 0 && (args[0] == "test" || args[0] == "build") {
			return "", true
		}
	case "vitest", "jest", "pytest", "tsc":
		return "", true
	case "npm", "pnpm", "yarn", "bun":
		if len(args) > 0 {
			switch args[0] {
			case "test", "lint", "typecheck", "check", "ci":
				return "", true
			case "run":
				if len(args) > 1 {
					switch args[1] {
					case "test", "lint", "typecheck", "check", "build", "format":
						return "", true
					}
				}
			}
		}
	case "npx":
		if len(args) > 0 {
			switch path.Base(args[0]) {
			case "vitest", "jest", "tsc", "eslint", "prettier":
				return "", true
			}
		}
	}
	return "", false
}

// shellreadCommandAllows checks whether a single literal command is proven read-only by shellread.
func shellreadCommandAllows(prog string, args []string) bool {
	if prog == "echo" {
		return true
	}
	if prog == "printf" {
		return len(args) == 0 || !strings.HasPrefix(args[0], "-v")
	}
	// Reconstruct a single quoted command line and delegate to shellread.Command so we never duplicate
	// or loosen shellread's allowlist.
	var b strings.Builder
	b.WriteString(prog)
	for _, a := range args {
		b.WriteByte(' ')
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(a, "'", `'\''`))
		b.WriteByte('\'')
	}
	return shellread.Command(b.String())
}

func literalWords(words []*syntax.Word) ([]string, bool) {
	out := make([]string, 0, len(words))
	for _, w := range words {
		v, ok := literalWordValue(w)
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, true
}

// literalWordValue extracts the unquoted value of w when w contains no shell expansions,
// parameter references, command substitutions, process substitutions, or arithmetic evaluations.
func literalWordValue(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", true
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			raw := p.Value
			for i := 0; i < len(raw); i++ {
				if raw[i] == '\\' && i+1 < len(raw) {
					i++
					if raw[i] != '\n' {
						b.WriteByte(raw[i])
					}
					continue
				}
				b.WriteByte(raw[i])
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(unescapeDoubleQuoted(lit.Value))
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func unescapeDoubleQuoted(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && strings.IndexByte("$`\"\\\n", raw[i+1]) >= 0 {
			i++
			if raw[i] != '\n' {
				b.WriteByte(raw[i])
			}
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}
