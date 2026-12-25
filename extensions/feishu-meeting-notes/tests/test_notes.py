import json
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
