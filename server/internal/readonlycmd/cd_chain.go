package readonlycmd

import (
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// evaluateCDChain evaluates a flattened command line that contains a `cd`
// segment. It is only reached for node-local dispatch scopes (policy.local),
// where the filesystem can be inspected.
//
// When the line is a flat ordered chain (newlines / ';' / '&&'), every pure
// literal `cd` is validated with the same protected/state/space/external rules
// as other paths and the effective working directory is replaced by its physical
// resolved directory for all later segments. Any control-flow shape that could
// give `cd` a different scope (pipes, '||', subshells, groups) or any cd form
// that is not a single literal directory fails closed.
func (policy scope) evaluateCDChain(segments [][]string, line, cwd string, external ExternalClassifier) (Verdict, bool) {
	if !shellread.SequentialChain(line) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}, true
	}
	effCwd := cwd
	for _, w := range segments {
		if w[0] == "cd" {
			// An external classifier owns gated tools, never the cd builtin in
			// practice; honor a handled denial, but still validate and propagate
			// the directory ourselves so cwd tracking cannot be bypassed.
			if external != nil {
				if handled, allowed := external(w[0], w[1:], effCwd); handled && !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
			}
			next, verdict := policy.evalCDSegment(w, effCwd)
			if !verdict.Allowed {
				return verdict, true
			}
			effCwd = next
			continue
		}
		if external != nil {
			if handled, allowed := external(w[0], w[1:], effCwd); handled {
				if !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}, true
				}
				continue
			}
		}
		denied := false
		policy.denied = &denied
		if !policy.safeReadonlySegment(w, effCwd) {
			code := "deny_command_unproven"
			if denied {
				code = "deny_protected_path"
			}
			return Verdict{Code: code, Subject: w[0]}, true
		}
	}
	return Verdict{Allowed: true}, true
}

// evalCDSegment validates one literal cd and returns its physical directory.
func (policy scope) evalCDSegment(w []string, cwd string) (string, Verdict) {
	dir, ok := parseLiteralCD(w[1:])
	if !ok {
		// Bare `cd` (HOME), `cd -` (OLDPWD), extra arguments or unsupported
		// flags are not a single provable literal directory. Variable and
		// command-substitution forms already fail CheckedPipeline with
		// deny_shell_syntax before reaching this propagator.
		return "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	// Reuse the exact path gate other segments and `git -C` use (syntax,
	// credential/protected targets, state, space and external rules).
	denied := false
	policy.denied = &denied
	if !policy.readPath(dir, cwd, false) {
		code := "deny_command_unproven"
		if denied {
			code = "deny_protected_path"
		}
		return "", Verdict{Code: code, Subject: "cd"}
	}
	resolved, ok := policy.resolve(dir, cwd)
	if !ok {
		return "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	if policy.protectedAncestor(resolved) {
		// Refuse to land on a home/state root or a filesystem root, mirroring
		// the `git -C` guard. Deeper ordinary subdirectories are unaffected.
		return "", Verdict{Code: "deny_protected_path", Subject: "cd"}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		// A cd target that is missing or not a directory cannot be the effective
		// cwd; tolerating it here would recreate the missing-relative-path
		// confusion the propagation exists to close.
		return "", Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	return resolved, Verdict{Allowed: true}
}

// parseLiteralCD accepts only `cd [-P|-L|--] <single-literal-dir>`. The words
// have already been proven literal (no expansion/glob) by CheckedPipeline.
func parseLiteralCD(args []string) (string, bool) {
	dir := ""
	afterDashDash := false
	for _, a := range args {
		if !afterDashDash {
			if a == "--" {
				afterDashDash = true
				continue
			}
			if a == "-P" || a == "-L" {
				continue
			}
			// Reject `-` (OLDPWD), combined/unknown flags such as `-e`/`-PL`.
			if strings.HasPrefix(a, "-") {
				return "", false
			}
		}
		if dir != "" {
			return "", false // more than one directory argument
		}
		dir = a
	}
	if dir == "" {
		return "", false // bare `cd` resolves to $HOME
	}
	return dir, true
}
