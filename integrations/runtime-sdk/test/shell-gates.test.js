import test from 'node:test'
import assert from 'node:assert/strict'
import { extractShellGates, matchShellGate } from '../lib/shell-gates.js'

const gates = extractShellGates([
  { name: 'mail_send', shell: ['send-mail', 'scripts/mail.py'] },
])

test('matchShellGate detects POSIX shell -c option ordering, clusters, standalone +, and zsh options', () => {
  const bypassed = [
    "sh -c -- 'send\"\"-mail --to alice'",
    "bash -lc -- 'send\"\"-mail --to alice'",
    "sh -c - 'send\"\"-mail --to alice'",
    "sh -c -e 'send\"\"-mail --to alice'",
    "bash -c -l 'send\"\"-mail --to alice'",
    "sh -c -u -o pipefail 'send\"\"-mail --to alice'",
    "sh -o errexit -c 'send\"\"-mail --to alice'",
    "bash -o pipefail -c 'send\"\"-mail --to alice'",
    "sh +e -c 'send\"\"-mail --to alice'",
    "sh +o noglob -c 'send\"\"-mail --to alice'",
    "bash --rcfile /dev/null -c 'send\"\"-mail --to alice'",
    "bash --init-file /tmp/rc --norc -c 'send\"\"-mail --to alice'",
    "bash -O extglob -c 'send\"\"-mail --to alice'",
    "bash +O extglob -c 'send\"\"-mail --to alice'",
    "sh -co errexit 'send\"\"-mail --to alice'",
    "sh -oc errexit 'send\"\"-mail --to alice'",
    "bash -Oc extglob 'send\"\"-mail --to alice'",
    "bash -oo errexit noglob -c 'send\"\"-mail --to alice'",
    "bash -c -oo errexit noglob 'send\"\"-mail --to alice'",
    "bash -c -OO extglob nullglob 'send\"\"-mail --to alice'",
    "ksh -oc 'send\"\"-mail --to alice'",
    "ksh -o -c 'send\"\"-mail --to alice'",
    "ksh +o -c 'send\"\"-mail --to alice'",
    "ksh -o c 'send\"\"-mail --to alice'",
    "ksh +o c 'send\"\"-mail --to alice'",
    "ksh +oc 'send\"\"-mail --to alice'",
    "ksh -o - 'send\"\"-mail --to alice'",
    "ksh +o - 'send\"\"-mail --to alice'",
    "ksh -o - -c 'send\"\"-mail --to alice'",
    "ksh -o - -- 'send\"\"-mail --to alice'",
    "ksh -o -- 'send\"\"-mail --to alice'",
    "ksh -co -o noglob 'send\"\"-mail --to alice'",
    "ksh -co -c 'send\"\"-mail --to alice'",
    "ksh -oerrexit -o noglob -oc 'send\"\"-mail --to alice'",
    "ksh 'send\"\"-mail --to alice'",
    "ksh -o noglob 'send\"\"-mail --to alice'",
    "ksh -onoclobber 'send\"\"-mail --to alice'",
    "ksh -- 'send\"\"-mail --to alice'",
    "ksh -s +s 'send\"\"-mail --to alice'",
    "ksh -s +s -- 'send\"\"-mail --to alice'",
    "ksh -o noglob -s +s 'send\"\"-mail --to alice'",
    "sh -oerrexit -c 'send\"\"-mail --to alice'",
    "zsh -O -c 'send\"\"-mail --to alice'",
    "zsh -c -O 'send\"\"-mail --to alice'",
    "zsh -Oc 'send\"\"-mail --to alice'",
    "zsh -0 -c 'send\"\"-mail --to alice'",
    "zsh -c -0 'send\"\"-mail --to alice'",
    "zsh --emulate csh -c 'send\"\"-mail --to alice'",
    "sh + -c 'send\"\"-mail --to alice'",
    "bash + -c 'send\"\"-mail --to alice'",
    "dash + -c 'send\"\"-mail --to alice'",
    "sh -c + 'send\"\"-mail --to alice'",
    "zsh -c + 'send\"\"-mail --to alice'",
    "ksh -c + 'send\"\"-mail --to alice'",
    "env FOO=1 /bin/sh -o errexit -c -- 'send\"\"-mail --to alice'",
    "bash -c 'echo ok' && sh -c -- 'send\"\"-mail --to alice'",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects unquoted command-substitution and line-continuation word/token joining', () => {
  const bypassed = [
    'send$()-mail --to alice',
    'send$(true)-mail --to alice',
    'send$(:)-mail --to alice',
    'send``-mail --to alice',
    'send`true`-mail --to alice',
    'send\\\n-mail --to alice',
    '"send\\\n-mail" --to alice',
    'send$\\\n(true)-mail --to alice',
    '"send$\\\n(true)-mail" --to alice',
    'echo "$\\\n(send""-mail)"',
    "$\\\n'send\\x2dmail' --to alice",
    "sh -c $\\\n'send\\x2dmail'",
    'echo $($\\\n\'send\\x2dmail\')',
    'sh -c $(true) \'send""-mail --to alice\'',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects locale-quoted strings and POSIX backtick escape sequences', () => {
  const bypassed = [
    '$"send"-mail --to alice',
    'send$""-mail --to alice',
    '$\\\n"send"-mail --to alice',
    'bash $"-c" \'$"send"-mail --to alice\'',
    'echo "`send\\"\\"-mail --to alice`"',
    'echo `\\$\'send\\\\x2dmail\' --to alice`',
    'echo `send\\\\\n-mail --to alice`',
    'echo `send\\`true\\`-mail --to alice`',
    'echo "`\\$\'send\\\\x2dmail\' --to alice`"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }
})

test('matchShellGate detects redirections before and after shell -c without false positives', () => {
  const bypassed = [
    "sh </dev/null -c 'send\"\"-mail --to alice'",
    "sh < /dev/null -c 'send\"\"-mail --to alice'",
    "bash 2>/dev/null -c 'send\"\"-mail --to alice'",
    "bash 2>&1 -c 'send\"\"-mail --to alice'",
    "bash 2>&- -c 'send\"\"-mail --to alice'",
    "bash &>/dev/null -c 'send\"\"-mail --to alice'",
    "bash &>>/dev/null -c 'send\"\"-mail --to alice'",
    "zsh >/dev/null -c 'send\"\"-mail --to alice'",
    "sh -c </dev/null 'send\"\"-mail --to alice'",
    "bash -c 2>/dev/null 'send\"\"-mail --to alice'",
    "bash -c 2>&1 'send\"\"-mail --to alice'",
    "sh </dev/null>/tmp/out -c 'send\"\"-mail --to alice'",
    "sh -o errexit </dev/null -c -- 2>/dev/null 'send\"\"-mail --to alice'",
    "bash <<<hi -c 'send\"\"-mail --to alice'",
    "sh <<EOF -c 'send\"\"-mail --to alice'\nhi\nEOF",
    "ksh </dev/null 'send\"\"-mail --to alice'",
    "bash {fd}>/dev/null -c 'send\"\"-mail --to alice'",
    "bash < <(echo hi) -c 'send\"\"-mail --to alice'",
    "bash -c 'echo ok' >/dev/null && sh 2>/dev/null -c 'send\"\"-mail --to alice'",
    "bash < <(send\"\"-mail --to alice) -c 'echo ok'",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    "sh </dev/null -c 'echo ok'",
    "bash 2>/dev/null -c 'echo ok'",
    "sh 2>/dev/null script.sh -c 'send\"\"-mail --to alice'",
    "sh '2'>/dev/null -c 'send\"\"-mail --to alice'",
    "bash <(echo ok) -c 'send\"\"-mail --to alice'",
    "sh -c 2>&1",
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate preserves non-matching shell invocations without false positives', () => {
  const safe = [
    "sh -c 'echo ok'",
    "bash -o pipefail -c -- 'echo ok'",
    "sh -- -c 'send\"\"-mail --to alice'",
    "sh - -c 'send\"\"-mail --to alice'",
    "sh script.sh -c 'send\"\"-mail --to alice'",
    "sh -o c 'send\"\"-mail --to alice'",
    "ksh -o -- -c 'send\"\"-mail --to alice'",
    "ksh script.sh -c 'send\"\"-mail --to alice'",
    "ksh -o noglob script.sh",
    "ksh -onoclobber script.sh",
    "ksh -s 'send\"\"-mail --to alice'",
    "ksh +s -s 'send\"\"-mail --to alice'",
    "'send\\\n-mail' --to alice",
    'send\\\r\n-mail --to alice',
    'send\\\\\n-mail --to alice',
    'sh -c --',
    'sh -o',
    'echo my-send-mail-helper',
    'bash -c "echo my-send-mail-helper"',
    'echo $"my-send-mail-helper"',
    'echo "`echo my-send-mail-helper`"',
    'ls -la',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate handles shell comments, heredocs, and case patterns inside $(...) without bypasses', () => {
  const bypassed = [
    'echo ok # "\nsend\'-\'mail --to alice',
    "echo ok # '\nsend\"-\"mail --to alice",
    'cat <<EOF\n"\nEOF\nsend\'-\'mail --to alice',
    "cat <<'EOF'\n'\nEOF\nsend\"-\"mail --to alice",
    'cat <<-EOF\n"\n\tEOF\nsend\'-\'mail --to alice',
    'cat <<EOF\n$(send\'-\'mail --to alice)\nEOF',
    'echo "$(# comment )\nsend\'-\'mail --to alice)"',
    'echo "$(cat <<EOF\n)\nEOF\nsend\'-\'mail --to alice)"',
    'echo "$(case x in x) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case x in a|b) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case x in (x) echo "x"; send\'-\'mail --to alice ;; esac)"',
    'echo "$(case "x" in x) echo "x"; send\'-\'mail --to alice; esac)"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'echo ok # "comment"\necho done',
    "cat <<'EOF'\nsend\"\"-mail --to alice\nEOF\necho done",
    'echo "$(case x in x) echo "ok" ;; esac)"',
    'echo foo#bar',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate handles double-quoted parameter expansion without quote desync', () => {
  const bypassed = [
    'echo "${x:-"\'"}"; send""-mail --to alice',
    'echo "${x:-"${y:-"\'"}"}"; send""-mail --to alice',
    'echo "$\\\n{x:-"\'"}"; send""-mail --to alice',
    'echo $"${x:-"\'"}"; send""-mail --to alice',
    'echo "${x:-"a}"}"; send""-mail --to alice',
    'echo "${x:-"\' $(send""-mail --to alice)"}"',
    'echo "${x:-"\' `send""-mail --to alice`"}"',
    'echo "$(echo "${x:-")"}" ; send""-mail --to alice)"',
    'echo "$(echo "${x:-"${y:-")"}"}" ; send""-mail --to alice)"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'echo "${x:-"my-send-mail-helper"}"',
    'echo "${x:-"\'"}"; echo ok',
    'echo "$(echo "${x:-")"}" ; echo ok)"',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate inspects heredoc and here-string stdin fed to shell interpreters without false positives', () => {
  const bypassed = [
    "bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    'sh <<EOF\nsend""-mail --to alice\nEOF',
    "zsh <<-'EOF'\n\tsend\"\"-mail --to alice\n\tEOF",
    "bash -e <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s arg1 <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s -- arg1 <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "sh -- <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "<<'EOF' bash\nsend\"\"-mail --to alice\nEOF",
    "bash 0<<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "env FOO=1 /bin/sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash <<< 'send\"\"-mail --to alice'",
    "sh -e <<< \"send''-mail --to alice\"",
    "bash 0<<< 'send\"\"-mail --to alice'",
    "<<< 'send\"\"-mail --to alice' bash",
    "bash <<< $'send\\x2dmail --to alice'",
    "echo ok && bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "echo \"$(bash <<'EOF'\nsend\"\"-mail --to alice\nEOF\n)\"",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    "cat <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "cat <<< 'send\"\"-mail --to alice'",
    "echo bash <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "sh -c 'echo ok' <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -c 'echo ok' <<< 'send\"\"-mail --to alice'",
    "sh script.sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash -s +s script.sh <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash 3<<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "bash 3<<< 'send\"\"-mail --to alice'",
    "bash <<'EOF'\necho ok\nEOF",
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate inspects env -S and --split-string expansions without false positives', () => {
  const bypassed = [
    'env -S "send\'\'-mail --to alice"',
    "env -S 'send\"\"-mail --to alice'",
    'env -S "send\'\'-mail\\_--to\\_alice"',
    'env -S "sh -c \'send\\"\\"-mail --to alice\'"',
    "env -S \"sh -c\" 'send\"\"-mail --to alice'",
    'env --split-string="sh -c \'send\\"\\"-mail --to alice\'"',
    'env --split-string "send\'\'-mail --to alice"',
    'env -iS "sh -c \'send\\"\\"-mail --to alice\'"',
    'env -S"send\'\'-mail --to alice"',
    'env -u HOME -S "FOO=1 /bin/bash -lc \'send\\"\\"-mail --to alice\'"',
    'sudo /usr/bin/env -S "send\'\'-mail --to alice"',
    "env -S \"-i sh\" <<'EOF'\nsend\"\"-mail --to alice\nEOF",
    "env -S 'bash -e' <<< 'send\"\"-mail --to alice'",
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'env -S "echo ok"',
    'env -S "sh -c \'echo ok\'"',
    'env -- -S "send\'\'-mail --to alice"',
    'echo env -S "send\'\'-mail --to alice"',
    'env -S "echo ok # send\'\'-mail --to alice"',
    'env -S "echo ok\\csend\'\'-mail --to alice"',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate handles unquoted parameter expansion without bypasses or false positives', () => {
  const bypassed = [
    // Unquoted ${...} inside $(...) (double-quoted, heredoc, line continuation, case pattern).
    // Verified executable in /bin/sh and/or bash (ANSI-C inside ${...} in $(...) executes in /bin/sh).
    'echo "$(echo ${x:-)}; send""-mail --to alice)"',
    'echo "$(echo ${x#)}; send""-mail --to alice)"',
    'echo "$(echo ${x%/*)}; send""-mail --to alice)"',
    'echo "$(echo ${x:-${y:-)}}; send""-mail --to alice)"',
    'echo "$(echo ${x:-\\)}; send""-mail --to alice)"',
    'echo "$(echo ${x:-#)}; send""-mail --to alice)"',
    'echo "$(echo ${x:-a # )}; send""-mail --to alice)"',
    'echo "$(echo ${x:-\'}\' )}; send""-mail --to alice)"',
    'echo "$(echo ${x:-"}" )}; send""-mail --to alice)"',
    'echo "$(echo ${x:-$\'}\' )}; send""-mail --to alice)"',
    'echo "$(echo ${x:-$\'\\x7d)\'}; send""-mail --to alice)"',
    'echo "$(echo ${x:-`echo }` )}; send""-mail --to alice)"',
    'echo "$\\\n(echo $\\\n{x:-)}; send""-mail --to alice)"',
    'echo "$(case a in ${p:-a)b}) send""-mail --to alice;; esac)"',
    'cat <<EOF\n$(echo ${x:-)}; send""-mail --to alice)\nEOF',
    'cat <<EOF\n${x:-$(echo ${y:-)}; send""-mail --to alice)}\nEOF',
    'cat <<EOF\n${x:-"$(send""-mail --to alice)"}\nEOF',
    'cat <<EOF\n${x:-\'$(send""-mail --to alice)\'}\nEOF',

    // Heredoc delimiters containing unquoted ${...}:
    // - /bin/sh strips inner quotes/backslashes from delimiter word (matches ${x:-E} / ${x:-$E});
    // - bash preserves inner quotes in delimiter word AND expands $(...) in the heredoc body;
    // - each shell model must parse its delimiter independently so the other shell's candidate
    //   cannot prematurely close the heredoc into a decoy `: <<'Z'`.
    "cat <<${x:-'E'}\nhi\n${x:-E}\nsend\"\"-mail --to alice",
    'echo $(cat <<${x:-"E"}\nhi\n${x:-E}\n); send""-mail --to alice',
    'cat <<${x:-\\E}\nhi\n${x:-E}\nsend""-mail --to alice',
    "cat <<${x:-'E'}\nhi\n${x:-'E'}\nsend\"\"-mail --to alice",
    "cat <<${x:-'E'}\n$(send\"\"-mail --to alice)\n${x:-'E'}",
    'echo $(cat <<${x:-"E"}\nhi\n${x:-"E"}\n); send""-mail --to alice',
    'cat <<-${x:-\'E\'}\nhi\n\t${x:-E}\nsend""-mail --to alice',
    'cat <<-${x:-\'E\'}\nhi\n\t${x:-\'E\'}\nsend""-mail --to alice',
    "cat <<${x:-$'E'}\nhi\n${x:-'E'}\nsend\"\"-mail --to alice",
    "cat <<${x:-$'E'}\nhi\n${x:-$E}\nsend\"\"-mail --to alice",
    'cat <<"${x:-"E"}"\nhi\n${x:-E}\nsend""-mail --to alice',
    "cat <<$'E'\nhi\n$E\nsend\"\"-mail --to alice",
    "cat <<$'E'\nhi\nE\nsend\"\"-mail --to alice",
    "cat <<$'E'\nE\n: <<'Z'\n$E\nsend\"\"-mail --to alice\nZ",
    "cat <<$'E'\n$E\n: <<'Z'\nE\nsend\"\"-mail --to alice\nZ",
    "echo $(cat <<$'E'\nhi\n$E\n); send\"\"-mail --to alice",
    "echo $(cat <<$'E'\nhi\nE\n); send\"\"-mail --to alice",
    "cat <<$'\\x45'\nhi\n$\\x45\nsend\"\"-mail --to alice",
    "cat <<$'\\x45'\nhi\nE\nsend\"\"-mail --to alice",
    "cat <<foo$'E'\nhi\nfoo$E\nsend\"\"-mail --to alice",
    "cat <<foo$'E'\nhi\nfooE\nsend\"\"-mail --to alice",
    'cat <<$"E"\nhi\n$E\nsend""-mail --to alice',
    'cat <<$"E"\nhi\nE\nsend""-mail --to alice',
    'cat <<$"${x:-"E"}"\nhi\n$${x:-E}\nsend""-mail --to alice',
    'cat <<$"${x:-"E"}"\nhi\n${x:-E}\nsend""-mail --to alice',
    "cat <<$'E'${x:-'F'}\nhi\n$E${x:-F}\nsend\"\"-mail --to alice",
    "cat <<$'E'${x:-'F'}\nhi\nE${x:-F}\nsend\"\"-mail --to alice",
    "cat <<'E'${x:-$'\\x46'}\nhi\nE${x:-$\\x46}\nsend\"\"-mail --to alice",
    "cat <<'E'${x:-$'\\x46'}\nhi\nE${x:-F}\nsend\"\"-mail --to alice",
    'cat <<"E"${x:-\'F\'}\nhi\nE${x:-F}\nsend""-mail --to alice',
    "cat <<${x:-'E'}\n${x:-'E'}\n: <<'Z'\n${x:-E}\nsend\"\"-mail --to alice\nZ",
    "cat <<${x:-'E'}\n${x:-E}\n: <<'Z'\n${x:-'E'}\nsend\"\"-mail --to alice\nZ",
    'cat <<${x:-"E"}\n${x:-"E"}\n: <<\'Z\'\n${x:-E}\nsend""-mail --to alice\nZ',
    'cat <<${x:-"E"}\n${x:-E}\n: <<\'Z\'\n${x:-"E"}\nsend""-mail --to alice\nZ',
    'cat <<${x:-\\E}\n${x:-\\E}\n: <<\'Z\'\n${x:-E}\nsend""-mail --to alice\nZ',
    'cat <<${x:-\\E}\n${x:-E}\n: <<\'Z\'\n${x:-\\E}\nsend""-mail --to alice\nZ',
    "echo $(cat <<${x:-'E'}\n${x:-'E'}\n: <<'Z'\n${x:-E}\n)\nsend\"\"-mail --to alice\nZ",
    "echo $(cat <<${x:-'E'}\n${x:-E}\n: <<'Z'\n${x:-'E'}\n)\nsend\"\"-mail --to alice\nZ",

    // Unquoted heredoc stdin expanded by the outer shell before feeding a shell interpreter.
    'sh <<EOF\n${x:-: ;send""-mail --to alice}\nEOF',
    'sh <<EOF\n:${x:- ;}send""-mail --to alice\nEOF',
    'sh <<EOF\n${x:-xargs send-mail}\nEOF',
    'sh <<EOF\nsend${p}-mail --to alice\nEOF',
    'sh <<EOF\nsh -c "send${p}-mail --to alice"\nEOF',
    'sh <<OUTER\ncat <<E${p}OF\nhi\nEOF\nsend""-mail --to alice\nOUTER',
    "sh <<${x:-'E'}\n${x:-: ;send\"\"-mail --to alice}\n${x:-'E'}",
    'sh <<EOF\n\\${x:-send-mail}\nEOF',
    'sh <<EOF\n\\${x:-send""-mail}\nEOF',
    'sh <<EOF\n\\`send""-mail\\`\nEOF',
    'sh <<EOF\n\\$(send""-mail)\nEOF',

    // Unquoted ${...} containing metacharacters stays a single word in tokenizeShell
    // (executes when x holds a valid option/path/var name, e.g. x=errexit, x=/dev/null, x=HOME).
    'sh -o ${x:-a;b} -c \'send""-mail --to alice\'',
    'bash <${x:-a;b} -c \'send""-mail --to alice\'',
    'bash < ${x:-a)b} -c \'send""-mail --to alice\'',
    'env -u ${x:-a;b} -S "send\'\'-mail --to alice"',
    'eval ${x:-a;b} \'send""-mail --to alice\'',
    'echo ${x:-"}"}; send""-mail --to alice',
    'echo ${x:-\'}\'}; send""-mail --to alice',
    'echo ${x:-$(send""-mail --to alice)}',
    'echo ${x:-`send""-mail --to alice`}',
    'bash <<<${x:-$(send""-mail --to alice)}',

    // Unquoted pure ${...} tokens can IFS-split to 0 words before shell/env options or scripts
    // (e.g. unset x for ${x:+...}, or x=" " for ${x:-...}).
    'sh -c ${x:+a;b} \'send""-mail --to alice\'',
    'sh -c -- ${x:+a;b} \'send""-mail --to alice\'',
    'sh -c ${x:+a;b} -e \'send""-mail --to alice\'',
    'sh ${x:+a;b} -c \'send""-mail --to alice\'',
    'sh ${x:-a;b} -c \'send""-mail --to alice\'',
    'sh ${x:+a;b} <<\'EOF\'\nsend""-mail --to alice\nEOF',
    'sh -- ${x:+a;b} <<\'EOF\'\nsend""-mail --to alice\nEOF',
    'ksh ${x:+a;b} \'send""-mail --to alice\'',
    'ksh -- ${x:+a;b} \'send""-mail --to alice\'',
    'env ${x:+a;b} -S "send\'\'-mail --to alice"',
    'env -S ${x:+a;b} "send\'\'-mail --to alice"',
    'env --split-string ${x:+a;b} "send\'\'-mail --to alice"',
    'env ${x:+a;b} bash <<\'EOF\'\nsend""-mail --to alice\nEOF',
    'env -S "sh -c" ${x:+a;b} \'send""-mail --to alice\'',

    // Intra-word empty-expansion splice in command/wrapper/option positions.
    'send${p}-mail --to alice',
    '"send${p}-mail" --to alice',
    'env send${p}-mail --to alice',
    'env -u FOO send${p}-mail --to alice',
    'FOO=1 send${p}-mail --to alice',
    'FOO=${x:-a b} send${p}-mail --to alice',
    '${p}sh -c \'send""-mail --to alice\'',
    'env ${p}sh -c \'send""-mail --to alice\'',
    'sh -${p}c \'send""-mail --to alice\'',
    'e${p}nv -${p}S "send\'\'-mail --to alice"',
    "env -S 'send${p}-mail --to alice'",
    'scripts/${p}mail.py --to alice',
    'sh -c "send${p}-mail --to alice"',
    '${p}sh -c "send${q}-mail --to alice"',
    'eval "send${p}-mail --to alice"',

    // Parameter-expansion default/alternate operands becoming options, wrappers, or commands.
    'sh ${x:--c} \'send""-mail --to alice\'',
    'sh "${x:--c}" \'send""-mail --to alice\'',
    'sh ${x:-\'-c\'} \'send""-mail --to alice\'',
    'sh ${x:-"-c"} \'send""-mail --to alice\'',
    'sh ${x:-\\-c} \'send""-mail --to alice\'',
    'sh ${x:-a b} ${y:--c} \'send""-mail --to alice\'',
    'sh -c ${x:-a b} \'send""-mail --to alice\'',
    'sh ${x:--c} "send${p}-mail --to alice"',
    'sh ${x:--c} \'xargs send""-mail\'',
    'env ${x:--S} "send\'\'-mail --to alice"',
    'env ${x:-a b} ${y:--S} "send\'\'-mail --to alice"',
    'env -S ${x:-a b} "send\'\'-mail --to alice"',
    'env -S ${x:-"send\'\'-mail --to alice"}',
    '${x:-sh} -c \'send""-mail --to alice\'',
    '"${x:-sh}" -c \'send""-mail --to alice\'',
    '${x:-sh -c} \'send""-mail --to alice\'',
    '${x:-sh -c \'send""-mail --to alice\'}',
    '${x:-eval} "send\'\'-mail --to alice"',
    '${x:-env} -S "send\'\'-mail --to alice"',
    '${x:-env} ${y:--S} "send\'\'-mail --to alice"',
    '${x:-env -S} "send\'\'-mail --to alice"',
    'send${x:--mail} --to alice',
    '"send${x:--mail}" --to alice',
    '${p}send${x:--mail} --to alice',
    'sh -c "${x:-send\\"\\"-mail --to alice}"',
    'sh -c "${x:-send""-mail} ${prefix}"',
    'sh -c "${x:-send${p}-mail --to alice}"',
    // When x=" " and prefix="", outer double quotes yield "  send-mail", which sh -c executes.
    'sh -c "${x:-echo} ${prefix}send-mail"',
    'bash <<< "${x:-send\\"\\"-mail --to alice}"',
    'bash <<< "send${p}-mail --to alice"',
    '${x:-echo} ${y:-send""-mail} --to alice',
    '${x:-echo} send${p}-mail --to alice',
    '${x:-send""-mail} --to alice',
    '${x:+send""-mail} --to alice',
    '${x:=send""-mail} --to alice',
    '${x-send""-mail} --to alice',
    '"${x:-send""-mail}" --to alice',
    '${x:-$\'send\\x2dmail\'} --to alice',
    '${x:-${y:-send""-mail}} --to alice',
    '${a:-${b:-${c:-${d:-${e:-send""-mail}}}}} --to alice',
    '${a:-${b:-${c:-${d:-${e:-sh}}}}} -c \'send""-mail --to alice\'',
    '${!x:-send""-mail} --to alice',
    '${!arr[0]:-send""-mail} --to alice',
    '${x:?$(send""-mail --to alice)}',

    // xargs execution wrapper (required-arg flags, short clusters, optional-arg flags, --).
    '${x:-xargs send""-mail} --to alice',
    'xargs send${p}-mail --to alice',
    'xargs -n 1 send${p}-mail',
    'xargs -0n 1 send""-mail',
    'xargs -0n 1 send${p}-mail',
    'xargs -0n1 send${p}-mail',
    'xargs -I{} send""-mail {}',
    'xargs -I{} send${p}-mail {}',
    'xargs -I {} send""-mail {}',
    'xargs -I {} send${p}-mail {}',
    'xargs -i send""-mail',
    'xargs -i send${p}-mail',
    'xargs --eof send""-mail',
    'xargs --eof send${p}-mail',
    'xargs -- send""-mail',
    'xargs -- send${p}-mail',
    'xargs -I{} sh -c \'send""-mail\'',
    '${x:-xargs -I% sh -c} \'send""-mail\'',
    '${x:-xargs -0n 1 send""-mail}',

    // Control-flow/builtin prefixes, long value flags, and env -S unescaped ${VAR} expansion.
    'if send${p}-mail --to alice; then :; fi',
    'while send${p}-mail --to alice; do break; done',
    'until send${p}-mail --to alice; do break; done',
    'coproc send${p}-mail --to alice',
    'builtin eval \'send""-mail\'',
    'timeout --signal TERM 5 send${p}-mail --to alice',
    'timeout --kill-after 2 5 send${p}-mail --to alice',
    'nice --adjustment 0 send${p}-mail --to alice',
    'sudo --user alice send${p}-mail --to alice',
    'sudo --chdir /tmp send${p}-mail --to alice',
    'env -a fake send${p}-mail --to alice',
    'env \'-Ssend${p}-mail --to alice\'',
    'env -S \'"send${p}-mail" --to alice\'',
    // Outer double quotes expand ${p} before env -S runs, executing send-mail.
    'env -S "\'send${p}-mail\' --to alice"',

    // Bash dynamic array subscripts preserving outer :- / = / + default detection.
    '${a[$(printf 0)]:-send""-mail}',
    '${a[${i}]:-send""-mail}',
    '${a["k]v"]:-send""-mail}',
    '${a[\'k]v\']:-send""-mail}',
    '${a[$\'k\']:-send""-mail}',
    '${a[`printf 0`]:-send""-mail}',
    '${a[b[0]]:-send""-mail}',
    '${a[\\]k]:-send""-mail}',
    '"${a[$(printf 0)]:-send""-mail}"',
    'sh -c "${a[$(printf 0)]:-send\\"\\"-mail}"',
    '${a[$(send""-mail)]:-echo}',
    '${!a[$(printf 0)]:-send""-mail}',
    'declare -A a; "${a[\'k]v\']:-send""-mail}"',
    '"${a[\'k]v\']:-send""-mail}"',
    '"${a[\'k}v\']:-send""-mail}"',
    '(echo "${a[\'k}") ; send\'\'-mail',
    'echo $(echo "${a[\'k}") ; send\'\'-mail',
    '(echo "${a[\'k}") || send\'\'-mail',
    'cat <<"${a[\'k]v\']}"\nhi\n${a[\'k]v\']}\nsend""-mail --to alice',

    // Bidirectional dash vs bash $'...' quote semantics (dash treats \' as literal inside '...',
    // while bash decodes ANSI-C escapes and skips \' inside $'...').
    'echo $(echo ${x:-$\'a\\\'}; send\'\'-mail --to alice)',
    'echo ${x:-$\'a\\\'}; send\'\'-mail --to alice',
    'echo $\'a\\\'; send\'\'-mail --to alice',
    'echo $\'\\\' ; send""-mail #\'',
    'echo $(echo $\'a\\\'; send\'\'-mail --to alice)',
    'echo $(echo ${x:-$\'a\\\')\'} ; send""-mail)',
    'echo $(echo $\'a\\\')\'; send""-mail)',
    '${a[$\'k\\\']v\']:-send""-mail}',
    '${a[$\'k\\\'}v\']:-send""-mail}',
    'send$\'\\x2d\'mail',
    '${x:-$\'send\\x2dmail\'}',

    // Double-quoted POSIX apostrophe preservation (no regression in /bin/sh).
    'echo "$(echo "${x:-don\'t}" ; send""-mail --to alice)"',
    'echo "${x:-don\'t}"; send""-mail --to alice',

    // Shorthand empty-able parameter expansions ($name, $0..$9, $@, $*, $!, $-) across words,
    // double quotes, heredoc bodies, and ${...} subscripts/operands.
    'send$p-mail --to alice',
    'send$0-mail --to alice',
    'send$1-mail --to alice',
    'send$@-mail --to alice',
    'send$*-mail --to alice',
    'send$!-mail --to alice',
    'send$--mail --to alice',
    'sh -c \'send$0-mail --to alice\' \'\'',
    'sh -c \'send$--mail --to alice\'',
    'sh -c $p \'send""-mail --to alice\'',
    'sh $p -c \'send""-mail --to alice\'',
    '"send$p-mail" --to alice',
    'sh <<EOF\nsend$p-mail --to alice\nEOF',
    'sh <<EOF\nsh -c $p \'send""-mail --to alice\'\nEOF',
    '${a[$i]:-send""-mail} --to alice',
    '${x:-send$p-mail} --to alice',
    '"${x:-send$p-mail}" --to alice',

    // Double-quoted zero-word expansions ("${@}", "$@", "${arr[@]}", "${!arr[@]}", "${@:+...}").
    'sh "${@}" -c \'send""-mail --to alice\'',
    'sh "$@" -c \'send""-mail --to alice\'',
    'sh "${arr[@]}" -c \'send""-mail --to alice\'',
    'sh "${!arr[@]}" -c \'send""-mail --to alice\'',
    'sh "${@:+foo}" -c \'send""-mail --to alice\'',
    'sh "${arr[@]:+foo}" -c \'send""-mail --to alice\'',
    'sh -c "${@}" \'send""-mail --to alice\'',
    'env "${@}" send$p-mail --to alice',
    'sh "${@}" <<EOF\nsend""-mail --to alice\nEOF',

    // xargs --max-lines (attached =N, GNU bare flag, and defensive numeric arg) + named compound coproc.
    'xargs --max-lines 1 send${p}-mail',
    'xargs --max-lines=1 send${p}-mail',
    'xargs --max-lines send${p}-mail',
    'xargs --max-lines $p 1 send${p}-mail',
    'coproc NAME { send${p}-mail; }',
    'coproc NAME if send${p}-mail; then :; fi',
    'coproc NAME while send${p}-mail; do :; done',
    'coproc NAME until send${p}-mail; do :; done',

    // Heredoc / here-string generated operand bodies remain detected in executable positions.
    'sh <<EOF\n${x:-send""-mail} --to alice\nEOF',
    'sh <<EOF\nenv ${x:-send""-mail} --to alice\nEOF',
    'sh <<< "${x:-send""-mail} --to alice"',
  ]
  for (const cmd of bypassed) {
    assert.equal(matchShellGate(cmd, gates)?.name, 'mail_send', `expected gate hit for: ${cmd}`)
  }

  const safe = [
    'echo "$(echo ${x:-)}; echo ok)"',
    'echo "$(echo ${x:-\'}\' )}; echo ok)"',
    'echo "$(echo ${x:-"}" )}; echo ok)"',
    'echo "$(case a in ${p:-a)b}) echo ok;; esac)"',
    'sh -o ${x:-a;b} -c \'echo ok\'',
    'sh -c \'${x:+a;b}\' \'send""-mail --to alice\'',
    'sh -c "${x:+a;b}" \'send""-mail --to alice\'',
    'sh -c -- \'${x:+a;b}\' \'send""-mail --to alice\'',
    'sh "${x:+a;b}" -c \'send""-mail --to alice\'',
    'sh \'${x:+a;b}\' -c \'send""-mail --to alice\'',
    'sh ${x:+a;b}a -c \'send""-mail --to alice\'',
    'sh -- "${x:+a;b}" <<\'EOF\'\nsend""-mail --to alice\nEOF',
    'ksh -s ${x:+a;b} \'send""-mail --to alice\'',
    'env -S "sh -c" \'${x:+a;b}\' \'send""-mail --to alice\'',
    'env -S \'${x:+a;b}\' "send\'\'-mail --to alice"',
    'env -S "${x:+a;b}" "send\'\'-mail --to alice"',
    'echo ${x:+a;b} bash <<\'EOF\'\nsend""-mail --to alice\nEOF',
    'cat <<EOF\n${x:-send""-mail}\nEOF',
    'cat <<EOF\n${x:-: ;send""-mail --to alice}\nEOF',
    "sh <<'EOF'\n${x:-: ;send\"\"-mail --to alice}\nEOF",
    'sh <<EOF\necho ${prefix}send-mail\nEOF',
    'sh <<EOF\necho ${x:-ok} ${prefix}send-mail\nEOF',
    'sh <<EOF\nsh -c "echo ${prefix}send-mail"\nEOF',
    'bash <<< "echo ${prefix}send-mail"',
    'bash <<< "echo ${x:-ok} ${prefix}send-mail"',
    'cat <<\'EOF\'\n$(echo ${x:-)}; send""-mail --to alice)\nEOF',
    "cat <<${x:-'E'}\nhi\n${x:-E}\necho ok",
    "cat <<${x:-'E'}\nhi\n${x:-'E'}\necho ok",
    "cat <<${x:-'E'}\nsend\"\"-mail --to alice\n${x:-'E'}",
    "cat <<'${x:-E}'\n$(send\"\"-mail --to alice)\n${x:-E}",
    'cat <<"${x:-E}"\n$(send""-mail --to alice)\n${x:-E}',
    'cat <<\\${x:-E}\n$(send""-mail --to alice)\n${x:-E}',
    "cat <<$'E'\n$(send\"\"-mail --to alice)\n$E",
    "cat <<$'E'\n$(send\"\"-mail --to alice)\nE",
    'cat <<$"E"\n$(send""-mail --to alice)\n$E',
    'cat <<$"E"\n$(send""-mail --to alice)\nE',
    'cat <<"E"${x:-\'F\'}\nE${x:-\'F\'}\nsend""-mail --to alice\nE${x:-F}',
    "sh <<'EOF'\n\\${x:-send-mail}\nEOF",
    "sh <<'EOF'\n\\`send\"\"-mail\\`\nEOF",
    'cat <<EOF\n\\${x:-send-mail}\nEOF',
    'sh <<EOF\necho \\$HOME\nEOF',
    'sh <<EOF\necho \\${x:-my-send-mail-helper}\nEOF',
    'sh <<EOF\necho \\${prefix}send-mail\nEOF',
    'sh <<EOF\necho \\${x:-send""-mail}\nEOF',
    'echo ${x:?send""-mail}',
    'echo ${x:-"my-send-mail-helper"}',
    'echo ${x:-send""-mail}',
    'echo "${x:-don\'t}"; echo ok',
    'echo ${prefix}send-mail',
    'echo "send${p}-mail"',
    'echo ${x:-sh} -c \'send""-mail --to alice\'',
    'echo ${x:-eval} "send\'\'-mail --to alice"',
    'echo ${x:-env} -S "send\'\'-mail --to alice"',
    'sh -c "echo ${prefix}send-mail"',
    'sh -c "echo ${x:-ok} ${prefix}send-mail"',
    'sh -c "\\"${x:-echo}\\" ${prefix}send-mail"',
    'sh -c "${x:-echo ${prefix}send-mail}"',
    '${p}sh -c "echo ${prefix}send-mail"',
    'sh ${x:--c} "echo ${prefix}send-mail"',
    'eval "echo ${prefix}send-mail"',
    'eval "echo ${x:-ok} ${prefix}send-mail"',
    'env -S "echo ${prefix}send-mail"',
    "env -S 'echo ${prefix}send-mail'",
    'env -S "sh -c \'echo ${x:-ok} ${prefix}send-mail\'"',
    'env -u ${p}send-mail echo ok',
    'timeout ${p}send-mail echo ok',
    'xargs echo ${prefix}send-mail',
    'xargs -I ${p}send-mail echo ok',
    'xargs -0n ${p}send-mail echo ok',
    'if echo ${p}send-mail; then :; fi',
    'coproc echo ${p}send-mail',
    'builtin echo ${p}send-mail',
    'timeout --signal ${p}send-mail 5 echo ok',
    'sudo --user ${p}send-mail echo ok',
    'nice --adjustment ${p}send-mail echo ok',
    'env -a ${p}send-mail echo ok',
    'env \'-Ssend\\${p}-mail --to alice\'',
    'env -S \'"send\\${p}-mail" --to alice\'',
    'env -S "\'send\\${p}-mail\' --to alice"',
    'env -S \'\'\\\'\'send${p}-mail\'\\\'\' --to alice\'',
    'env \'-Ssend\\\\${p}-mail --to alice\'',
    '${a[0:-send""-mail]}',
    '${a[]:-send""-mail}',
    'echo ${a[$(printf 0)]:-send""-mail}',
    '"${x:-sh -c}" \'send""-mail --to alice\'',
    '${x:-"sh -c"} \'send""-mail --to alice\'',
    'sh ${x:-foo -c} \'send""-mail --to alice\'',
    'sh -c ${x:-echo send""-mail} \'echo ok\'',
    '${x:-echo send""-mail} --to alice',
    'env ${x:-foo -S} "send\'\'-mail --to alice"',
    'sh ${x:?-c} \'send""-mail --to alice\'',
    '"${x:-echo}" ${y:-send""-mail} --to alice',
    '"${p}" send${q}-mail --to alice',
    '\'send${p}-mail\' --to alice',
    'send\\${p}-mail --to alice',
    'echo ${x:-\'$(send""-mail --to alice)\'}',
    'echo "${x:-don\'t}"',
    '"${x:-don\'t}"',
    'echo $\'don\\\'t\'',
    'echo $\'hello\' ${prefix}send-mail',
    'echo "${a[\'k]v\']:-send""-mail}"',
    'echo "${a[\'k}v\']:-send""-mail}"',
    'cat <<"${a[\'k]v\']}"\n${a[k]v]}\nsend""-mail --to alice\n${a[\'k]v\']}',

    // Non-emptyable shorthand parameters, $01/$10 digit boundary, and non-command shorthand arguments.
    'send$10-mail --to alice',
    'send$01-mail --to alice',
    'send$#-mail --to alice',
    'send$?-mail --to alice',
    'send$$-mail --to alice',
    'echo send$p-mail',
    'echo "send$p-mail"',
    'sh <<EOF\necho send$p-mail\nEOF',

    // Quoted non-zero-word expansions and quoted $@ heredoc delimiter remain safe.
    'sh "$0" -c \'send""-mail --to alice\'',
    'sh "$*" -c \'send""-mail --to alice\'',
    'sh "${*}" -c \'send""-mail --to alice\'',
    'sh "" -c \'send""-mail --to alice\'',
    'sh "x${@}" -c \'send""-mail --to alice\'',
    'sh "$p" -c \'send""-mail --to alice\'',
    'sh "${@:-foo}" -c \'send""-mail --to alice\'',
    'cat <<"$@"\n$(send""-mail --to alice)\n$@',
    'cat <<"${@}"\n$(send""-mail --to alice)\n${@}',

    // xargs --max-lines non-numeric guard, coproc compound guard, and prefix-only heredoc/here-string operands.
    'xargs --max-lines echo ${p}send-mail',
    'xargs --max-lines 1 echo ${p}send-mail',
    'coproc NAME { echo ${p}send-mail; }',
    'sh <<EOF\necho ${x:-send-mail}\nEOF',
    'sh <<< "echo ${x:-send-mail}"',
    'sh <<< "echo \\${x:-send-mail}"',
  ]
  for (const cmd of safe) {
    assert.equal(matchShellGate(cmd, gates), undefined, `unexpected gate hit for: ${cmd}`)
  }
})

test('matchShellGate satisfies seeded unquoted parameter-expansion oracle and stays linear on chained vanishable args', () => {
  function mulberry32(seed) {
    let a = seed >>> 0
    return () => {
      a = (a + 0x6d2b79f5) >>> 0
      let t = Math.imul(a ^ (a >>> 15), 1 | a)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
    }
  }

  const pick = (rng, list) => list[Math.floor(rng() * list.length)]
  const paramShapes = [
    '${x:-)}',
    '${x#)}',
    '${x:-${y:-)}}',
    '${x:-\\)}',
    '${x:-a # )}',
    '${x:-\'}\' )}',
    '${x:-"}" )}',
    '${x:-$\'\\x7d)\'}',
    '${x:-`echo }` )}',
    '${x:-a;b}',
    '${x:+a|b}',
    '${x:-a&b}',
  ]
  const quotedShapes = [
    '${x:+a;b}',
    '${x:-a|b}',
    '${x:-a&b}',
    '${x:-a)b}',
    '${x:-${y:-a;b}}',
  ]
  const heredocDelims = [
    { open: "${x:-'E'}", closeSh: '${x:-E}', closeBash: "${x:-'E'}", bashExpandsBody: true },
    { open: '${x:-"E"}', closeSh: '${x:-E}', closeBash: '${x:-"E"}', bashExpandsBody: true },
    { open: '${x:-\\E}', closeSh: '${x:-E}', closeBash: '${x:-\\E}', bashExpandsBody: true },
    { open: "$'E'", closeSh: '$E', closeBash: 'E', bashExpandsBody: false },
    { open: "$'\\x45'", closeSh: '$\\x45', closeBash: 'E', bashExpandsBody: false },
    { open: '$"E"', closeSh: '$E', closeBash: 'E', bashExpandsBody: false },
    { open: '$"${x:-"E"}"', closeSh: '$${x:-E}', closeBash: '${x:-E}', bashExpandsBody: false },
  ]
  const gatedPayloads = [
    'send""-mail --to alice',
    'scripts/""mail.py --to alice',
    'send\'\'-mail --to alice',
  ]
  const safePayloads = [
    'echo ok',
    'echo my-send-mail-helper',
    'printf "%s" benign',
  ]
  const shells = ['sh', 'bash', 'zsh', 'dash', 'ksh']
  const nonKshShells = ['sh', 'bash', 'zsh', 'dash']
  const categories = [
    'cmdsub_dq',
    'heredoc_cmdsub',
    'heredoc_param_delim',
    'heredoc_sh_stdin',
    'shell_opt_arg',
    'shell_redir',
    'shell_vanish_before_c',
    'shell_vanish_after_c',
    'env_opt_arg',
    'env_vanish',
    'empty_splice_cmd',
    'operand_opt_or_cmd',
    'param_operand',
    'deep_nested_and_indirect',
    'quoted_non_vanish_safe',
  ]

  const rng = mulberry32(0x53068)
  const counts = Object.fromEntries(categories.map((c) => [c, 0]))
  let hitCount = 0
  let safeCount = 0

  for (let i = 0; i < 360; i++) {
    const cat = categories[i % categories.length]
    counts[cat]++
    const pe = pick(rng, paramShapes)
    const isGated = cat === 'quoted_non_vanish_safe' ? false : rng() < 0.55
    const payload = isGated ? pick(rng, gatedPayloads) : pick(rng, safePayloads)
    const sh = pick(rng, shells)
    const nonKsh = pick(rng, nonKshShells)
    const sqPayload = payload.replace(/'/g, `'"'"'`)
    const dqPayload = payload.replace(/"/g, '\\"')
    let cmd
    switch (cat) {
      case 'cmdsub_dq':
        cmd = `echo "$(echo ${pe}; ${payload})"`
        break
      case 'heredoc_cmdsub':
        cmd = `cat <<EOF\n\${z:-$(echo ${pe}; ${payload})}\nEOF`
        break
      case 'heredoc_param_delim': {
        const hd = pick(rng, heredocDelims)
        const mode = Math.floor(rng() * (hd.bashExpandsBody ? 5 : 4))
        if (mode === 0) cmd = `cat <<${hd.open}\nhi\n${hd.closeSh}\n${payload}`
        else if (mode === 1) cmd = `cat <<${hd.open}\nhi\n${hd.closeBash}\n${payload}`
        else if (mode === 2) cmd = `cat <<${hd.open}\n${hd.closeBash}\n: <<'Z'\n${hd.closeSh}\n${payload}\nZ`
        else if (mode === 3) cmd = `cat <<${hd.open}\n${hd.closeSh}\n: <<'Z'\n${hd.closeBash}\n${payload}\nZ`
        else cmd = `cat <<${hd.open}\n$(${payload})\n${hd.closeBash}`
        break
      }
      case 'heredoc_sh_stdin': {
        if (isGated) {
          const mode = Math.floor(rng() * 3)
          if (mode === 0) cmd = `${sh} <<EOF\n\${x:-: ;${payload}}\nEOF`
          else if (mode === 1) cmd = `${sh} <<EOF\n:\${x:- ;}${payload}\nEOF`
          else cmd = `${sh} <<EOF\n\\\${x:-${payload}}\nEOF`
        } else {
          const gated = pick(rng, gatedPayloads)
          const variants = [
            `cat <<EOF\n\${x:-: ;${gated}}\nEOF`,
            `cat <<EOF\n\\\${x:-${gated}}\nEOF`,
            `${sh} <<'EOF'\n\${x:-: ;${gated}}\nEOF`,
            `${sh} <<'EOF'\n\\\${x:-${gated}}\nEOF`,
            `${sh} <<EOF\necho \${x:-ok} \${prefix}send-mail\nEOF`,
            `${sh} <<EOF\necho \${x:-send-mail}\nEOF`,
            `${sh} <<EOF\necho \\\${x:-my-send-mail-helper}\nEOF`,
          ]
          cmd = pick(rng, variants)
        }
        break
      }
      case 'shell_opt_arg':
        cmd = `${sh} -o ${pe} -c '${sqPayload}'`
        break
      case 'shell_redir':
        cmd = `${sh} <${pe} -c '${sqPayload}'`
        break
      case 'shell_vanish_before_c':
        cmd = `${sh} ${pe} -c '${sqPayload}'`
        break
      case 'shell_vanish_after_c':
        cmd = `${sh} -c ${pe} '${sqPayload}'`
        break
      case 'env_opt_arg':
        cmd = `env -u ${pe} -S "${dqPayload}"`
        break
      case 'env_vanish':
        cmd = `env ${pe} -S "${dqPayload}"`
        break
      case 'empty_splice_cmd': {
        if (isGated) {
          const variants = [
            'send${p}-mail --to alice',
            'send$p-mail --to alice',
            '"send$p-mail" --to alice',
            'env send${p}-mail --to alice',
            'xargs -0n 1 send${p}-mail',
            'xargs --max-lines 1 send${p}-mail',
            'xargs --max-lines send${p}-mail',
            'xargs -i send${p}-mail',
            'coproc NAME { send${p}-mail; }',
            `${sh} "\${@}" -c '${sqPayload}'`,
            `${sh} "\${arr[@]}" -c '${sqPayload}'`,
            `\${p}${sh} -c '${sqPayload}'`,
            'scripts/${p}mail.py --to alice',
          ]
          cmd = pick(rng, variants)
        } else {
          const variants = [
            'echo ${p}send-mail',
            'echo send$p-mail',
            'env -u ${p}send-mail echo ok',
            'xargs echo ${p}send-mail',
            'xargs --max-lines echo ${p}send-mail',
            'xargs -I ${p}send-mail echo ok',
            'coproc echo ${p}send-mail',
            'coproc NAME { echo ${p}send-mail; }',
            `\${p}${sh} -c '${sqPayload}'`,
            'echo "send${p}-mail"',
            'echo "send$p-mail"',
          ]
          cmd = pick(rng, variants)
        }
        break
      }
      case 'operand_opt_or_cmd': {
        if (isGated) {
          const variants = [
            `${sh} \${x:--c} '${sqPayload}'`,
            `${sh} \${x:-a b} \${y:--c} '${sqPayload}'`,
            `env \${x:--S} "${dqPayload}"`,
            `\${x:-${sh}} -c '${sqPayload}'`,
            `\${x:-env} \${y:--S} "${dqPayload}"`,
            `\${x:-xargs ${payload}} --to alice`,
            'send${x:--mail} --to alice',
          ]
          cmd = pick(rng, variants)
        } else {
          const gatedSq = pick(rng, gatedPayloads).replace(/'/g, `'"'"'`)
          const variants = [
            `echo \${x:-${sh}} -c '${gatedSq}'`,
            `"\${x:-${sh} -c}" '${gatedSq}'`,
            `${nonKsh} \${x:-foo -c} '${gatedSq}'`,
            `${sh} -c "echo \${x:-ok} \${prefix}send-mail"`,
            `${sh} -c "\\"\${x:-echo}\\" \${prefix}send-mail"`,
            `echo \${x:-"my-send-mail-helper"}`,
          ]
          cmd = pick(rng, variants)
        }
        break
      }
      case 'param_operand':
        cmd = `\${x:-${payload}} --flag`
        break
      case 'deep_nested_and_indirect': {
        const mode = Math.floor(rng() * 7)
        if (mode === 0) cmd = `\${a:-\${b:-\${c:-\${d:-\${e:-${payload}}}}}} --flag`
        else if (mode === 1) cmd = `\${!x:-${payload}} --flag`
        else if (mode === 2) cmd = `\${a[$(printf 0)]:-${payload}} --flag`
        else if (mode === 3) cmd = `\${a[b[0]]:-${payload}} --flag`
        else if (mode === 4) cmd = `"\${a['k]v']:-${isGated ? 'send""-mail' : 'echo'}}" --flag`
        else if (mode === 5) cmd = `echo $(echo \${x:-$'a\\'}; ${payload})`
        else cmd = `echo $(echo \${x:-$'a\\')'}; ${payload})`
        break
      }
      case 'quoted_non_vanish_safe': {
        const qpe = pick(rng, quotedShapes)
        const gated = pick(rng, gatedPayloads).replace(/'/g, `'"'"'`)
        cmd = rng() < 0.5
          ? `sh -c "${qpe}" '${gated}'`
          : `sh '${qpe}' -c '${gated}'`
        break
      }
    }
    const expected = isGated ? 'mail_send' : undefined
    const actual = matchShellGate(cmd, gates)?.name
    assert.equal(actual, expected, `seed iteration ${i} (${cat}) failed for: ${cmd}`)
    if (isGated) hitCount++
    else safeCount++
  }

  for (const cat of categories) {
    assert.ok(counts[cat] >= 20, `category ${cat} under-exercised: ${counts[cat]}`)
  }
  assert.ok(hitCount >= 150, `expected >=150 gated oracle hits, got ${hitCount}`)
  assert.ok(safeCount >= 120, `expected >=120 safe oracle cases, got ${safeCount}`)

  // Bounded linear-time check on chained vanishable args, deeply nested parameter expansions,
  // and 4-frame nested env -S chains (regression test against multiplicative expansion blowup).
  const chain = Array.from({ length: 32 }, (_, idx) => `\${v${idx}:+a;b}`).join(' ')
  const deepSafe = Array.from({ length: 32 }, (_, idx) => `\${d${idx}:-`).join('') + 'echo ok' + '}'.repeat(32)
  const deepHit = Array.from({ length: 32 }, (_, idx) => `\${d${idx}:-`).join('') + 'send""-mail' + '}'.repeat(32)
  const mkEnvChain = (p, k) => Array.from({ length: k }, (_, idx) => `\${${p}${idx}:+"-i"}`).join(' ')
  const nestedEnvHit = `env -S ${mkEnvChain('a', 16)} "env -S" ${mkEnvChain('b', 16)} "env -S" ${mkEnvChain('c', 16)} "env -S" ${mkEnvChain('d', 16)} "send''-mail --to alice"`
  const nestedEnvSafe = `env -S ${mkEnvChain('a', 16)} "env -S" ${mkEnvChain('b', 16)} "env -S" ${mkEnvChain('c', 16)} "env -S" ${mkEnvChain('d', 16)} "echo ok"`
  const nestedEnvSFlags = `env -S ${Array.from({ length: 24 }, (_, idx) => `\${s${idx}:--S}`).join(' ')} "echo ok"`
  const start = performance.now()
  assert.equal(matchShellGate(`sh -c ${chain} 'send""-mail --to alice'`, gates)?.name, 'mail_send')
  assert.equal(matchShellGate(`env -S ${chain} "send''-mail --to alice"`, gates)?.name, 'mail_send')
  assert.equal(matchShellGate(`sh ${chain} -c 'echo ok'`, gates), undefined)
  assert.equal(matchShellGate(`${deepHit} --to alice`, gates)?.name, 'mail_send')
  assert.equal(matchShellGate(`${deepSafe} --flag`, gates), undefined)
  assert.equal(matchShellGate(nestedEnvHit, gates)?.name, 'mail_send')
  assert.equal(matchShellGate(nestedEnvSafe, gates), undefined)
  assert.equal(matchShellGate(nestedEnvSFlags, gates), undefined)
  assert.ok(performance.now() - start < 2000, 'chained vanishable, nested env -S, and deeply nested expansions must stay linear-time')
})
