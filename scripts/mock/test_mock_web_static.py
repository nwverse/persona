"""MOCK_WEB static serving for same-origin browser checks (the core-tasks E2E smoke).

Pins the review finding that built root files (/sw.js, /manifest.webmanifest, icons) are served with their real
content type instead of being returned as index.html, unknown SPA routes fall back to index.html, and path traversal
cannot escape the web root.
"""
import http.client
import os
from pathlib import Path
import socket
import tempfile
import unittest

from test_mock_hub_mesh import Mock, free_ports


def free_port():
    return free_ports(1)[0]


class MockWebStaticTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = tempfile.mkdtemp(prefix="mock-web-root-")
        Path(cls.root, "index.html").write_text("<html>spa</html>", encoding="utf-8")
        Path(cls.root, "sw.js").write_text("self.addEventListener('install', () => {})", encoding="utf-8")
        Path(cls.root, "manifest.webmanifest").write_text('{"name":"Persona"}', encoding="utf-8")
        Path(cls.root, "icon.png").write_bytes(b"\x89PNG\r\n\x1a\nfake")
        assets = Path(cls.root, "assets")
        assets.mkdir()
        Path(assets, "app.js").write_text("console.log(1)", encoding="utf-8")
        cls.port = free_port()
        # MOCK_LARK_PINS makes /test/lark-pins/state a registered fixture route that must survive the SPA fallback.
        cls.hub = Mock(cls.port, MOCK_WEB=cls.root, MOCK_LARK_PINS="1")
        cls.addClassCleanup(cls.hub.stop)

    def get(self, path, raw_path=None):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=5)
        if raw_path is not None:
            conn.request("GET", raw_path)
        else:
            conn.request("GET", path)
        res = conn.getresponse()
        body = res.read()
        headers = {k.lower(): v for k, v in res.getheaders()}
        conn.close()
        return res.status, headers, body

    def test_built_root_files_keep_their_contents_and_types(self):
        status, headers, body = self.get("/sw.js")
        self.assertEqual(status, 200)
        self.assertIn("javascript", headers["content-type"])
        self.assertIn(b"addEventListener", body)

        status, headers, body = self.get("/manifest.webmanifest")
        self.assertEqual(status, 200)
        self.assertIn("manifest+json", headers["content-type"])
        self.assertIn(b"Persona", body)

        status, headers, body = self.get("/icon.png")
        self.assertEqual(status, 200)
        self.assertEqual(headers["content-type"], "image/png")
        self.assertTrue(body.startswith(b"\x89PNG"))

        status, headers, body = self.get("/assets/app.js")
        self.assertEqual(status, 200)
        self.assertIn("javascript", headers["content-type"])
        self.assertIn(b"console.log", body)

    def test_unknown_spa_route_falls_back_to_index(self):
        for path in ("/overview", "/persona/lead-1", "/todos?id=x"):
            status, headers, body = self.get(path)
            self.assertEqual(status, 200, path)
            self.assertIn("text/html", headers["content-type"], path)
            self.assertEqual(body, b"<html>spa</html>", path)

    def test_missing_built_asset_is_404_not_the_spa_page(self):
        status, headers, body = self.get("/assets/index-gone.js")
        self.assertEqual(status, 404)
        self.assertIn("application/json", headers["content-type"])
        self.assertNotIn(b"spa", body)

    def test_test_fixture_routes_stay_json_when_lark_pins_enabled(self):
        # The catch-all must not shadow /test/lark-pins/state (registered later in do_GET).
        status, headers, body = self.get("/test/lark-pins/state")
        self.assertEqual(status, 200)
        self.assertIn("application/json", headers["content-type"])
        self.assertTrue(body.lstrip().startswith(b"{"), body[:80])

    def test_path_traversal_cannot_read_outside_the_root(self):
        # Raw request line keeps the "../" segments; an ordinary client normalizes them away.
        status, headers, body = self.get(None, raw_path="/../../../../etc/passwd")
        self.assertEqual(status, 200)
        self.assertNotIn(b"root:", body)
        # The escape attempt is treated as an unknown route and gets the SPA index, not the host file.
        self.assertEqual(body, b"<html>spa</html>")

        status, _, body = self.get("/%2e%2e/%2e%2e/etc/passwd")
        self.assertNotIn(b"root:", body)


if __name__ == "__main__":
    unittest.main()
