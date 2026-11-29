#!/usr/bin/env python3
"""Unit tests for scripts/ci/net-e2e.py helper functions (no Docker, no live hub)."""
import importlib.util
import os
import socket
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location("net_e2e", HERE / "net-e2e.py")
net_e2e = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(net_e2e)


class TestNetE2EHelpers(unittest.TestCase):
    def test_parse_table_handles_spaces_in_last_column(self):
        sample = (
            "STARTED  ENDED  FROM  TO  PORT  VIA  STATE  OUT  IN  FAILURE\n"
            "2026-11-29T12:00:00Z  2026-11-29T12:00:01Z  alpha  beta  22  ssh-proxy  refused  0  0  net_work: gamma is a work computer\n"
            "2026-11-29T12:00:02Z  2026-11-29T12:00:03Z  alpha  beta  8080  forward  done  120  340  -\n"
        )
        rows = net_e2e.parse_table(sample)
        self.assertEqual(len(rows), 2)
        self.assertEqual(rows[0]["FROM"], "alpha")
        self.assertEqual(rows[0]["STATE"], "refused")
        self.assertEqual(rows[0]["FAILURE"], "net_work: gamma is a work computer")
        self.assertEqual(rows[1]["VIA"], "forward")
        self.assertEqual(rows[1]["IN"], "340")

    def test_clean_env_isolates_home_and_strips_user_path(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            home = root / "node-a"
            tmp = root / "tmp"
            env = net_e2e.clean_env(home, tmp)
            self.assertEqual(env["HOME"], str(home))
            self.assertEqual(env["PERSONA_HOME"], str(home / ".persona"))
            self.assertEqual(env["TMPDIR"], str(tmp))
            self.assertTrue(env["HERDR_SOCKET_PATH"].startswith(str(home)))
            self.assertTrue(env["HC_SOCKET"].startswith(str(home)))
            self.assertNotIn(str(Path.home()), env["PATH"])

    def test_assert_refusal_stderr_matches_code(self):
        ok = subprocess.CompletedProcess(
            ["persona-node"], 1, stdout="", stderr="persona-node net: Port 9999 is not exposed on beta. (net_not_exposed)\n"
        )
        line = net_e2e.assert_refusal_stderr(ok, "net_not_exposed", "unexposed")
        self.assertIn("(net_not_exposed)", line)

        wrong_code = subprocess.CompletedProcess(
            ["persona-node"], 1, stdout="", stderr="persona-node net: offline (net_offline)\n"
        )
        with self.assertRaises(net_e2e.Failed):
            net_e2e.assert_refusal_stderr(wrong_code, "net_not_exposed", "unexposed")

        wrong_rc = subprocess.CompletedProcess(
            ["persona-node"], 0, stdout="", stderr="(net_not_exposed)\n"
        )
        with self.assertRaises(net_e2e.Failed):
            net_e2e.assert_refusal_stderr(wrong_rc, "net_not_exposed", "unexposed")

    def test_socks5_connect_reply_roundtrip(self):
        srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        srv.bind(("127.0.0.1", 0))
        srv.listen(1)
        port = srv.getsockname()[1]
        seen = []

        def serve():
            try:
                conn, _ = srv.accept()
                with conn:
                    g = net_e2e.recv_exact(conn, 3)
                    seen.append(g)
                    conn.sendall(b"\x05\x00")
                    hdr = net_e2e.recv_exact(conn, 4)
                    seen.append(hdr)
                    dlen = net_e2e.recv_exact(conn, 1)[0]
                    body = net_e2e.recv_exact(conn, dlen + 2)
                    seen.append(body)
                    conn.sendall(bytes([0x05, 0x02, 0x00, 0x01, 0, 0, 0, 0, 0, 0]))
            finally:
                srv.close()

        t = threading.Thread(target=serve, daemon=True)
        t.start()
        rep = net_e2e.socks5_connect_reply(
            port, net_e2e.SOCKS5_ATYP_DOMAIN, net_e2e.socks5_domain_bytes("example.com"), 80
        )
        t.join(timeout=5)
        self.assertEqual(rep, 0x02)
        self.assertEqual(seen[0], b"\x05\x01\x00")
        self.assertEqual(seen[1], b"\x05\x01\x00\x03")

    def test_pick_free_port_respects_reserved(self):
        reserved = set()
        p1 = net_e2e.pick_free_port(reserved)
        p2 = net_e2e.pick_free_port(reserved)
        self.assertNotEqual(p1, p2)
        self.assertIn(p1, reserved)
        self.assertIn(p2, reserved)


if __name__ == "__main__":
    unittest.main()
