from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
import json
import threading
from datetime import datetime, timedelta
from pathlib import Path
import sqlite3
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
from collector import Collector, Lark, READS, ReadError, selected, summary
from runtime import Runtime, Worker


class Fixture:
    profile = "sample"
    owner = "first"
    note = "sample"
    text = "private phrase" * 400
    pages = False
    denied = False

    def __call__(self, op, **args):
        if op == "self":
            return dict(user=dict(open_id=self.owner))
        if op == "search":
            assert args["participant_ids"] == self.owner
            return dict(items=[dict(id="example")], has_more=self.pages, page_token="again")
        if op == "detail":
            return dict(meetings=[dict(meeting_id="example", topic="Demo", note_id=self.note,
                                      start_time=(datetime.now()-timedelta(hours=3)).isoformat(),
                                      end_time=(datetime.now()-timedelta(hours=2)).isoformat())])
        if op == "note":
            if self.denied:
                raise ReadError("note")
            return dict(note=dict(note_doc_token="notes", verbatim_doc_token="words"))
        assert op == "document" and args["doc_format"] == "markdown"
        body = "# Summary\nExample\n# Other\nHidden\n# Action items\n- Check"
        return dict(document=dict(content=self.text if args["doc"] == "words" else body))


class Tests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name) / "private"
        self.put = Mock()
        self.api = Fixture()
        self.c = self.open()

    def open(self, **cfg):
        collector = Collector(self.root, cfg, self.put)
        collector.read = self.api
        return collector

    def rows(self):
        return self.c.query("list", {})["items"]

    def test_private_restart_pages_and_search(self):
        self.assertEqual(self.c.scan()["ready"], 1)
        self.c = self.open()
        self.assertEqual(self.c.scan()["cached"], 1)
        self.assertEqual(len(self.rows()), 1)
        self.assertEqual(stat.S_IMODE(self.c.path.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.root.stat().st_mode), 0o700)
        self.put.assert_not_called()
        key = self.rows()[0]["id"]
        self.assertEqual(self.c.query("search", dict(query="PHRASE"))["items"], self.rows())
        self.assertIn("Example", self.c.query("get", dict(id=key))["content"])
        page = self.c.query("transcript", dict(id=key))
        more = self.c.query("transcript", dict(id=key, offset=page["next"]))
        self.assertEqual(page["content"] + more["content"], self.api.text)
        self.api.owner = "second"
        self.assertFalse(self.rows())
        self.assertEqual(self.c.query("get", dict(id=key))["status"], "not_found")

    def test_kb_lost_ack(self):
        self.put.side_effect = [ReadError("kb"), None]
        for _ in range(3):
            self.open(knowledge=True).scan()
        self.assertEqual(self.put.call_count, 2)
        first, retry = self.put.call_args_list
        self.assertEqual(first, retry)
        data = first.args[0]
        self.assertNotIn("transcript", data)
        self.assertNotIn("private", json.dumps(data))
        self.assertNotIn("Hidden", json.dumps(data))
        self.assertIn("Check", data["minutes"]["markdown"])
        self.assertEqual(summary("unknown format"), "")

    def test_absent_denied_empty_then_ready(self):
        self.api.note = ""
        self.assertEqual(self.c.scan()["no_notes"], 1)
        self.api.note = "sample"
        self.api.denied = True
        self.assertEqual(self.c.scan(True)["read_failed"], 1)
        self.api.denied = False
        self.api.text = ""
        self.assertEqual(self.c.scan()["pending"], 1)
        self.api.text = "available"
        self.assertEqual(self.c.scan()["ready"], 1)
        self.assertEqual(len(self.rows()), 1)

    def test_partial_scan_replays(self):
        self.api.pages = True
        with self.assertRaises(ReadError):
            self.c.scan()
        db = sqlite3.connect(self.c.path)
        self.addCleanup(db.close)
        self.assertEqual(db.execute("SELECT count(*) FROM scans").fetchone()[0], 0)
        self.api.pages = False
        self.assertEqual(self.open().scan()["cached"], 1)
        self.assertEqual(db.execute("SELECT count(*) FROM scans").fetchone()[0], 1)

    def test_expiry(self):
        self.c.scan()
        db = sqlite3.connect(self.c.path)
        self.addCleanup(db.close)
        with db:
            db.execute("UPDATE meetings SET ended='2000-01-01'")
        self.c.scan()
        self.assertEqual(self.rows()[0]["status"], "expired")
        self.assertFalse(self.c.query("search", dict(query="private"))["items"])

    def test_filters(self):
        self.assertTrue(selected("Demo", dict(include=["DE", "missing"])))
        self.assertFalse(selected("Demo", dict(include=["de"], exclude=["Mo"])))
        self.assertEqual(self.open(include=["missing"]).scan()["skipped"], 1)
        self.assertFalse(self.rows())

    def test_revisions(self):
        self.c.read = Mock(side_effect=[dict(document=dict(content="text", revision_id=n))
                                       for n in (1, 2)])
        self.assertEqual(self.c.document("example", True), "")

    @patch("subprocess.run")
    def test_read_only(self, run):
        api = Lark("example")
        self.assertEqual(set(READS.values()), {("vc", "+detail"), ("vc", "+search"),
                         ("note", "+detail"), ("docs", "+fetch"), ("contact", "+get-user")})
        with self.assertRaises(KeyError):
            api("unsupported")
        run.assert_not_called()
        run.return_value = subprocess.CompletedProcess([], 0, b'{"ok":true,"data":{}}')
        for op in READS:
            api(op)
            self.assertEqual(run.call_args.args[0][3:], ["--as", "user", "--profile=example"])
        run.side_effect = subprocess.TimeoutExpired("sensitive", 30)
        with self.assertRaisesRegex(ReadError, "^note$"):
            api("note")
        run.side_effect = None
        run.return_value = subprocess.CompletedProcess([], 1, b'{"error":"private"}')
        with self.assertRaisesRegex(ReadError, "^detail$"):
            api("detail")

    def test_rpc_and_consent(self):
        hub = Runtime(False)
        node = Runtime(True)
        node.handle("initialize", {})
        self.assertIsNone(node.worker)
        node.worker = Worker(self.c)
        hub.config = dict(machines=["sample"], consent=True)
        hub.call = lambda method, data: node.handle(data["method"], data["params"])
        sync = dict(contribution="feishumeetingnotes_sync")
        hub.handle("mcp_tools.describe", sync)
        with self.assertRaises(ValueError):
            hub.handle("mcp_tools.call", sync)
        self.assertFalse(node.worker.wake.is_set())
        hub.handle("mcp_tools.do", sync)
        self.assertTrue(node.worker.wake.is_set())
        output = hub.handle("mcp_tools.call", dict(contribution="feishumeetingnotes_list"))
        self.assertEqual(json.loads(output["text"])["items"], [])

    def seed_window(self):
        self.api = Window()
        self.c = self.open()
        self.c.scan()
        self.api.visible = True

    def run_cycles(self, worker, count):
        class StopLoop(BaseException):
            pass

        worker.wake.wait = Mock(side_effect=[False] * (count - 1) + [StopLoop])
        with self.assertRaises(StopLoop):
            worker.loop()

    def test_restart_queue(self):
        self.seed_window()
        self.assertEqual(Worker(self.c).handle("sync", {}), {"state": "queued"})
        self.run_cycles(Worker(self.open()), 1)
        self.assertEqual(self.rows()[0]["status"], "ready")
        self.open().scan()
        self.assertEqual(self.api.windows, [True, True, False])

    def test_timer_clear(self):
        self.seed_window()
        worker = Worker(self.c)
        clear = worker.wake.clear

        def on_clear():
            if worker.wake.wait.call_count == 1:
                self.assertEqual(worker.request_scan(), {"state": "queued"})
            clear()

        worker.wake.clear = on_clear
        self.run_cycles(worker, 2)
        self.assertEqual(self.api.windows, [True, False, True])
        self.assertEqual(self.rows()[0]["status"], "ready")

    def test_inflight_coalescing(self):
        self.seed_window()
        worker = Worker(self.c)
        discover = self.c.discover

        def during_scan(*args):
            if len(self.api.windows) == 1:
                for _ in range(3):
                    worker.request_scan()
            return discover(*args)

        self.c.discover = during_scan
        worker.request_scan()
        self.run_cycles(worker, 3)
        self.assertEqual(self.api.windows, [True, True, True, False])

    def test_old_manual_error(self):
        self.seed_window()
        with closing(self.c.connect()) as db:
            db.execute("UPDATE scans SET completed=completed-60")
            before = db.execute("SELECT completed FROM scans").fetchone()[0]
            self.api.failed = True
            self.assertEqual(self.c.scan(True)["errors"], 1)
            self.assertEqual(db.execute("SELECT completed FROM scans").fetchone()[0], before)
        self.api.failed = False
        self.assertEqual(self.open().scan().get("ready"), 1)
        self.open().scan()
        self.assertEqual(self.api.windows, [True, True, True, False])

    def test_cached_manual_error(self):
        self.seed_window()
        self.api.note = ""
        self.assertEqual(self.c.scan(True)["no_notes"], 1)
        self.api.note = "sample"
        self.api.failed = True
        self.assertEqual(self.c.scan(True)["errors"], 1)
        self.api.failed = False
        self.assertEqual(self.open().scan().get("ready"), 1)
        self.assertEqual(self.rows()[0]["status"], "ready")

    def test_split_retry(self):
        def read(op, **args):
            if op == "document" and args["doc"] == missing:
                raise ReadError("document")
            return self.api(op, **args)

        self.c.read = Mock(profile="sample", side_effect=read)
        missing = "words"
        self.assertEqual(self.c.scan()["read_failed"], 1)
        missing = "notes"
        self.assertEqual(self.c.scan().get("ready"), 1)
        key = self.rows()[0]["id"]
        self.assertEqual(self.rows()[0]["status"], "ready")
        for op in ("get", "transcript"):
            self.assertTrue(self.c.query(op, dict(id=key))["content"])
        self.assertEqual(self.open().scan()["cached"], 1)

    def test_repair_complete_snapshot(self):
        self.c.scan()
        with closing(self.c.connect()) as db:
            db.execute("UPDATE meetings SET status='read_failed'")
        self.c = self.open()
        self.assertEqual(self.rows()[0]["status"], "ready")
        self.assertEqual(self.c.scan()["cached"], 1)

    def test_interrupted_manual_scan(self):
        self.seed_window()
        worker = Worker(self.c)
        worker.request_scan()
        self.c.discover = Mock(side_effect=ReadError("search"))
        self.run_cycles(worker, 1)
        self.assertEqual(worker.status["state"], "failed")
        self.assertEqual(self.open().scan()["ready"], 1)
        self.assertEqual(self.api.windows, [True, True])

    def test_stale_writer(self):
        entered, release = threading.Event(), threading.Event()
        slow = self.open()

        def read(op, **args):
            if op == "detail":
                entered.set()
                self.assertTrue(release.wait(5))
                empty = Fixture()
                empty.note = ""
                return empty(op, **args)
            return self.api(op, **args)

        slow.read = Mock(profile="sample", side_effect=read)
        with ThreadPoolExecutor(1) as pool:
            late = pool.submit(slow.scan)
            self.assertTrue(entered.wait(5))
            try:
                self.assertEqual(self.c.scan()["ready"], 1)
            finally:
                release.set()
            result = late.result()
        self.assertEqual(self.rows()[0]["status"], "ready")
        self.assertFalse(result.get("no_notes"))
        self.assertEqual(self.c.scan()["cached"], 1)

    def test_overlap_put(self):
        self.c.scan()
        first, second = self.open(knowledge=True), self.open(knowledge=True)
        entered, release = threading.Event(), threading.Event()

        def publish(payload):
            entered.set()
            self.assertTrue(release.wait(5))

        self.put.side_effect = publish
        with ThreadPoolExecutor(2) as pool:
            one = pool.submit(first.scan)
            self.assertTrue(entered.wait(5))
            try:
                two = pool.submit(second.scan)
                self.assertEqual(two.result(timeout=3)["published"], 0)
            finally:
                release.set()
            self.assertEqual(one.result()["published"], 1)
        self.assertEqual(second.scan()["published"], 0)
        self.put.assert_called_once()


class Window(Fixture):
    visible = False
    failed = False

    def __init__(self):
        self.start = datetime.now().astimezone() - timedelta(hours=48)
        self.windows = []

    def __call__(self, op, **args):
        if op == "search":
            included = datetime.fromisoformat(args["start"]) <= self.start
            self.windows.append(included)
            items = [dict(id="example")] if self.visible and included else []
            return dict(items=items, has_more=False)
        if op == "detail":
            if self.failed:
                raise ReadError("detail")
            return dict(meetings=[dict(meeting_id="example", topic="Demo", note_id=self.note,
                                       start_time=self.start.isoformat(),
                                       end_time=(self.start + timedelta(hours=1)).isoformat())])
        return super().__call__(op, **args)
