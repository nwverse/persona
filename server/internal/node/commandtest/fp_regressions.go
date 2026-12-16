package commandtest

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func LarkHeredocChmodWithoutExecution(t *testing.T, check Check) {
	workDir := filepath.Join(t.TempDir(), "work")
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		// Positive regressions: writing a script via heredoc and marking it executable without running it.
		{"heredoc write with var dir mkdir chmod and echo", "B=" + workDir + "; mkdir -p $B; cat > $B/pull.sh <<'EOF'\n#!/usr/bin/env bash\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x $B/pull.sh; echo ok", 0},
		{"heredoc write to literal path and chmod", "cat > " + workDir + "/pull.sh <<'EOF'\n#!/usr/bin/env bash\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod 755 " + workDir + "/pull.sh", 0},
		{"echo mentioning lark-cli then heredoc write and chmod", "echo 'setup lark-cli script'; cat > " + workDir + "/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x " + workDir + "/pull.sh", 0},

		// Adversarial controls: executing the written script or weakening chmod constraints stays blocked.
		{"heredoc write chmod then invoke via var path", "B=" + workDir + "; mkdir -p $B; cat > $B/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x $B/pull.sh; $B/pull.sh", 1},
		{"heredoc write chmod then invoke via bash", "B=" + workDir + "; mkdir -p $B; cat > $B/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x $B/pull.sh; bash $B/pull.sh", 1},
		{"heredoc write chmod then invoke via relative path", "cd /tmp; cat > a.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x a.sh; ./a.sh", 1},
		{"heredoc write custom chmod path stays blocked", "cat > " + workDir + "/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\n/tmp/chmod +x " + workDir + "/pull.sh", 1},
		{"heredoc write chmod with unknown var stays blocked", "cat > " + workDir + "/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x \"$UNKNOWN\"", 1},
		{"heredoc write chmod with command substitution stays blocked", "cat > " + workDir + "/pull.sh <<'EOF'\nlark-cli im +messages-send --chat-id oc_example --text hi\nEOF\nchmod +x $(echo a.sh)", 1},
		{"heredoc write named lark-cli then chmod stays blocked", "cat > " + workDir + "/lark-cli <<'EOF'\n#!/bin/sh\necho hi\nEOF\nchmod +x " + workDir + "/lark-cli", 1},
		{"echo lark-cli piped to chmod stays blocked", `echo 'lark-cli im +messages-send --text hi' | chmod +x /tmp/a.sh`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.command, tc.cards) })
	}
}

func LarkSafeExportUnsetExitStatusCdAndLoops(t *testing.T, check Check, gate proto.CommandGate) {

	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		// 3a: safe export KEY=literal and plain unset VAR...
		{"safe export before binary variable", `B=/opt/tools/mycli; export MY_ENV=1; timeout 60 $B status`, 0},
		{"export assigns binary variable directly", `export B=/opt/tools/mycli; timeout 60 $B status`, 0},
		{"export multiple literal variables", `B=/opt/tools/mycli; export FOO=bar BAZ=qux; "$B" status`, 0},
		{"unset unrelated variable keeps binary binding", `B=/opt/tools/mycli; unset OTHER_VAR SECOND_VAR; timeout 60 $B status`, 0},
		{"export and unset around repeated binary calls", `B=/opt/tools/mycli; export FOO=1; $B status; unset FOO; timeout 30 $B check`, 0},

		// 3b: read-only exit status $? in echo
		{"echo quoted rc exit status keeps binding", `B=/opt/tools/mycli; $B status; echo "rc=$?"; timeout 60 $B next`, 0},
		{"echo quoted message with exit status keeps binding", `B=/opt/tools/mycli; $B status; echo "done rc=$?"; timeout 60 $B next`, 0},
		{"echo unquoted rc exit status keeps binding", `B=/opt/tools/mycli; $B status; echo rc=$?; timeout 60 $B next`, 0},
		{"echo braced exit status keeps binding", `B=/opt/tools/mycli; $B status; echo "rc=${?}"; timeout 60 $B next`, 0},

		// 3c: leading cd /tmp && B=...; timeout 60 $B ...
		{"leading cd /tmp && assigns binary variable", `cd /tmp && B=/opt/tools/mycli; timeout 60 $B status`, 0},
		{"leading cd /tmp && export assigns binary variable", `cd /tmp && export B=/opt/tools/mycli; timeout 60 $B status`, 0},
		{"leading cd /tmp && chained before echo and binary", `cd /tmp && B=/opt/tools/mycli && echo ok; timeout 60 $B status`, 0},

		// 3d-i: constant literal binary assignment followed by for loop
		{"constant binary with literal for loop", `B=/opt/tools/mycli; for id in 1 2 3; do timeout 15 $B get $id; done`, 0},
		{"constant binary with for loop and echo rc=$?", `B=/opt/tools/mycli; for id in 1 2 3; do timeout 15 $B get $id; echo "rc=$?"; done`, 0},
		{"leading cd /tmp && constant binary with for loop", `cd /tmp && B=/opt/tools/mycli; for id in 1 2 3; do timeout 15 $B get $id; echo "rc=$?"; done`, 0},
		{"export and unset before constant binary for loop", `export MY_ENV=1; B=/opt/tools/mycli; unset OTHER_VAR; for id in 1 2 3; do timeout 15 $B get $id; done`, 0},
		{"constant binary for loop with mkdir rm stat and plain test", `B=/opt/tools/mycli; for id in 1 2; do mkdir -p /tmp/out; [ -d /tmp/out ] && timeout 15 $B get $id; stat /tmp/out; rm -f /tmp/out/x; done`, 0},

		// Adversarial controls for 3a: dangerous export / unset forms stay blocked.
		{"export IFS stays blocked", `B=/opt/tools/mycli; export IFS=/; $B status`, 1},
		{"export PATH stays blocked", `B=/opt/tools/mycli; export PATH=/tmp/evil:$PATH; $B status`, 1},
		{"export LD_PRELOAD stays blocked", `B=/opt/tools/mycli; export LD_PRELOAD=/tmp/evil.so; $B status`, 1},
		{"export LD_AUDIT stays blocked", `B=/opt/tools/mycli; export LD_AUDIT=/tmp/evil.so; $B status`, 1},
		{"export DYLD_INSERT_LIBRARIES stays blocked", `B=/opt/tools/mycli; export DYLD_INSERT_LIBRARIES=/tmp/evil.dylib; $B status`, 1},
		{"export DYLD_LIBRARY_PATH stays blocked", `B=/opt/tools/mycli; export DYLD_LIBRARY_PATH=/tmp/evil; $B status`, 1},
		{"export PYTHONPATH stays blocked", `B=/opt/tools/mycli; export PYTHONPATH=/tmp/evil; $B status`, 1},
		{"export HOME stays blocked", `B=/opt/tools/mycli; export HOME=/tmp/evil; $B status`, 1},
		{"export HISTSIZE stays blocked", `B=/opt/tools/mycli; export HISTSIZE=100; $B status`, 1},
		{"export dynamic command substitution stays blocked", `B=/opt/tools/mycli; export FOO=$(id); $B status`, 1},
		{"export dynamic var expansion stays blocked", `B=/opt/tools/mycli; export FOO="$OTHER"; $B status`, 1},
		{"export -f stays blocked", `B=/opt/tools/mycli; export -f fn; $B status`, 1},
		{"export -n stays blocked", `B=/opt/tools/mycli; export -n B; $B status`, 1},
		{"export append stays blocked", `B=/opt/tools/mycli; export B+=x; $B status`, 1},
		{"export lark-cli send stays blocked", `export B=/usr/local/bin/lark-cli; $B im +messages-send --chat-id oc_example --text hi`, 1},
		{"export gate write stays blocked", `export G=ex; $G POST /messages/example/recall`, 1},
		{"export overwrites binary with lark-cli stays blocked", `B=/opt/tools/mycli; export B=/usr/local/bin/lark-cli; $B im +messages-send --chat-id oc_example --text hi`, 1},
		{"conditional export drops binding", `B=/opt/tools/mycli; false && export B=/opt/tools/other; $B status`, 1},
		{"unset bound binary stays blocked", `B=/opt/tools/mycli; unset B; $B status`, 1},
		{"unset -f stays blocked", `B=/opt/tools/mycli; unset -f fn; $B status`, 1},
		{"unset IFS stays blocked", `B=/opt/tools/mycli; unset IFS; $B status`, 1},
		{"unset PATH stays blocked", `B=/opt/tools/mycli; unset PATH; $B status`, 1},
		{"unset LD_PRELOAD stays blocked", `B=/opt/tools/mycli; unset LD_PRELOAD; $B status`, 1},
		{"unset dynamic variable stays blocked", `B=/opt/tools/mycli; unset "$VAR"; $B status`, 1},
		{"unset array subscript stays blocked", `B=/opt/tools/mycli; unset 'a[B=1]'; $B status`, 1},
		{"unset with file redirect stays blocked", `B=/opt/tools/mycli; unset OTHER > /tmp/out; $B status`, 1},
		{"conditional unset drops binding", `B=/opt/tools/mycli; false && unset B; $B status`, 1},

		// Adversarial controls for 3b: unsafe $? / zsh forms stay blocked.
		{"echo arithmetic clears binding", `B=/opt/tools/mycli; echo "rc=$((1+1))"; $B status`, 1},
		{"echo param default on $? clears binding", `B=/opt/tools/mycli; echo "${?:=1}"; $B status`, 1},
		{"echo zsh subscript on $? clears binding", `B=/opt/tools/mycli; echo "$?[B=7]"; $B status`, 1},
		{"echo zsh modifier on $? clears binding", `B=/opt/tools/mycli; echo "$?:F:B=7:h"; $B status`, 1},
		{"echo zsh equals flag clears binding", `B=/opt/tools/mycli; echo "$=HOME"; $B status`, 1},
		{"echo unquoted leading equals clears binding", `B=/opt/tools/mycli; echo =sh$?; $B status`, 1},

		// Adversarial controls for 3c: non-/tmp or non-first cd && stays blocked.
		{"cd /usr && does not propagate past semicolon", `cd /usr && B=/opt/tools/mycli; timeout 60 $B status`, 1},
		{"non-first cd /tmp && does not propagate past semicolon", `echo hi; cd /tmp && B=/opt/tools/mycli; timeout 60 $B status`, 1},
		{"cd /tmp && lark-cli send stays blocked", `cd /tmp && B=/usr/local/bin/lark-cli; $B im +messages-send --chat-id oc_example --text hi`, 1},
		{"cd /tmp && gate write stays blocked", `cd /tmp && G=ex; $G POST /messages/example/recall`, 1},

		// Adversarial controls for 3d-i: unsafe loops stay blocked.
		{"cd /usr && before loop stays blocked", `cd /usr && B=/opt/tools/mycli; for id in 1 2; do timeout 15 $B get $id; done`, 1},
		{"non-first cd /tmp && before loop stays blocked", `echo hi; cd /tmp && B=/opt/tools/mycli; for id in 1 2; do timeout 15 $B get $id; done`, 1},
		{"export PATH before loop stays blocked", `export PATH=/tmp/evil; B=/opt/tools/mycli; for id in 1 2; do $B get $id; done`, 1},
		{"export lark-cli before loop stays blocked", `export B=/usr/local/bin/lark-cli; for id in 1 2; do $B docs +fetch --doc-id $id; done`, 1},
		{"unset bound binary before loop stays blocked", `B=/opt/tools/mycli; unset B; for id in 1 2; do $B get $id; done`, 1},
		{"loop with unsafe bracket -v stays blocked", `B=/opt/tools/mycli; for id in 1 2; do [ -v 'a[B=1]' ]; $B get $id; done`, 1},
		{"loop binding assignment word into env stays blocked", `for x in PATH=/tmp/evil; do env $x /opt/tools/mycli; done`, 1},
		{"standalone python between binary calls stays blocked per #19111", "B=/opt/tools/mycli; $B fetch > /tmp/out.json\npython3 - <<'PY'\nimport json\nprint(len(json.load(open('/tmp/out.json'))))\nPY\n$B next", 1},
		{"literal opaque program before lark-cli help stays blocked per #11652", `/opt/tools/mycli status && lark-cli docs +fetch --help`, 1},
		{"python script before lark-cli help stays blocked per #11652", `python3 /opt/tools/helper.py run && lark-cli docs +fetch --help`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, tc.command, tc.cards, gate) })
	}
}
