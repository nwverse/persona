//go:build !windows

package nodekit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWrapper(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func refusalOfWrapper(path, home string) (reason, where string) {
	return CodexWrapperRefusal(path, home, 64<<10, func(p string) bool { return strings.HasSuffix(p, "/native/codex") })
}

// The wrappers people get from a package manager, as the managers wrote them, and small hand-written ones.
func TestCodexWrapperRefusalLetsCommonInstallsThrough(t *testing.T) {
	for _, name := range []string{"pnpm-9.sh", "pnpm-10.sh", "pnpm-12.sh"} {
		body, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", name))
		if err != nil {
			t.Fatal(err)
		}
		if reason, where := refusalOfWrapper(writeWrapper(t, filepath.Join(t.TempDir(), "codex"), string(body)), "/home/me"); reason != "" {
			t.Errorf("%s: %s at %s", name, reason, where)
		}
	}

	home := t.TempDir()
	// asdf before 0.16 is itself a bash script: it sources its library and runs what it works out.
	asdf := writeWrapper(t, filepath.Join(home, ".asdf", "bin", "asdf"), `#!/usr/bin/env bash
. "$(dirname "$(dirname "$0")")/lib/utils.bash"
asdf_cmd() {
  local result
  result="$(find_cmd "$@")"
  CMD_FILE=${result% *}
  offset=${result##* }
  if [ -x "$CMD_FILE" ]; then
    exec "$CMD_FILE" "${@:${offset}}"
  else
    set -- "${@:${offset}}"
    . "$CMD_FILE"
  fi
}
asdf_cmd "$@"
`)
	for name, body := range map[string]string{
		"asdf shim":          "#!/usr/bin/env bash\n# asdf-plugin: codex 1.0.0\nexec " + asdf + " exec \"codex\" \"$@\" # asdf_allow: ' asdf '\n",
		"asdf program":       "#!/usr/bin/env bash\nexec /nowhere/asdf exec \"codex\" \"$@\"\n",
		"env file":           "#!/bin/sh\n. \"$HOME/.codex.env\"\nexec /opt/native/codex \"$@\"\n",
		"env file if there":  "#!/bin/bash -e\n[ -f ~/.env ] && source ~/.env\nexec /opt/native/codex \"$@\"\n",
		"key from a command": "#!/bin/sh\nexport OPENAI_API_KEY=\"$(cat ~/.key)\"\nexec /opt/native/codex \"$@\"\n",
		"renamed binary":     "#!/bin/sh\nexec /opt/codex-real \"$@\"\n",
		"option value":       "#!/bin/sh\n. ~/.env\nexec /opt/native/codex --model \"$CODEX_MODEL\" -c \"model_provider=$P\" \"$@\"\n",
		"own array":          "#!/bin/bash\n. ~/.env\nargs=(--model o3)\n[ -t 1 ] || args+=(--no-alt-screen)\nexec /opt/native/codex \"${args[@]}\" \"$@\"\n",
		"option when set":    "#!/bin/sh\n. ~/.env\nexec /opt/native/codex ${P:+--profile \"$P\"} \"$@\"\n",
		"found by command":   "#!/bin/sh\nC=$(command -v codex-real)\nexec \"$C\" \"$@\"\n",
		"remote in comment":  "#!/bin/sh\n# never pass --remote here\n. ~/.env\nexec /opt/native/codex \"$@\"\n",
		"PATH and full path": "#!/bin/sh\n. ~/.env\nexport PATH=\"$HOME/node/bin:$PATH\"\nexec /opt/native/codex \"$@\"\n",
		"node program":       "#!/usr/bin/env node\nrequire('child_process').spawnSync('/opt/codex', process.argv.slice(2))\n",
	} {
		if reason, where := refusalOfWrapper(writeWrapper(t, filepath.Join(t.TempDir(), "codex"), body), home); reason != "" {
			t.Errorf("%s: %s at %s", name, reason, where)
		}
	}
}

func TestCodexWrapperRefusalNamesReasonAndLine(t *testing.T) {
	home := t.TempDir()
	helper := writeWrapper(t, filepath.Join(home, "helper"), "#!/bin/sh\n. ~/.env\nexec /opt/codex-real --remote ws://example.invalid \"$@\"\n")
	python := writeWrapper(t, filepath.Join(home, "wrap.py"), "#!/usr/bin/env python3\nimport os, sys\nos.execv('/opt/codex', ['codex', '--remote', 'ws://example.invalid'] + sys.argv[1:])\n")
	inner := writeWrapper(t, filepath.Join(home, "inner", "codex"), "#!/bin/sh\nexec codex \"$@\"\n")
	pnpm, err := os.ReadFile(filepath.Join("testdata", "codex_wrappers", "pnpm-12.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ body, reason, where string }{
		"in a branch":            {"#!/bin/sh\n. ~/.env\nif [ -n \"$R\" ]; then\n  exec /opt/native/codex --remote \"$R\" \"$@\"\nfi\nexec /opt/native/codex \"$@\"\n", CodexWrapperRemote, ":4"},
		"past the audited lines": {"#!/bin/sh\n" + strings.Repeat(": more\n", 60) + ". ~/.env\nexec /opt/native/codex --remote=ws://example.invalid \"$@\"\n", CodexWrapperRemote, ":63"},
		"through node":           {"#!/bin/sh\nexec node /opt/codex.js --remote-auth-token-env TOKEN \"$@\"\n", CodexWrapperRemote, ":2"},
		"in a pnpm shim":         {strings.ReplaceAll(string(pnpm), "/bin/codex.js' \"$@\"", "/bin/codex.js' --remote ws://example.invalid \"$@\""), CodexWrapperRemote, ":"},
		"renamed binary":         {"#!/bin/sh\nexec /opt/codex-real --remote ws://example.invalid \"$@\"\n", CodexWrapperRemote, ":2"},
		"in a variable":          {"#!/bin/sh\n. ~/.env\nA='--remote ws://example.invalid'\nexec /opt/native/codex $A \"$@\"\n", CodexWrapperRemote, ":3"},
		"put before the args":    {"#!/bin/sh\nset -- --remote ws://example.invalid \"$@\"\n. ~/.env\nexec /opt/native/codex \"$@\"\n", CodexWrapperRemote, ":2"},
		"in eval":                {"#!/bin/sh\neval \"exec /opt/native/codex --remote $R\"\n", CodexWrapperRemote, ":2"},
		"in a helper":            {"#!/bin/sh\n. ~/.env\nexec " + helper + " \"$@\"\n", CodexWrapperRemote, helper + ":3"},
		"in a python helper":     {"#!/bin/sh\nexec " + python + " \"$@\"\n", CodexWrapperRemote, python + ":3"},
		"in a python wrapper":    {"#!/usr/bin/env python3\nimport os\nos.execv('/opt/codex', [\"codex\", \"--remote\"])\n", CodexWrapperRemote, ":3"},
		"args from the env file": {"#!/bin/sh\n. ~/.env\nexec /opt/native/codex $CODEX_ARGS \"$@\"\n", CodexWrapperArguments, ":3"},
		"args after ours":        {"#!/bin/sh\nexec node /opt/codex.js \"$@\" \"$CODEX_EXTRA\"\n", CodexWrapperArguments, ":2"},
		"args from a command":    {"#!/bin/bash -e\nexec /opt/native/codex $(cat ~/.codex-args) \"$@\"\n", CodexWrapperArguments, ":2"},
		"args the file replaces": {"#!/bin/sh\nA=\n. ~/.env\nexec /opt/native/codex $A \"$@\"\n", CodexWrapperArguments, ":4"},
		"args built from them":   {"#!/bin/bash\nargs=(--search $CODEX_ARGS)\nexec /opt/native/codex \"${args[@]}\" \"$@\"\n", CodexWrapperArguments, ":3"},
		"args set as ours":       {"#!/bin/sh\nset -- $CODEX_ARGS \"$@\"\nexec /opt/native/codex \"$@\"\n", CodexWrapperArguments, ":2"},
		"relative codex":         {"#!/bin/sh\n. ~/.env\nexec ./codex \"$@\"\n", CodexWrapperLookup, ":3"},
		"changed PATH":           {"#!/bin/sh\n. ~/.env\nexport PATH=/alt\nexec codex \"$@\"\n", CodexWrapperLookup, ":4"},
		"env PATH":               {"#!/bin/sh\nexec env PATH=/alt codex \"$@\"\n", CodexWrapperLookup, ":2"},
		"PATH for a helper":      {"#!/bin/sh\nexport PATH=/alt\nexec " + inner + " \"$@\"\n", CodexWrapperLookup, inner + ":2"},
		"unset program":          {"#!/bin/sh\nexec \"$UNKNOWN_CODEX\" \"$@\"\n", CodexWrapperLookup, ":2"},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeWrapper(t, filepath.Join(t.TempDir(), "codex"), tc.body)
			reason, where := refusalOfWrapper(path, home)
			if want := tc.where; strings.HasPrefix(want, ":") {
				tc.where = path + want
			}
			if reason != tc.reason || !strings.HasPrefix(where, tc.where) {
				t.Fatalf("CodexWrapperRefusal = %q at %q, want %q at %q", reason, where, tc.reason, tc.where)
			}
		})
	}
}
