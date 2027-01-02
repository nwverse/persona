"""A fake Hub that forwards direct invoke_http POSTs to a registered sender.

larkx posts to ``/api/v1/extensions/<extension><invoke_path>`` with its per-run token. The test server records
each request and lets a test answer it from the sender's side, mirroring the real Hub proxy boundary.
"""
import http.server
import json
import threading
import time


class InvokeHub:
    def __init__(self, extension="example-sender", invoke_path="/outbound/send"):
        self.extension = extension
        self.invoke_path = invoke_path
        self.url = ""  # set after the server starts
        self.token = "test-extension-token"
        self._records = []
        self._condition = threading.Condition()
        # ref -> holder with the response the test will send
        self._holders = {}
        self._lock = threading.Lock()
        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), self._Handler)
        self._server.hub = self
        self._server.daemon_threads = True
        self.url = "http://127.0.0.1:%d" % self._server.server_address[1]
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()

    def close(self):
        # Release every POST still waiting for a test answer so handler threads do not linger.
        with self._condition:
            for holder in self._holders.values():
                holder["status"] = 200
                holder["body"] = {}
                holder["event"].set()
        self._server.shutdown()
        self._server.server_close()

    class _Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            hub = self.server.hub
            length = int(self.headers.get("Content-Length") or 0)
            raw = self.rfile.read(length) if length else b""
            try:
                offer = json.loads(raw.decode("utf-8"))
            except (UnicodeDecodeError, ValueError):
                offer = None
            path = self.path
            authorization = self.headers.get("Authorization", "")
            record = hub._record(path, authorization, raw, offer)
            status, body = hub._wait_response(record["ref"])
            data = body if isinstance(body, bytes) else json.dumps(body).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            try:
                self.wfile.write(data)
            except (BrokenPipeError, ConnectionResetError):
                pass  # The client gave up at its deadline; the sender still "sent" nothing back.

    @staticmethod
    def _ref(offer, ref):
        if isinstance(offer, dict) and offer.get("ref"):
            return str(offer["ref"])
        return "channel:" + str(ref)

    def _record(self, path, authorization, raw, offer):
        ref = self._ref(offer, "")
        record = {
            "ref": ref, "path": path, "authorization": authorization,
            "raw": raw, "offer": offer, "at": time.time(),
        }
        with self._condition:
            self._records.append(record)
            self._holders.setdefault(
                ref, {"event": threading.Event(), "status": 200, "body": {}, "content_type": "application/json"})
            self._condition.notify_all()
        return record

    def _wait_response(self, ref, timeout=30):
        with self._condition:
            holder = self._holders.setdefault(
                ref, {"event": threading.Event(), "status": 200, "body": {}, "content_type": "application/json"})
            event = holder["event"]
        event.wait(timeout)
        return holder["status"], holder["body"]

    def respond(self, ref, status=200, body=None, **fields):
        """Answer one POST. Returns 404 when no POST for ref is pending (its delivery was resumed/closed)."""
        full = ref if str(ref).startswith("channel:") else "channel:" + str(ref)
        if body is None:
            body = dict(fields)
        with self._condition:
            holder = self._holders.get(full)
            if holder is None:
                return 404
            holder["status"] = status
            holder["body"] = body
            holder["event"].set()
        return status

    def respond_raw(self, ref, status, data, content_type="application/json"):
        full = ref if str(ref).startswith("channel:") else "channel:" + str(ref)
        with self._condition:
            holder = self._holders.get(full)
            if holder is None:
                return 404
            holder["status"] = status
            holder["body"] = data if isinstance(data, bytes) else data.encode("utf-8")
            holder["content_type"] = content_type
            holder["event"].set()
        return status

    def wait_offer(self, ref=None, timeout=5):
        """Wait for the POST carrying ref, returning its offer, or None on timeout."""
        full = ref if ref is None or str(ref).startswith("channel:") else "channel:" + str(ref)
        deadline = time.time() + timeout
        with self._condition:
            while time.time() < deadline:
                for record in reversed(self._records):
                    if full is None or record["ref"] == full:
                        return record["offer"]
                self._condition.wait(0.05)
        return None

    def wait_next(self, after=None, timeout=5):
        """The next request after record index ``after``; used by the claim-shaped helper."""
        deadline = time.time() + timeout
        with self._condition:
            while time.time() < deadline:
                for record in self._records[after or 0:]:
                    return record
                self._condition.wait(0.05)
        return None

    def requests_for(self, ref):
        full = ref if str(ref).startswith("channel:") else "channel:" + str(ref)
        with self._condition:
            return [r for r in self._records if r["ref"] == full]

    def count(self, ref):
        return len(self.requests_for(ref))

    def paths(self):
        with self._condition:
            return [r["path"] for r in self._records]
