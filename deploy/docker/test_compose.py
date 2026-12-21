import os
import subprocess
import tempfile
from pathlib import Path
import re
import unittest


DOCKER = Path(__file__).resolve().parent
COMPOSE = DOCKER / "compose.yaml"
APPARMOR = DOCKER / "compose.apparmor.yaml"


def _strip_comment(line):
    in_single = False
    in_double = False
    for index, ch in enumerate(line):
        if ch == "'" and not in_double:
            in_single = not in_single
        elif ch == '"' and not in_single:
            in_double = not in_double
        elif ch == "#" and not in_single and not in_double:
            if index == 0 or line[index - 1].isspace():
                return line[:index]
    return line


def _parse_security_opts(text):
    """Extract effective security_opt entries per service from compose.yaml / compose.apparmor.yaml.

    Handles top-level extension anchors (`x-*: &anchor`) merged into a service via `<<: *anchor`.
    """
    anchors = {}
    services = {}
    section = None  # ("anchor", name) | ("service", name) | None
    in_services = False
    in_security_opt = False
    security_indent = 0
    service_merges = {}

    for raw in text.splitlines():
        line = _strip_comment(raw).rstrip()
        if not line.strip():
            continue
        indent = len(line) - len(line.lstrip(" "))
        stripped = line.lstrip(" ")

        if indent == 0:
            in_security_opt = False
            in_services = stripped == "services:"
            match = re.match(r"^(x-[A-Za-z0-9_-]+):\s*&([A-Za-z0-9_-]+)\s*$", stripped)
            if match:
                anchor_name = match.group(2)
                anchors.setdefault(anchor_name, [])
                section = ("anchor", anchor_name)
            else:
                section = None
            continue

        if in_services and indent == 2 and stripped.endswith(":"):
            service_name = stripped[:-1].strip()
            services.setdefault(service_name, [])
            service_merges.setdefault(service_name, [])
            section = ("service", service_name)
            in_security_opt = False
            continue

        if section is None:
            continue

        kind, name = section
        target_indent = 2 if kind == "anchor" else 4

        if in_security_opt:
            if indent > security_indent and stripped.startswith("- "):
                value = stripped[2:].strip().strip("'\"")
                if kind == "anchor":
                    anchors[name].append(value)
                else:
                    services[name].append(value)
                continue
            in_security_opt = False

        if indent == target_indent:
            if stripped == "security_opt:":
                in_security_opt = True
                security_indent = indent
                continue
            if kind == "service":
                merge = re.match(r"^<<:\s*\*([A-Za-z0-9_-]+)\s*$", stripped)
                if merge:
                    service_merges[name].append(merge.group(1))

    resolved = {}
    for service_name, direct_opts in services.items():
        merged = []
        for anchor_name in service_merges.get(service_name, ()):
            merged.extend(anchors.get(anchor_name, ()))
        merged.extend(direct_opts)
        resolved[service_name] = merged
    return resolved


class ComposeSecurityOptTests(unittest.TestCase):
    def test_manager_and_apparmor_services_have_extension_sandbox_security_opts(self):
        compose_opts = _parse_security_opts(COMPOSE.read_text(encoding="utf-8"))
        apparmor_opts = _parse_security_opts(APPARMOR.read_text(encoding="utf-8"))

        self.assertIn("manager", compose_opts)
        self.assertTrue((DOCKER / "extension-seccomp.json").is_file())

        expected_extension_services = {"hub-blue", "hub-green", "manager"}
        self.assertEqual(set(apparmor_opts), expected_extension_services)

        for service in sorted(expected_extension_services):
            with self.subTest(service=service):
                opts = compose_opts.get(service, [])
                self.assertIn("no-new-privileges:true", opts)
                self.assertIn("seccomp=./extension-seccomp.json", opts)

        # Edge fronts TCP traffic only and must not receive the wider extension seccomp profile.
        self.assertIn("no-new-privileges:true", compose_opts.get("edge", []))
        self.assertNotIn("seccomp=./extension-seccomp.json", compose_opts.get("edge", []))


class ManagerRollTests(unittest.TestCase):
    def test_grace_and_loopback_entry(self):
        text = COMPOSE.read_text(encoding="utf-8")
        manager = text.split("\n  manager:\n")[1].split("\n  postgres:")[0]
        edge = text.split("\n  edge:\n")[1].split("\n  hub-blue:")[0]
        self.assertIn("image: ${PERSONA_MANAGER_IMAGE:-${PERSONA_IMAGE-${JARVIS_IMAGE:-}}}", manager)
        self.assertIn("PERSONA_IMAGE: ${PERSONA_MANAGER_IMAGE:-${PERSONA_IMAGE-${JARVIS_IMAGE:-}}}", manager)
        self.assertIn("stop_grace_period: ${PERSONA_MANAGER_STOP_GRACE:-30s}", manager)
        self.assertIn("PERSONA_MANAGER_STOP_WAIT_SECONDS:", manager)
        self.assertIn("http://edge:18660", manager)
        self.assertIn(":18660", edge)
        for service in (edge, manager):
            self.assertIn("./data:/home/persona/.persona", service)

    def switch(self, *args, failure="", success=True):
        with tempfile.TemporaryDirectory() as tmp:
            docker = Path(tmp) / "docker"
            log = Path(tmp) / "log"
            docker.write_text("""#!/bin/sh
echo "$* image=$PERSONA_IMAGE" >> "$LOG"
case "$*" in
  *'switch --status') echo 'slot blue serving external_slots=true standby=green=standby' ;;
  *'extension drain'*'--resume') exit 0 ;;
  *'extension drain'*)
    case "$FAIL" in
      old) echo 'unknown extension command "drain"' >&2; exit 1 ;;
      timeout) echo '{"timed_out":true}'; exit 1 ;;
      auth) echo 'HTTP 403 forbidden' >&2; exit 1 ;;
      offline*) echo '503 assistant_offline' >&2; exit 1 ;;
      missing*) echo "The hub doesn't have this endpoint" >&2; exit 1 ;;
      legacy*) echo "The hub doesn’t have this endpoint" >&2; exit 1 ;;
      partial*) echo '{"all_safe":false,"timed_out":false,"detail":"HTTP 403"}'; exit 1 ;;
      outer*) echo 'deadline expired' >&2; exit 124 ;;
      other) echo 'unclassified transport error' >&2; exit 1 ;;
    esac ;;
  *'stop -t '*' manager') case "$FAIL" in *stop) exit 1 ;; esac ;;
  *'--force-recreate manager') if [ "$FAIL" = up ]; then exit 1; fi ;;
esac
""", encoding="utf-8")
            docker.chmod(0o755)
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ["PATH"], LOG=str(log), FAIL=failure)
            result = subprocess.run(["bash", str(DOCKER / "switch.sh"), *args], cwd=tmp,
                                    env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode == 0, success, result.stderr)
            return log.read_text() if log.exists() else "", result.stderr

    def test_switch_order(self):
        log, _ = self.switch("--with-manager", "example:next")
        calls = ["stop -t 15 hub-blue", "--to green --hub-only",
                 "exec -T edge personad extension drain --timeout 30s --manager assistant",
                 "stop -t 30 manager", "--force-recreate manager image=example:next"]
        offsets = [log.index(call) for call in calls]
        self.assertEqual(offsets, sorted(offsets))
        self.assertNotIn("--resume", log)
        hub, _ = self.switch()
        self.assertNotIn(" manager", hub)
        self.assertNotIn("extension drain", hub)

    def test_manager_only_and_skip(self):
        log, _ = self.switch("--manager-only", "--drain-timeout", "2", "--manager-stop-timeout", "45")
        self.assertIn("extension drain --timeout 2s", log)
        self.assertIn("stop -t 45 manager", log)
        self.assertNotIn("hub", log)
        log, _ = self.switch("--manager-only", "--drain-timeout", "0")
        self.assertNotIn("extension drain", log)
        self.assertIn("stop -t 30 manager", log)

    def test_old_image_and_deadline(self):
        for failure in ("old", "timeout"):
            log, err = self.switch("--manager-only", failure=failure)
            self.assertIn("warning", err)
            self.assertIn("--force-recreate manager", log)
            self.assertNotIn("--resume", log)

    def test_drain_diagnostics_never_block_recovery(self):
        for failure, diagnostic in (("offline", "503 assistant_offline"),
                                    ("partial", '{"all_safe":false,"timed_out":false'),
                                    ("outer", "deadline expired"), ("other", "transport error"),
                                    ("missing", "have this endpoint"), ("legacy", "have this endpoint")):
            with self.subTest(failure=failure):
                log, err = self.switch("--manager-only", failure=failure)
                self.assertIn(diagnostic, err)
                self.assertIn("warning", err)
                self.assertIn("stop -t 30 manager", log)
                self.assertIn("--force-recreate manager", log)
                self.assertNotIn("--resume", log)

    def test_unreachable_endpoint_disarms_resume(self):
        for failure in ("offline-stop", "missing-stop", "legacy-stop"):
            log, _ = self.switch("--manager-only", failure=failure, success=False)
            self.assertIn("stop -t 30 manager", log)
            self.assertNotIn("--resume", log)

    def test_local_authorization_failure(self):
        log, err = self.switch("--manager-only", failure="auth", success=False)
        self.assertIn("HTTP 403", err)
        self.assertNotIn("stop -t", log)
        self.assertNotIn("--resume", log)

    def test_resume_on_abort(self):
        for failure in ("stop", "up", "partial-stop", "outer-stop"):
            log, _ = self.switch("--manager-only", failure=failure, success=False)
            self.assertIn("--manager assistant --resume", log.splitlines()[-1])
            if failure != "up":
                self.assertNotIn("--force-recreate manager", log)

    def test_reject_invalid_flags(self):
        for args in (("--manager-only", "--with-manager"), ("--manager-stop-timeout", "0"),
                     ("--drain-timeout", "-1"), ("--drain-timeout", "bad"),
                     ("--standby-timeout", "0"), ("--standby-timeout", "-5"),
                     ("--standby-timeout", "15s"), ("--standby-timeout", "bad"),
                     ("--stop-timeout", "0"), ("--stop-timeout", "-1"),
                     ("--stop-timeout", "15s"), ("--stop-timeout", "bad")):
            log, _ = self.switch(*args, success=False)
            self.assertFalse(log)

    def test_double_dash_positional_image_and_extra_args(self):
        log, _ = self.switch("--manager-only", "--", "example:next")
        self.assertIn("--force-recreate manager image=example:next", log)
        for args in (("--manager-only", "--image", "example:next", "--", "extra"),
                     ("--manager-only", "--", "example:next", "extra")):
            log, _ = self.switch(*args, success=False)
            self.assertFalse(log)


class MaintenanceLockAndManagerDecoupleTests(unittest.TestCase):
    SWITCH = DOCKER / "switch.sh"

    def _write_mock_docker(self, tmp_dir, *, running_cid="cid-mgr", running_image_id="sha256:v1",
                           running_image_ref="example:v1", running_hash="hash-v1",
                           target_hash="hash-v1", target_image_ids=None, config_manager_image="",
                           fail="", trace_file=None):
        target_image_ids = target_image_ids or {"example:v1": "sha256:v1", "example:v2": "sha256:v2"}
        case_lines = []
        for ref, img_id in target_image_ids.items():
            case_lines.append(f'      "{ref}") echo "{img_id}" ;;')
        image_cases = "\n".join(case_lines)
        trace_cmd = f'echo "docker:$*" >> "{trace_file}"' if trace_file else ":"
        docker = Path(tmp_dir) / "docker"
        log = Path(tmp_dir) / "docker.log"
        docker.write_text(f"""#!/usr/bin/env bash
set -euo pipefail
echo "$* image=${{PERSONA_IMAGE:-}} mgr_image=${{PERSONA_MANAGER_IMAGE:-}}" >> "{log}"
{trace_cmd}
case "$*" in
  *'switch --status')
    echo 'slot blue serving external_slots=true standby=green=standby'
    ;;
  *'ps -q --status running manager')
    [ -n "{running_cid}" ] && echo "{running_cid}" || true
    ;;
  *'ps -q --status running hub-'*)
    echo "cid-hub"
    ;;
  *'config --hash manager')
    [ -n "{target_hash}" ] && echo "manager {target_hash}" || true
    ;;
  *'config --no-path-resolution')
    if [ -n "{config_manager_image}" ]; then
      printf 'services:\\n  manager:\\n    image: %s\\n' "{config_manager_image}"
    fi
    ;;
  'inspect --format {{{{.Image}}}} '*)
    [ -n "{running_image_id}" ] && echo "{running_image_id}" || true
    ;;
  'inspect --format {{{{.Config.Image}}}} '*)
    [ -n "{running_image_ref}" ] && echo "{running_image_ref}" || true
    ;;
  *'com.docker.compose.config-hash'*)
    [ -n "{running_hash}" ] && echo "{running_hash}" || true
    ;;
  'image inspect --format {{{{.Id}}}} '*)
    ref="${{@: -1}}"
    case "$ref" in
{image_cases}
      *) exit 1 ;;
    esac
    ;;
  *'extension drain'*'--resume')
    exit 0
    ;;
  *'extension drain'*)
    exit 0
    ;;
  *'stop -t '*' manager')
    if [ "{fail}" = "stop" ]; then exit 1; fi
    ;;
  *'--force-recreate manager')
    if [ "{fail}" = "up" ]; then exit 1; fi
    ;;
esac
""", encoding="utf-8")
        docker.chmod(0o755)
        return log

    def _run(self, tmp_dir, *args, extra_env=None, timeout=15):
        env = dict(os.environ, PATH=str(tmp_dir) + os.pathsep + os.environ["PATH"])
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["bash", str(self.SWITCH), *args],
            cwd=tmp_dir, env=env, capture_output=True, text=True, timeout=timeout,
        )

    def test_manager_if_changed_skips_when_image_and_config_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("--to green --hub-only", calls)
            self.assertNotIn("extension drain", calls)
            self.assertNotIn("stop -t 30 manager", calls)
            self.assertNotIn("--force-recreate manager", calls)
            self.assertIn("skipping manager restart", res.stdout)
            self.assertFalse(lock.exists())

    def test_manager_if_changed_skips_with_decoupled_manager_image(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_image_ref="example:v1",
                running_hash="hash-v1", target_hash="hash-v1",
                target_image_ids={"example:v1": "sha256:v1", "example:v2": "sha256:v2"},
            )
            res = self._run(
                tmp, "--lock-file", str(lock),
                "--manager-if-changed", "--manager-image", "example:v1", "example:v2",
            )
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("up -d --no-deps --force-recreate hub-green", calls)
            self.assertNotIn("extension drain", calls)
            self.assertNotIn("--force-recreate manager", calls)
            self.assertIn("skipping manager restart", res.stdout)

    def test_manager_if_changed_rolls_on_image_digest_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:old", running_image_ref="example:latest",
                running_hash="hash-same", target_hash="hash-same",
                target_image_ids={"example:latest": "sha256:new"},
            )
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:latest")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("manager image changed", res.stdout)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("stop -t 30 manager", calls)
            self.assertIn("--force-recreate manager image=example:latest", calls)

    def test_manager_if_changed_rolls_on_compose_config_hash_change(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(
                tmp, running_image_id="sha256:v1", running_hash="hash-v1", target_hash="hash-v2",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("compose configuration changed", res.stdout)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager", calls)

    def test_manager_if_changed_rolls_when_manager_not_running(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp, running_cid="")
            res = self._run(tmp, "--lock-file", str(lock), "--manager-if-changed", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("manager container is not running", res.stdout)
            self.assertIn("--force-recreate manager", calls)

    def test_explicit_with_manager_and_reload_manager_always_roll_when_unchanged(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            res = self._run(tmp, "--lock-file", str(lock), "--with-manager", "example:v1")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertIn("--to green --hub-only", calls)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager image=example:v1", calls)

            log.unlink()
            res = self._run(tmp, "--lock-file", str(lock), "--reload-manager", "--manager-image", "example:v2")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            calls = log.read_text()
            self.assertNotIn("hub-green", calls)
            self.assertIn("extension drain --timeout 30s --manager assistant", calls)
            self.assertIn("--force-recreate manager image=example:v2 mgr_image=example:v2", calls)

    def test_lock_contention_queues_and_serializes_concurrent_ops(self):
        import time

        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            trace = Path(tmp) / "trace.log"
            self._write_mock_docker(tmp, trace_file=trace)
            env = dict(os.environ, PATH=str(tmp) + os.pathsep + os.environ["PATH"])

            holder = subprocess.Popen(
                [
                    "bash", str(self.SWITCH), "--lock-file", str(lock),
                    "--lock-label", "ext-hot-reload", "--run-locked", "--",
                    "bash", "-c", f'echo holder:start >> "{trace}"; sleep 1; echo holder:end >> "{trace}"',
                ],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                deadline = time.monotonic() + 5
                while not (lock / "meta").is_file():
                    self.assertLess(time.monotonic(), deadline, "holder did not create lock metadata")
                    time.sleep(0.05)

                waiter = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "10", "--reload-manager")
                holder_out, holder_err = holder.communicate(timeout=10)
            finally:
                if holder.poll() is None:
                    holder.kill()
                    holder.wait()

            self.assertEqual(holder.returncode, 0, holder_err + holder_out)
            self.assertEqual(waiter.returncode, 0, waiter.stderr + waiter.stdout)
            self.assertIn("waiting for maintenance lock", waiter.stderr)
            self.assertIn("label=ext-hot-reload", waiter.stderr)
            self.assertIn("acquired maintenance lock", waiter.stderr)

            lines = trace.read_text().splitlines()
            idx_start = lines.index("holder:start")
            idx_end = lines.index("holder:end")
            idx_drain = next(i for i, line in enumerate(lines) if "extension drain" in line)
            self.assertLess(idx_start, idx_end)
            self.assertLess(idx_end, idx_drain)
            self.assertFalse(lock.exists())

    def test_lock_timeout_exits_nonzero_without_calling_docker(self):
        import time

        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            env = dict(os.environ, PATH=str(tmp) + os.pathsep + os.environ["PATH"])

            holder = subprocess.Popen(
                [
                    "bash", str(self.SWITCH), "--lock-file", str(lock),
                    "--lock-label", "active-cutover", "--run-locked", "--",
                    "sleep", "5",
                ],
                cwd=tmp, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            )
            try:
                deadline = time.monotonic() + 5
                while not (lock / "meta").is_file():
                    self.assertLess(time.monotonic(), deadline)
                    time.sleep(0.05)

                for wait_sec in ("0", "1"):
                    with self.subTest(lock_wait=wait_sec):
                        res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", wait_sec, "--reload-manager")
                        self.assertNotEqual(res.returncode, 0)
                        self.assertIn("timed out", res.stderr)
                        self.assertIn("label=active-cutover", res.stderr)
                        self.assertIn("op=run-locked", res.stderr)
                        self.assertFalse(log.exists())
                        self.assertTrue((lock / "meta").is_file())
            finally:
                holder.terminate()
                holder.communicate(timeout=5)

            self.assertFalse(lock.exists())

    def test_stale_lock_reclamation_and_safety_guards(self):
        import socket
        import time

        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            self._write_mock_docker(tmp)

            # Produce a guaranteed-dead PID on this host.
            dead = subprocess.Popen(["true"])
            dead.wait()
            dead_pid = dead.pid
            host = socket.gethostname()

            # 1. Dead PID on same host -> reclaimed safely even with --lock-wait 0.
            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_pid}\nhost={host}\nuser=ops\nop=hub-switch\nlabel=crashed-run\ntoken=old-tok\n",
                encoding="utf-8",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("reclaimed stale maintenance lock", res.stderr)
            self.assertFalse(lock.exists())

            # 2. Incomplete lock dir older than grace -> reclaimed safely.
            lock.mkdir()
            old_ts = time.time() - 30
            os.utime(lock, (old_ts, old_ts))
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("reclaimed incomplete stale maintenance lock", res.stderr)
            self.assertFalse(lock.exists())

            # 3. Brand-new incomplete lock dir -> never stolen.
            lock.mkdir()
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertTrue(lock.is_dir())
            lock.rmdir()

            # 4. Dead PID recorded for a different host -> never stolen.
            lock.mkdir()
            (lock / "meta").write_text(
                f"pid={dead_pid}\nhost=other-host.invalid\nuser=ops\nop=hub-switch\nlabel=remote\ntoken=tok\n",
                encoding="utf-8",
            )
            res = self._run(tmp, "--lock-file", str(lock), "--lock-wait", "0", "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertTrue((lock / "meta").is_file())

    def test_run_locked_nested_inheritance_exit_code_and_abort_resume(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)

            # Nested --reload-manager inherits the parent lock and leaves it intact for the parent.
            nested = (
                f'bash "{self.SWITCH}" --lock-file "$PERSONA_MAINTENANCE_LOCK_FILE" --reload-manager '
                f'&& test -f "$PERSONA_MAINTENANCE_LOCK_FILE/meta"'
            )
            res = self._run(tmp, "--lock-file", str(lock), "--run-locked", "--", "bash", "-c", nested)
            self.assertEqual(res.returncode, 0, res.stderr + res.stdout)
            self.assertIn("--force-recreate manager", log.read_text())
            self.assertFalse(lock.exists())

            # Preserves exact exit status from wrapped command and releases lock.
            res = self._run(tmp, "--lock-file", str(lock), "--run-locked", "--", "bash", "-c", "exit 42")
            self.assertEqual(res.returncode, 42)
            self.assertFalse(lock.exists())

            # Failure after drain triggers --resume AND releases the maintenance lock.
            log = self._write_mock_docker(tmp, fail="stop")
            res = self._run(tmp, "--lock-file", str(lock), "--reload-manager")
            self.assertNotEqual(res.returncode, 0)
            self.assertIn("--manager assistant --resume", log.read_text().splitlines()[-1])
            self.assertFalse(lock.exists())

    def test_reject_invalid_lock_and_manager_flags(self):
        with tempfile.TemporaryDirectory() as tmp:
            lock = Path(tmp) / "maint.lock"
            log = self._write_mock_docker(tmp)
            invalid_cases = (
                ("--with-manager", "--manager-if-changed"),
                ("--manager-only", "--manager-if-changed"),
                ("--reload-manager", "--with-manager"),
                ("--run-locked",),
                ("--run-locked", "--"),
                ("--run-locked", "--with-manager", "--", "true"),
                ("--run-locked", "--image", "example:next", "--", "true"),
                ("--manager-image", "example:mgr"),
                ("--lock-wait", "-1"),
                ("--lock-wait", "3601"),
                ("--lock-wait", "bad"),
                ("--lock-file",),
                ("--lock-label",),
                ("--manager-image",),
            )
            for args in invalid_cases:
                with self.subTest(args=args):
                    res = self._run(tmp, "--lock-file", str(lock), *args)
                    self.assertEqual(res.returncode, 2, res.stderr)
                    self.assertFalse(log.exists())
                    self.assertFalse(lock.exists())


if __name__ == "__main__":
    unittest.main()
