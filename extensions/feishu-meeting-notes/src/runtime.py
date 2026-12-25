"""Persona protocol 1. Only the selected node starts a collector."""
import json
import os
from pathlib import Path
import queue
import sys
import threading
import uuid

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))
from collector import Collector, ReadError

MANIFEST = json.loads((ROOT / "persona-extension.json").read_text())
TOOLS = {item["id"]: item["id"].split("_", 1)[1]
         for item in MANIFEST["contributes"]["mcp_tools"]}


class Worker:
    def __init__(self, collector):
        self.collector = collector
        self.wake = threading.Event()
        self.status = {"state": "starting"}

    def request_scan(self):
        # Manual requests and future event hints share one coalescing wakeup.
        self.collector.queue_manual()
        self.wake.set()
        return {"state": "queued"}

    def loop(self):
        delay = self.collector.cfg.get("interval", 10) * 60
        while True:
            # Clear the hint before sampling the durable request. A later enqueue
            # either joins this scan or wakes the next one.
            self.wake.clear()
            self.status = {"state": "scanning"}
            try:
                report = self.collector.scan()
                partial = report["errors"] or report.get("read_failed") or report["unsupported"]
                self.status = dict(state="partial" if partial else "complete", counts=report)
            except ReadError as error:
                self.status = dict(state="failed", step=str(error))
            except Exception:
                self.status = dict(state="failed", step="storage_or_format")
            self.wake.wait(delay)

    def handle(self, op, args):
        if op == "sync":
            return self.request_scan()
        try:
            result = self.collector.query(op, args)
        except ReadError:
            result = dict(error="Check the selected lark-cli user profile and sign-in.")
        return dict(result, scan=self.status)


class Runtime:
    def __init__(self, node):
        self.node = node
        self.lock = threading.Lock()
        self.pending = {}
        self.worker = None
        self.config = {}

    def send(self, frame):
        with self.lock:
            print(json.dumps(frame, ensure_ascii=False), flush=True)

    def call(self, method, params):
        rid = uuid.uuid4().hex
        response = queue.Queue(1)
        self.pending[rid] = response
        try:
            self.send(dict(id=rid, method=method, params=params))
            reply = response.get(timeout=40)
            if "error" in reply:
                raise ReadError(method)
            return reply["result"]
        except queue.Empty:
            raise ReadError(method) from None
        finally:
            self.pending.pop(rid, None)

    def handle(self, method, params):
        if method == "manifest":
            return MANIFEST
        if method == "initialize":
            self.config = params.get("config") or {}
            if self.node and self.worker is None and self.config.get("consent") is True:
                folder = Path((params.get("extension") or params["plugin"])["data_dir"])
                collector = Collector(folder, self.config, lambda data: self.call("kb.put_recording", data))
                self.worker = Worker(collector)
                threading.Thread(target=self.worker.loop, daemon=True).start()
            return dict(protocol=1, **{k: MANIFEST[k] for k in ("id", "version", "contributes")})
        if method == "ping":
            return {}
        if self.node:
            if method != "notes.call" or params["op"] not in TOOLS.values():
                raise ValueError()
            if not self.worker:
                return dict(error="Confirm permission in extension settings.")
            return self.worker.handle(params["op"], params["args"])
        op = TOOLS[params["contribution"]]
        if op == "sync" and method == "mcp_tools.describe":
            return dict(summary="Scan recent Feishu meetings and save notes according to your settings.")
        if method != ("mcp_tools.do" if op == "sync" else "mcp_tools.call"):
            raise ValueError()
        machines = self.config.get("machines")
        if not machines or self.config.get("consent") is not True:
            return dict(text="Select a computer and confirm permission in extension settings.")
        result = self.call("nodes.call", dict(machine=machines[0], method="notes.call",
                                              params=dict(op=op, args=params.get("args") or {})))
        return dict(text=json.dumps(result, ensure_ascii=False))

    def respond(self, frame):
        try:
            result = self.handle(frame["method"], frame.get("params") or {})
            reply = dict(result=result)
        except Exception:
            reply = dict(error=dict(code="failed", message="Check the computer and meeting notes settings."))
        if "id" in frame:
            self.send(dict(id=frame["id"], **reply))

    def run(self):
        for line in sys.stdin:
            frame = json.loads(line)
            if "method" not in frame:
                response = self.pending.get(frame.get("id"))
                if response:
                    response.put_nowait(frame)
            elif frame["method"] in ("manifest", "initialize", "ping"):
                self.respond(frame)
            else:
                threading.Thread(target=self.respond, args=(frame,), daemon=True).start()


if __name__ == "__main__":
    os.umask(0o077)
    Runtime(sys.argv[1:] == ["node"]).run()
