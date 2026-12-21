"""Synthetic process-tree tests for the CI process-group runner.

Every child is a short Python process; nothing here invokes Go or a real build tool.
"""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import _proc  # noqa: E402


GRANDCHILD_CODE = """\
import time
while True:
    time.sleep(0.05)
"""

DRIVER_CODE = """\
import json, os, subprocess, sys, time
marker = os.environ["PROC_TEST_MARKER"]
child = subprocess.Popen([sys.executable, "-c", os.environ["PROC_TEST_GRANDCHILD_CODE"]])
with open(marker, "w", encoding="utf-8") as handle:
    json.dump({"child": os.getpid(), "grandchild": child.pid, "pgid": os.getpgid(os.getpid())}, handle)
while True:
    time.sleep(0.05)
"""

SIGNAL_PARENT_CODE = """\
import os, sys
sys.path.insert(0, sys.argv[1])
import _proc
try:
    result = _proc.run([sys.executable, "-c", os.environ["PROC_TEST_DRIVER_CODE"]], grace=0.5)
    print("unexpected return", result.returncode, flush=True)
except KeyboardInterrupt:
    sys.exit(130)
"""


def wait_for_file(path, timeout=10.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if path.exists():
            return True
        time.sleep(0.02)
    return False


def pid_gone(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        return False
    return False


def wait_pid_gone(pid, timeout=10.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if pid_gone(pid):
            return True
        time.sleep(0.05)
    return False


class ProcRunTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="proc-test-")
        self.addCleanup(self.tmp.cleanup)
        self.marker = Path(self.tmp.name) / "tree.json"
        self.env = dict(os.environ, PROC_TEST_MARKER=str(self.marker),
                        PROC_TEST_GRANDCHILD_CODE=GRANDCHILD_CODE,
                        PROC_TEST_DRIVER_CODE=DRIVER_CODE)

    def tree_pids(self):
        data = json.loads(self.marker.read_text(encoding="utf-8"))
        return data["child"], data["grandchild"], data["pgid"]

    def tearDown(self):
        if self.marker.exists():
            try:
                _, _, pgid = self.tree_pids()
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
            except (OSError, ValueError):
                pass

    def test_normal_completion_preserves_stdout_stderr_and_returncode(self):
        code = "import sys; print('out'); print('err', file=sys.stderr); sys.exit(7)"
        result = _proc.run([sys.executable, "-c", code], capture_output=True, text=True)
        self.assertEqual(7, result.returncode)
        self.assertEqual("out\n", result.stdout)
        self.assertEqual("err\n", result.stderr)
        with self.assertRaises(subprocess.CalledProcessError):
            _proc.run([sys.executable, "-c", "sys.exit(2)"], check=True, capture_output=True)

    def test_timeout_kills_the_child_and_its_grandchild(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            _proc.run([sys.executable, "-c", DRIVER_CODE], env=self.env, timeout=1.0, grace=0.5,
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.assertTrue(wait_for_file(self.marker))
        child, grandchild, pgid = self.tree_pids()
        self.assertTrue(wait_pid_gone(child), "timed-out direct child survived")
        self.assertTrue(wait_pid_gone(grandchild), "timed-out grandchild survived as an orphan")
        self.assertFalse(_proc._group_exists(pgid))

    def _assert_signal_cleans_tree(self, signum):
        parent = subprocess.Popen(
            [sys.executable, "-c", SIGNAL_PARENT_CODE, str(Path(_proc.__file__).resolve().parent)],
            env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        try:
            self.assertTrue(wait_for_file(self.marker))
            child, grandchild, pgid = self.tree_pids()
            os.kill(parent.pid, signum)
            parent.wait(timeout=15)
            if signum == signal.SIGTERM:
                self.assertEqual(-signal.SIGTERM, parent.returncode)
            else:
                self.assertEqual(130, parent.returncode)
            self.assertTrue(wait_pid_gone(child), "signalled direct child survived")
            self.assertTrue(wait_pid_gone(grandchild), "signalled grandchild survived as an orphan")
            self.assertFalse(_proc._group_exists(pgid))
        finally:
            if parent.poll() is None:
                parent.kill()
                parent.wait(timeout=5)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_sigterm_cleans_the_whole_tree_and_preserves_signal_exit(self):
        self._assert_signal_cleans_tree(signal.SIGTERM)

    @unittest.skipUnless(_proc.POSIX_GROUP, "POSIX process groups required")
    def test_sigint_cleans_the_whole_tree_and_propagates_interrupt(self):
        self._assert_signal_cleans_tree(signal.SIGINT)

    def test_signal_handlers_are_restored_after_a_normal_call(self):
        before_term = signal.getsignal(signal.SIGTERM)
        before_int = signal.getsignal(signal.SIGINT)
        _proc.run([sys.executable, "-c", "pass"])
        self.assertIs(before_term, signal.getsignal(signal.SIGTERM))
        self.assertIs(before_int, signal.getsignal(signal.SIGINT))

    def test_non_main_thread_does_not_install_signal_handlers(self):
        result = []

        def work():
            result.append(_proc.run([sys.executable, "-c", "print('thread-ok')"], capture_output=True, text=True))

        thread = threading.Thread(target=work)
        thread.start()
        thread.join(timeout=15)
        self.assertFalse(thread.is_alive())
        self.assertEqual("thread-ok\n", result[0].stdout)

    def test_non_posix_mode_still_runs_and_reaps_the_direct_child(self):
        with mock.patch.object(_proc, "POSIX_GROUP", False):
            result = _proc.run([sys.executable, "-c", "print('portable')"], capture_output=True, text=True)
        self.assertEqual(0, result.returncode)
        self.assertEqual("portable\n", result.stdout)


if __name__ == "__main__":
    unittest.main()
