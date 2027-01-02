import os
from pathlib import Path
import plistlib
import re
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
from test_persona_script_identity import FORMER_NAME, FORMER_PREFIX, environment

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

SCRIPT = ROOT / 'scripts/deploy/node-launchd.sh'


class PersonaServiceEnvironmentTests(unittest.TestCase):
    def test_selected_profile_survives_service_manager_restart(self):
        for system in ('Linux', 'Darwin'):
            for custom in (False, True):
                with self.subTest(system=system, custom=custom), tempfile.TemporaryDirectory() as directory:
                    home = Path(directory)
                    state = home / ('profile with $ & < > % chars' if custom else '.persona')
                    (state / 'bin').mkdir(parents=True)
                    binary = state / 'bin/personad'
                    binary.write_text('#!/bin/sh\nexit 0\n')
                    binary.chmod(0o755)
                    commands = home / 'commands'
                    commands.mkdir()
                    for name, body in {
                        'uname': '#!/bin/sh\nprintf "%s\\n" "' + system + '"\n',
                        'systemctl': '#!/bin/sh\nexit 0\n',
                        'launchctl': '#!/bin/sh\nexit 0\n',
                        'loginctl': '#!/bin/sh\nprintf "Linger=yes\\n"\n',
                    }.items():
                        path = commands / name
                        path.write_text(body)
                        path.chmod(0o755)
                    env = environment(home, PATH=str(commands) + ':' + os.environ['PATH'])
                    if custom:
                        env['PERSONA_HOME'] = str(state)
                        env[FORMER_PREFIX + 'HOME'] = str(home / 'ignored-former-profile')
                    result = subprocess.run([host_bash.bash(), str(SCRIPT), 'install'], env=env, capture_output=True, text=True, timeout=15)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    if system == 'Darwin':
                        with open(home / 'Library/LaunchAgents/com.persona.node.plist', 'rb') as file:
                            configuration = plistlib.load(file)
                        self.assertEqual(configuration['ProgramArguments'][0], str(binary))
                        self.assertEqual(configuration['EnvironmentVariables'], {'PERSONA_HOME': str(state)})
                        self.assertEqual(configuration['StandardErrorPath'], str(state / 'node-attach.log'))
                        # Not throttled like a background job (#5944).
                        self.assertEqual(configuration['ProcessType'], 'Interactive')
                        plist = home / 'Library/LaunchAgents/com.persona.node.plist'
                        setting = 'PERSONA_NODE_PREVENT_IDLE_SLEEP'
                        for mode, expected in [('1', '1'), (None, '1'), ('0', '0')]:
                            options = env if mode is None else {**env, setting: mode}
                            result = subprocess.run([host_bash.bash(), str(SCRIPT), 'install'], env=options, capture_output=True, text=True, timeout=15)
                            self.assertEqual(result.returncode, 0, result.stderr)
                            with plist.open('rb') as file:
                                self.assertEqual(plistlib.load(file)['EnvironmentVariables'][setting], expected)
                    else:
                        configuration = (home / '.config/systemd/user/persona-node.service').read_text()
                        self.assertIn('Environment="PERSONA_HOME=' + str(state).replace('%', '%%') + '"', configuration)
                        self.assertNotIn(FORMER_PREFIX + 'HOME=', configuration)
                        self.assertIn('ExecStart="' + str(binary).replace('$', '$$').replace('%', '%%') + '" node --attach', configuration)
                    self.assertFalse((home / 'ignored-former-profile').exists())
                    self.assertFalse((home / '.config/systemd/user' / (FORMER_NAME + 'd-node.service')).exists())
                    self.assertFalse((home / 'Library/LaunchAgents' / ('com.' + FORMER_NAME + '.node.plist')).exists())


    def test_restart_idle_works_with_older_systemd(self):
        """restart-idle signals the node's main process with an option every systemd reads: --kill-whom= is only
        systemd 252's new name; 241 and 245 (seen on two Linux dev machines) know only --kill-who=, which 252 and
        later still accept. With the new name the signal never went out and deploys left the resident node on its old
        binary."""
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            state = home / '.persona'
            (state / 'bin').mkdir(parents=True)
            commands = home / 'commands'
            commands.mkdir()
            calls = home / 'calls'
            for name, body in {
                'uname': '#!/bin/sh\necho Linux\n',
                # systemd 245: no --kill-whom=.
                'systemctl': '#!/bin/sh\necho "$*" >> "$HOME/calls"\n'
                             'for a in "$@"; do case $a in --kill-whom=*) echo "systemctl: unrecognized option \'$a\'" >&2; exit 1;; esac; done\n'
                             'exit 0\n',
            }.items():
                path = commands / name
                path.write_text(body)
                path.chmod(0o755)
            env = environment(home, PATH=str(commands) + ':' + os.environ['PATH'])
            result = subprocess.run([host_bash.bash(), str(SCRIPT), 'restart-idle'], env=env, capture_output=True, text=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('restarts once no conversation is busy', result.stdout)
            self.assertIn('--user kill -s HUP --kill-who=main persona-node.service', calls.read_text().splitlines())

    def test_node_launchd_shell_syntax(self):
        result = subprocess.run([host_bash.bash(), '-n', str(SCRIPT)], capture_output=True, text=True, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_heal_linux_node_scrub_delimiters(self):
        text = SCRIPT.read_text()
        match = re.search(r"_HEAL_CHANGED=\$\(.*?python3 - <<'PY'\n(.*?)\nPY\n\)", text, re.DOTALL)
        self.assertIsNotNone(match, 'heal_linux_node python heredoc not found')
        source = match.group(1)
        prefix = source.split('\nchanged = False\n', 1)[0]
        self.assertIn('def scrub(text):', prefix)
        with tempfile.TemporaryDirectory() as directory:
            env = {
                '_HEAL_DIR': directory,
                '_HEAL_CANONICAL': 'persona-node',
                '_HEAL_LEGACY_LIST': 'legacy-node',
                '_PERSONA_LEGACY_PREFIX': 'LEGACY_',
                '_PERSONA_LEGACY_DAEMON_BIN': 'legacyd',
                '_PERSONA_LEGACY_LINK_BIN': 'legacy-link',
            }
            old_env = {k: os.environ.get(k) for k in env}
            try:
                os.environ.update(env)
                namespace = {}
                exec(compile(prefix, str(SCRIPT), 'exec'), namespace)
            finally:
                for k, v in old_env.items():
                    if v is None:
                        os.environ.pop(k, None)
                    else:
                        os.environ[k] = v
            scrub = namespace['scrub']

            sample = '\n'.join([
                '[Service]',
                'Environment=PERSONA_HOME=/canon',
                'Environment=LEGACY_HOME=/dup',
                'Environment="PERSONA_HUB_EDGE=1"',
                'Environment="LEGACY_HUB_EDGE=2"',
                "Environment='PERSONA_HUB_SOCKET=/s'",
                "Environment='LEGACY_HUB_SOCKET=/old'",
                'Environment=XLEGACY_LOCAL_NODE=keep',
                'Environment=LEGACY_LOCAL_NODE=1',
                'Environment="LEGACY_SPLIT_PROGRAMS=1"',
                "Environment='LEGACY_NODE_PREVENT_IDLE_SLEEP=0'",
                'Environment=A=1\tLEGACY_HOME=/tabdup',
                'ExecStart="/opt/bin/legacyd" node --attach',
                "ExecStart='/opt/bin/legacyd' node --attach",
                'ExecStart=/opt/bin/legacyd --flag',
                'ExecStart=/opt/bin/legacyd',
                'ExecStart=/opt/bin/legacyd-other',
                'ExecStart=/opt/bin/legacy-link\t--run',
                '',
            ])
            got = scrub(sample)
            expected = '\n'.join([
                '[Service]',
                'Environment=PERSONA_HOME=/canon',
                'Environment="PERSONA_HUB_EDGE=1"',
                "Environment='PERSONA_HUB_SOCKET=/s'",
                'Environment=XLEGACY_LOCAL_NODE=keep',
                'Environment=PERSONA_LOCAL_NODE=1',
                'Environment="PERSONA_SPLIT_PROGRAMS=1"',
                "Environment='PERSONA_NODE_PREVENT_IDLE_SLEEP=0'",
                'Environment=A=1\tPERSONA_HOME=/tabdup',
                'ExecStart="/opt/bin/personad" node --attach',
                "ExecStart='/opt/bin/personad' node --attach",
                'ExecStart=/opt/bin/personad --flag',
                'ExecStart=/opt/bin/personad',
                'ExecStart=/opt/bin/legacyd-other',
                'ExecStart=/opt/bin/persona-link\t--run',
                '',
            ])
            self.assertEqual(got, expected)


if __name__ == '__main__':
    unittest.main()
