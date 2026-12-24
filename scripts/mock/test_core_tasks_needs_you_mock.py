"""The MOCK_CORE_TASKS_NEEDS_YOU=1 smoke fixture behind web/e2e/ui/core-tasks-needs-you.spec.ts.

It must keep one task id consistent across the strict /tasks collection (+ owner_rows marker), its rich detail, the
leader direction tree (which is what the sidebar badge reads) and the legacy /todos ledger. A drift between those is
exactly the #38519 blind spot the Web E2E gate exists to catch.
"""
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.request import Request, urlopen

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_process  # noqa: E402

SMOKE = "core_smoke_needs_you"
LEADER_PREFIX = "lead0000-0000-4000-8000"


def start(env):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    log = tempfile.TemporaryFile()
    # Only the switches a test names may reach its hub; an inherited MOCK_* would turn the opt-out hub on.
    inherited = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
    process = subprocess.Popen(
        ["python3", "-I", str(Path(__file__).with_name("mock_hub.py"))],
        env=dict(inherited, PORT=str(port), **env), stdout=log, stderr=log)
    base = f"http://127.0.0.1:{port}"
    for _ in range(100):
        if process.poll() is not None:
            raise RuntimeError("mock hub did not start")
        try:
            with urlopen(base + "/api/v1/health", timeout=1):
                return base, process, log
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("mock hub start timed out")


def stop(process, log):
    mock_process.stop(process)
    log.close()


def request(base, path, headers=None):
    req = Request(base + path, headers=headers or {"Authorization": "Bearer mock"})
    with urlopen(req, timeout=3) as response:
        return response.status, dict(response.headers), json.load(response)


class CoreTasksNeedsYouSmokeTests(unittest.TestCase):
    def setUp(self):
        self.base, self.process, self.log = start({
            "MOCK_CORE_TASKS": "1",
            "MOCK_CORE_TASKS_NEEDS_YOU": "1",
            "MOCK_LEADERS": "1",
            "MOCK_PERSONAL_TODOS": "off",
        })
        self.addCleanup(stop, self.process, self.log)

    def test_same_task_is_consistent_across_strict_contract_and_direction_tree(self):
        status, headers, listed = request(self.base, "/api/v1/tasks?filter=needs_you&include=owner_rows")
        self.assertEqual(status, 200)
        self.assertEqual(headers.get("X-Persona-Tasks-Owner-Rows"), "1")
        summary = next((t for t in listed["tasks"] if t["id"] == SMOKE), None)
        self.assertIsNotNone(summary)
        self.assertEqual(summary["phase"], "needs_you")
        self.assertTrue(summary["ask_pending"])
        self.assertTrue(summary["effective_direction_id"].startswith(LEADER_PREFIX))

        _, _, detail_body = request(self.base, f"/api/v1/tasks/{SMOKE}")
        task = detail_body["task"]
        self.assertEqual(task["origin"], summary["effective_direction_id"])
        self.assertEqual(task["supervision"]["supervisor"], summary["effective_direction_id"])
        self.assertEqual(task["supervision"]["state"], "needs_user")
        self.assertEqual(task["ask"]["outcome"], "decide")
        self.assertTrue(task["ask"]["asked_at"])

        _, _, tree_body = request(self.base, "/api/v1/assistant/directions/tree")
        direction = next((d for d in tree_body["directions"]
                          if any(t["id"] == SMOKE for t in d["tasks"])), None)
        self.assertIsNotNone(direction, "the smoke task must be in a leader direction tree")
        self.assertTrue(direction["id"].startswith(LEADER_PREFIX))
        smoke_task = next(t for t in direction["tasks"] if t["id"] == SMOKE)
        self.assertEqual(smoke_task["state"], "needs_you")
        self.assertEqual(direction["counts"]["needs_you"],
                         sum(1 for t in direction["tasks"] if t["state"] == "needs_you"))

        _, _, todos_body = request(self.base, "/api/v1/todos")
        ledger_row = next((t for t in todos_body["todos"] if t["id"] == SMOKE), None)
        self.assertIsNotNone(ledger_row, "the ledger twin keeps the tree count consistent")
        self.assertEqual(ledger_row["view"]["section"], "needs_you")
        # The reason must be a wire-valid TodoReason; "decision" is rejected by hubNeedsYouSection.
        self.assertEqual(ledger_row["view"]["reason"], "owner_decides")
        # Every OwnerAsk requires id/kind/home (schema/wire/todo-view.schema.json); a missing home lets strict
        # decoders reject the whole ledger row.
        asks = ledger_row["view"].get("asks")
        self.assertEqual(len(asks), 1)
        ask = asks[0]
        self.assertEqual(ask["id"], "ask_core_smoke")
        self.assertEqual(ask["kind"], "decision")
        self.assertEqual(ask["home"], "todo")
        self.assertIn(ask["risk"], ("safe", "open"))

    def test_without_the_switch_the_smoke_task_is_absent(self):
        # A second hub with the switch off must keep the established fixture surface unchanged.
        base2, process2, log2 = start({"MOCK_CORE_TASKS": "1", "MOCK_LEADERS": "1"})
        self.addCleanup(stop, process2, log2)
        _, _, listed = request(base2, "/api/v1/tasks?filter=needs_you")
        self.assertFalse(any(t["id"] == SMOKE for t in listed["tasks"]))
        _, _, tree = request(base2, "/api/v1/assistant/directions/tree")
        self.assertFalse(any(t["id"] == SMOKE for d in tree["directions"] for t in d["tasks"]))


if __name__ == "__main__":
    unittest.main()
