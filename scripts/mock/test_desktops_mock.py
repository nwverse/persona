"""The mock hub records desktop client registration: register_desktop on a socket, withdrawn by unregister_desktop or by
the socket closing (GET /mock/desktops), and lists desktop_unregister only with MOCK_DESKTOPS=1."""
import base64
import json
import os
from pathlib import Path
import socket
import sys
import time
import unittest
from urllib.parse import quote

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))
from test_mock_hub_mesh import Mock, REQUEST_TIMEOUT_SECONDS  # noqa: E402


class Socket:
    """A WebSocket to the mock, enough to send masked text frames and synchronize via ping/pong."""

    def __init__(self, port, token=None, query_token=False):
        self.sock = socket.create_connection(("127.0.0.1", port), timeout=REQUEST_TIMEOUT_SECONDS)
        self.stream = None
        try:
            self.stream = self.sock.makefile("rb")
            key = base64.b64encode(os.urandom(16)).decode()
            credential = "" if query_token else f"Authorization: Bearer {token}\r\n" if token else ""
            query = f"?token={quote(token or '')}" if query_token else ""
            self.sock.sendall((f"GET /api/v1/ws{query} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nUpgrade: websocket\r\n"
                               f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n"
                               f"{credential}\r\n").encode())
            status = self.stream.readline()
            if b" 101 " not in status:
                raise AssertionError(status)
            while self.stream.readline() not in (b"\r\n", b""):
                pass
        except BaseException:
            self.close()
            raise

    def send(self, message):
        data = json.dumps(message).encode()
        mask = os.urandom(4)
        assert len(data) < 126
        self.sock.sendall(bytes([0x81, 0x80 | len(data)]) + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    def _read_exact(self, count):
        buf = bytearray()
        while len(buf) < count:
            chunk = self.stream.read(count - len(buf))
            if not chunk:
                raise EOFError("WebSocket closed before frame completed")
            buf.extend(chunk)
        return bytes(buf)

    def sync(self, ping_id):
        """Wait for the mock hub's WebSocket read loop to process every frame sent before this ping."""
        self.send({"type": "ping", "id": ping_id})
        deadline = time.monotonic() + REQUEST_TIMEOUT_SECONDS
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError(f"timed out waiting for pong {ping_id!r}")
            self.sock.settimeout(remaining)
            head = self._read_exact(2)
            opcode = head[0] & 0x0F
            length = head[1] & 0x7F
            if length == 126:
                length = int.from_bytes(self._read_exact(2), "big")
            elif length == 127:
                length = int.from_bytes(self._read_exact(8), "big")
            payload = self._read_exact(length)
            if opcode == 1:
                frame = json.loads(payload)
                if frame.get("type") == "pong" and frame.get("id") == ping_id:
                    return

    def close(self):
        try:
            if self.stream is not None:
                self.stream.close()
        finally:
            self.stream = None
            if self.sock is not None:
                self.sock.close()
                self.sock = None


class DesktopsMockTests(unittest.TestCase):
    def hub(self, **env):
        hub = Mock(0, **env)
        self.addCleanup(hub.stop)
        return hub

    def state(self, hub, want, timeout=REQUEST_TIMEOUT_SECONDS):
        """The registration state once it is `want` (the mock reads a socket's message on its own thread)."""
        deadline = time.monotonic() + timeout
        while True:
            state = hub.get("/mock/desktops")
            if want(state) or time.monotonic() > deadline:
                return state
            time.sleep(0.05)

    def test_register_then_unregister_and_close(self):
        hub = self.hub(MOCK_DESKTOPS="1")
        self.assertEqual(hub.get("/mock/desktops"), {"registered": [], "log": []})
        first = Socket(hub.port)
        self.addCleanup(first.close)
        first.send({"type": "unregister_desktop"})  # nothing registered on this socket: not a withdrawal
        first.send({"type": "register_desktop", "device_name": "Persona desktop"})
        state = self.state(hub, lambda s: s["registered"])
        self.assertEqual(state, {"registered": ["Persona desktop"], "log": [{"event": "register", "device_name": "Persona desktop"}]})
        first.send({"type": "unregister_desktop"})
        state = self.state(hub, lambda s: not s["registered"])
        self.assertEqual([e["event"] for e in state["log"]], ["register", "unregister"])
        first.send({"type": "register_desktop", "device_name": "Persona desktop"})
        self.state(hub, lambda s: s["registered"])
        first.close()
        state = self.state(hub, lambda s: not s["registered"])
        self.assertEqual(state["registered"], [])
        self.assertEqual([e["event"] for e in state["log"]], ["register", "unregister", "register", "close"])

    def test_answer_only_cannot_register(self):
        hub = self.hub(MOCK_PAIR_TOKEN="jp_desktop_test")
        credential = hub.post(
            "/api/v1/auth/tokens",
            {"kind": "watch", "name": "Test watch"},
            headers={"Authorization": "Bearer jp_desktop_test"},
        )
        self.assertEqual(credential["role"], "answer")
        watch = Socket(hub.port, credential["token"])
        self.addCleanup(watch.close)
        for attempt in range(3):
            watch.send({"type": "register_desktop", "device_name": "Not a desktop"})
            # Sync on the same WebSocket so the server's sequential read loop has already handled register_desktop.
            watch.sync(f"watch-register-{attempt}")
            self.assertEqual(hub.get("/mock/desktops"), {"registered": [], "log": []})

    def test_full_credential_can_register(self):
        hub = self.hub(MOCK_PAIR_TOKEN="jp_desktop_test")
        credential = hub.post(
            "/api/v1/auth/tokens",
            {"kind": "phone", "name": "Test phone"},
            headers={"Authorization": "Bearer jp_desktop_test"},
        )
        self.assertEqual(credential["role"], "full")
        phone = Socket(hub.port, credential["token"], query_token=True)
        self.addCleanup(phone.close)
        phone.send({"type": "register_desktop", "device_name": "Persona desktop"})
        state = self.state(hub, lambda s: s["registered"])
        self.assertEqual(state["registered"], ["Persona desktop"])

    def test_feature_only_when_asked(self):
        self.assertNotIn("desktop_unregister", self.hub().get("/api/v1/health")["features"])
        features = self.hub(MOCK_DESKTOPS="1").get("/api/v1/health")["features"]
        self.assertIn("desktops", features)
        self.assertIn("desktop_unregister", features)


if __name__ == "__main__":
    unittest.main()
