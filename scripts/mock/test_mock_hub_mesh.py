#!/usr/bin/env python3
"""The mock hub's mesh fields (scripts/mock/mock_hub.py, docs/archive/operations/plan-hub-mesh.md 2.6): absent by default, shaped like the
contract when MOCK_HUB_NAME and the other MOCK_* mesh variables are set.

    python3 scripts/mock/test_mock_hub_mesh.py      # two free ports the kernel picks (MOCK_MESH_TEST_PORTS=a,b to choose)

Each class starts its own mock hubs and stops them (then checks the port is free) when it is done.
"""
import base64
import io
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import ProxyHandler, Request, build_opener
import uuid

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))
import mock_process  # noqa: E402

MOCK = HERE / "mock_hub.py"
LOOPBACK = "127.0.0.1"
# Loopback only, never through a proxy the shell names (docs/lessons/testing.md).
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can starve the hub process for well over ten seconds (#52641, #53407).
STARTUP_TIMEOUT_SECONDS = 30
REQUEST_TIMEOUT_SECONDS = 30
HEALTH_PROBE_TIMEOUT_SECONDS = 5
# SIGTERM handling can be slow on a loaded runner; the default five seconds turned a failed-start diagnostic into a
# TimeoutExpired from stop().
STOP_TIMEOUT_SECONDS = 15
_LISTEN_RE = re.compile(rf"^mock hub on {re.escape(LOOPBACK)}:(\d+)$", re.M)


def free_ports(n):
    """n ports free now, the kernel's choice: a fixed one can be taken as the source port of any outgoing connection
    where the ephemeral range covers it (10000-65535 on the hub release machine)."""
    socks = [socket.socket() for _ in range(n)]
    try:
        for s in socks:
            s.bind((LOOPBACK, 0))
        return [s.getsockname()[1] for s in socks]
    finally:
        for s in socks:
            s.close()


PORTS = ([int(x) for x in os.environ["MOCK_MESH_TEST_PORTS"].split(",")] if os.environ.get("MOCK_MESH_TEST_PORTS")
         else free_ports(2))
MESH_KEYS = ("hub_id", "hub_name", "machine_uid", "route")
NAMES = {"server": "工作服务器", "macbook": "工作 MacBook"}


def listening(port):
    try:
        with socket.create_connection((LOOPBACK, port), timeout=0.5):
            return True
    except OSError:
        return False


def _read_log(log_path, tail=None):
    try:
        text = Path(log_path).read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""
    return text[-tail:] if tail is not None else text


def _parse_listen_port(output):
    found = _LISTEN_RE.search(output)
    return int(found.group(1)) if found else None


def _request_json(url, *, body=None, method=None, headers=None, timeout=REQUEST_TIMEOUT_SECONDS, opener=OPENER):
    data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
    req_headers = {} if data is None else {"Content-Type": "application/json"}
    if headers:
        req_headers.update(headers)
    request = Request(url, data=data, method=method, headers=req_headers)
    try:
        with opener.open(request, timeout=timeout) as response:
            return json.load(response)
    except HTTPError as err:
        err.close()
        raise


def _request_status(url, *, body=None, method=None, headers=None, timeout=REQUEST_TIMEOUT_SECONDS, opener=OPENER):
    data = None if body is None else (body if isinstance(body, bytes) else json.dumps(body).encode())
    req_headers = {} if data is None else {"Content-Type": "application/json"}
    if headers:
        req_headers.update(headers)
    request = Request(url, data=data, method=method, headers=req_headers)
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, json.load(response)
    except HTTPError as err:
        with err:
            return err.code, json.loads(err.read() or b"null")


def _wait_for_ready(process, log_path, *, port=None, timeout=STARTUP_TIMEOUT_SECONDS, opener=OPENER,
                    monotonic=time.monotonic, sleep=time.sleep):
    deadline = monotonic() + timeout
    resolved_port = port
    while True:
        rc = process.poll()
        if rc is not None:
            raise RuntimeError(f"mock hub exited (code {rc}): {_read_log(log_path, tail=2000)}")
        if resolved_port is None:
            resolved_port = _parse_listen_port(_read_log(log_path))
        if resolved_port is not None:
            base = f"http://{LOOPBACK}:{resolved_port}"
            probe_timeout = min(HEALTH_PROBE_TIMEOUT_SECONDS, max(0.1, deadline - monotonic()))
            try:
                with opener.open(Request(base + "/api/v1/health"), timeout=probe_timeout):
                    return resolved_port, base
            except HTTPError as err:
                err.close()
            except (URLError, TimeoutError, OSError):
                pass
        remaining = deadline - monotonic()
        if remaining <= 0:
            rc = process.poll()
            if rc is not None:
                raise RuntimeError(f"mock hub exited (code {rc}): {_read_log(log_path, tail=2000)}")
            raise RuntimeError(f"mock hub did not answer in {timeout} s: {_read_log(log_path, tail=2000)}")
        sleep(min(0.1, remaining))


class Mock:
    """One mock hub on a port (0 lets the kernel pick one) with extra environment variables (any MOCK_* of the
    caller's shell left out)."""

    def __init__(self, port=0, **env):
        if port and listening(port):
            raise RuntimeError(f"port {port} is already in use")
        self.port = port or None
        self.base = f"http://{LOOPBACK}:{port}" if port else None
        self.process = None
        self._stopped = False
        # delete=False lets _wait_for_ready read the log by path while the child writes it cross-platform (#32412).
        self.log = tempfile.NamedTemporaryFile(prefix="mock-hub-", suffix=".log", delete=False)
        self._log_path = self.log.name
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        try:
            # -u: -I implies -E (ignoring PYTHONUNBUFFERED), so unbuffered stdio flushes the listen line promptly.
            self.process = subprocess.Popen(
                [sys.executable, "-I", "-u", str(MOCK)],
                env=dict(clean, PORT=str(port), **env),
                stdout=self.log,
                stderr=self.log,
            )
            self.port, self.base = _wait_for_ready(
                self.process,
                self._log_path,
                port=port or None,
                timeout=STARTUP_TIMEOUT_SECONDS,
            )
        except BaseException:
            self.stop(check_port=False)
            raise

    def output(self):
        return _read_log(self._log_path, tail=2000)

    def stop(self, *, check_port=True):
        if self._stopped:
            return
        self._stopped = True
        try:
            if self.process is not None:
                mock_process.stop(self.process, timeout=STOP_TIMEOUT_SECONDS)
        finally:
            try:
                self.log.close()
            except OSError:
                pass
            mock_process.remove_log(self._log_path)
        if check_port and self.port:
            deadline = time.monotonic() + STOP_TIMEOUT_SECONDS
            while listening(self.port) and time.monotonic() < deadline:
                time.sleep(0.1)
            if listening(self.port):
                raise RuntimeError(f"port {self.port} is still in use after stopping the mock hub")

    def get(self, path, timeout=REQUEST_TIMEOUT_SECONDS):
        return _request_json(self.base + path, timeout=timeout)

    def post(self, path, body=None, *, headers=None, timeout=REQUEST_TIMEOUT_SECONDS):
        return _request_json(self.base + path, body=body, method="POST", headers=headers, timeout=timeout)

    def get_status(self, path, timeout=REQUEST_TIMEOUT_SECONDS):
        return _request_status(self.base + path, timeout=timeout)

    def request_status(self, method, path, body=None, *, headers=None, timeout=REQUEST_TIMEOUT_SECONDS):
        return _request_status(self.base + path, body=body, method=method, headers=headers, timeout=timeout)

    def ws(self, quiet=1.0, limit=10.0):
        """The JSON frames a new WebSocket gets on connect (hello first), read until the hub goes quiet."""
        sock = socket.create_connection((LOOPBACK, self.port), timeout=max(limit, REQUEST_TIMEOUT_SECONDS))
        key = base64.b64encode(os.urandom(16)).decode()
        sock.sendall((f"GET /api/v1/ws HTTP/1.1\r\nHost: {LOOPBACK}:{self.port}\r\nUpgrade: websocket\r\n"
                      f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
        f = sock.makefile("rb")
        try:
            if b" 101 " not in f.readline():
                raise RuntimeError("no WebSocket upgrade")
            while f.readline() not in (b"\r\n", b""):
                pass
            sock.settimeout(quiet)
            frames, end = [], time.monotonic() + limit
            try:
                while time.monotonic() < end:
                    head = f.read(2)
                    if len(head) < 2:
                        break
                    n = head[1] & 0x7F
                    if n == 126:
                        n = int.from_bytes(f.read(2), "big")
                    elif n == 127:
                        n = int.from_bytes(f.read(8), "big")
                    data = f.read(n)
                    if head[0] & 0x0F == 1:
                        frames.append(json.loads(data))
            except (socket.timeout, TimeoutError):
                pass
            return frames
        finally:
            f.close()
            sock.close()


def by_type(frames, kind):
    return [x for x in frames if x.get("type") == kind]


class MockCase(unittest.TestCase):
    ENVS = [{}]  # one dict of environment variables per mock hub, on PORTS in order

    @classmethod
    def setUpClass(cls):
        cls.hubs = []
        explicit_ports = bool(os.environ.get("MOCK_MESH_TEST_PORTS"))
        ports = PORTS if (explicit_ports or len(cls.ENVS) > 1) else [0]
        for port, env in zip(ports, cls.ENVS):
            hub = Mock(port, **env)
            cls.addClassCleanup(hub.stop)
            cls.hubs.append(hub)
        cls.hub = cls.hubs[0]


class DefaultTests(MockCase):
    """No variables: nothing of the mesh anywhere (other UI tests and screenshots depend on it)."""

    def test_health_and_endpoints(self):
        health = self.hub.get("/api/v1/health")
        uuid.UUID(health["hub_id"])  # random each run
        self.assertNotIn("hub_name", health)
        self.assertNotIn("mesh", health)
        self.assertNotIn("hub_name", self.hub.get("/api/v1/endpoints"))

    def test_machines_sessions_interactions(self):
        machines = self.hub.get("/api/v1/machines")["machines"]
        self.assertEqual([m["id"] for m in machines], ["server", "macbook", "studio", "nas"])
        for m in machines:
            for k in MESH_KEYS:
                self.assertNotIn(k, m)
        self.assertEqual(machines[0]["name"], "服务器")
        self.assertIn("studio", {s["machine_id"] for s in self.hub.get("/api/v1/sessions")["sessions"]})
        self.assertIn("studio", {x["machine_id"] for x in self.hub.get("/api/v1/interactions")["interactions"]})

    def test_hello_and_pushes(self):
        frames = self.hub.ws()
        hello = frames[0]
        self.assertEqual(hello["type"], "hello")
        self.assertNotIn("hub_name", hello)
        self.assertNotIn("mesh", hello)
        machines = by_type(frames, "machines")[0]["machines"]
        self.assertEqual(len(machines), 4)
        for m in machines:
            for k in MESH_KEYS:
                self.assertNotIn(k, m)

    def test_mock_mesh(self):
        state = self.hub.get("/mock/mesh")
        self.assertIsNone(state["hub_name"])
        self.assertEqual((state["peers"], state["owners"]), ([], {}))


class SingleHubTests(MockCase):
    """MOCK_HUB_NAME alone: a hub with no peers, its machines all its own."""
    ENVS = [{"MOCK_HUB_ID": "hub-a", "MOCK_HUB_NAME": "家里"}]

    def test_health_and_endpoints(self):
        health = self.hub.get("/api/v1/health")
        self.assertEqual((health["hub_id"], health["hub_name"]), ("hub-a", "家里"))
        self.assertNotIn("mesh", health)  # the unauthenticated health never has it
        endpoints = self.hub.get("/api/v1/endpoints")
        self.assertEqual((endpoints["hub_id"], endpoints["hub_name"]), ("hub-a", "家里"))

    def test_hello_lists_only_itself(self):
        hello = self.hub.ws()[0]
        self.assertEqual(hello["hub_name"], "家里")
        self.assertEqual(hello["mesh"], {"hubs": [{
            "hub_id": "hub-a", "name": "家里", "online": True, "self": True,
            "endpoints": [f"http://{LOOPBACK}:{self.hub.port}"], "tls_port": 0, "fp": ""}]})

    def test_machines(self):
        machines = {m["id"]: m for m in self.hub.get("/api/v1/machines")["machines"]}
        self.assertEqual(set(machines), {"server", "macbook", "studio", "nas"})
        for m in machines.values():
            self.assertEqual((m["hub_id"], m["hub_name"]), ("hub-a", "家里"))
            uuid.UUID(m["machine_uid"])
            self.assertEqual(m["route"]["hops"], 0)
        self.assertEqual(machines["server"]["route"]["via"], "local")
        self.assertEqual(machines["macbook"]["route"]["via"], "ssh")
        self.assertIsInstance(machines["macbook"]["route"]["rtt_ms"], int)
        self.assertNotIn("rtt_ms", machines["nas"]["route"])  # offline: not measured
        self.assertEqual(machines["server"]["name"], "服务器")


class StandaloneFilterTests(MockCase):
    """MOCK_MACHINE_NAMES and MOCK_MACHINES_KEEP without MOCK_HUB_NAME: renamed and fewer machines, no mesh fields."""
    ENVS = [{"MOCK_MACHINE_NAMES": json.dumps(NAMES, ensure_ascii=False), "MOCK_MACHINES_KEEP": "server, macbook"}]

    def test_machines(self):
        machines = self.hub.get("/api/v1/machines")["machines"]
        self.assertEqual([(m["id"], m["name"]) for m in machines], [("server", "工作服务器"), ("macbook", "工作 MacBook")])
        for m in machines:
            for k in MESH_KEYS:
                self.assertNotIn(k, m)
        self.assertNotIn("hub_name", self.hub.get("/api/v1/health"))
        default = self.hub.get("/api/v1/metrics")["machines"]
        work = self.hub.get("/api/v1/metrics?manager=m-3fa21c")["machines"]
        self.assertEqual([m["machine_id"] for m in default], ["server"])
        self.assertEqual([m["machine_id"] for m in work], ["macbook"])

    def test_sessions_and_interactions(self):
        sessions = self.hub.get("/api/v1/sessions")["sessions"]
        self.assertTrue(sessions)
        self.assertLessEqual({s["machine_id"] for s in sessions}, {"server", "macbook"})
        interactions = self.hub.get("/api/v1/interactions")["interactions"]
        self.assertTrue(interactions)
        self.assertLessEqual({x["machine_id"] for x in interactions}, {"server", "macbook"})
        history = self.hub.get("/api/v1/interactions/history")["interactions"]
        self.assertLessEqual({x["machine_id"] for x in history}, {"server", "macbook"})

    def test_pushes(self):
        frames = self.hub.ws()
        self.assertNotIn("mesh", frames[0])
        self.assertEqual([m["name"] for m in by_type(frames, "machines")[0]["machines"]], ["工作服务器", "工作 MacBook"])
        self.assertEqual({x["machine_id"] for x in by_type(frames, "sessions")}, {"server", "macbook"})
        pushed = by_type(frames, "interaction")
        self.assertTrue(pushed)
        self.assertLessEqual({x["interaction"]["machine_id"] for x in pushed}, {"server", "macbook"})


def group_env(me, name, peer, peer_name, peer_port, owner):
    return {"MOCK_HUB_ID": me, "MOCK_HUB_NAME": name,
            "MOCK_MESH_PEERS": json.dumps([{"hub_id": peer, "name": peer_name,
                                            "endpoints": [f"http://{LOOPBACK}:{peer_port}"]}], ensure_ascii=False),
            "MOCK_MACHINE_OWNER": json.dumps(owner), "MOCK_MACHINES_KEEP": "server,macbook",
            "MOCK_MACHINE_NAMES": json.dumps(NAMES, ensure_ascii=False)}


class GroupTests(MockCase):
    """Two hubs of one group (B and C peers of each other): B owns the server, C the MacBook."""

    @classmethod
    def setUpClass(cls):
        ports = PORTS if os.environ.get("MOCK_MESH_TEST_PORTS") else free_ports(2)
        cls.ENVS = [group_env("hub-b", "公司", "hub-c", "公司 2", ports[1], {"macbook": "hub-c"}),
                    group_env("hub-c", "公司 2", "hub-b", "公司", ports[0], {"server": "hub-b"})]
        cls.hubs = []
        for port, env in zip(ports, cls.ENVS):
            hub = Mock(port, **env)
            cls.addClassCleanup(hub.stop)
            cls.hubs.append(hub)
        cls.hub = cls.hubs[0]

    def test_health(self):
        health = self.hubs[0].get("/api/v1/health")
        self.assertEqual((health["hub_id"], health["hub_name"]), ("hub-b", "公司"))
        self.assertNotIn("mesh", health)

    def test_hello_mesh(self):
        hello = self.hubs[0].ws()[0]
        self.assertEqual((hello["hub_id"], hello["hub_name"]), ("hub-b", "公司"))
        self.assertEqual(hello["mesh"]["hubs"], [
            {"hub_id": "hub-b", "name": "公司", "online": True, "self": True,
             "endpoints": [f"http://{LOOPBACK}:{self.hubs[0].port}"], "tls_port": 0, "fp": ""},
            {"hub_id": "hub-c", "name": "公司 2", "online": True, "self": False,
             "endpoints": [f"http://{LOOPBACK}:{self.hubs[1].port}"], "tls_port": 0, "fp": ""}])

    def test_machines_and_routes(self):
        for machines in (self.hubs[0].get("/api/v1/machines")["machines"],
                         by_type(self.hubs[0].ws(), "machines")[0]["machines"]):
            got = {m["id"]: m for m in machines}
            self.assertEqual(list(got), ["server", "macbook"])
            self.assertEqual((got["server"]["hub_id"], got["server"]["hub_name"], got["server"]["name"]),
                             ("hub-b", "公司", "工作服务器"))
            self.assertEqual({k: v for k, v in got["server"]["route"].items() if k != "rtt_ms"}, {"via": "local", "hops": 0})
            self.assertEqual((got["macbook"]["hub_id"], got["macbook"]["hub_name"]), ("hub-c", "公司 2"))
            self.assertEqual({k: v for k, v in got["macbook"]["route"].items() if k != "rtt_ms"}, {"via": "peer", "hops": 1})
            for m in got.values():
                self.assertIsInstance(m["route"]["rtt_ms"], int)

    def test_both_hubs_list_the_same_computers(self):
        b = {m["id"]: m for m in self.hubs[0].get("/api/v1/machines")["machines"]}
        c = {m["id"]: m for m in self.hubs[1].get("/api/v1/machines")["machines"]}
        self.assertEqual(list(b), list(c))
        for mid in b:
            self.assertEqual((b[mid]["machine_uid"], b[mid]["hub_id"], b[mid]["name"]),
                             (c[mid]["machine_uid"], c[mid]["hub_id"], c[mid]["name"]))
        self.assertEqual((c["macbook"]["route"]["via"], c["macbook"]["route"]["hops"]), ("ssh", 0))
        self.assertEqual((c["server"]["route"]["via"], c["server"]["route"]["hops"]), ("peer", 1))

    def test_keep_filters_sessions_and_interactions(self):
        keep = {"server", "macbook"}
        self.assertLessEqual({s["machine_id"] for s in self.hubs[0].get("/api/v1/sessions")["sessions"]}, keep)
        self.assertLessEqual({x["machine_id"] for x in self.hubs[0].get("/api/v1/interactions")["interactions"]}, keep)
        frames = self.hubs[0].ws()
        self.assertEqual({x["machine_id"] for x in by_type(frames, "sessions")}, keep)
        self.assertLessEqual({x["interaction"]["machine_id"] for x in by_type(frames, "interaction")}, keep)

    def test_mock_mesh_changes_peers(self):
        hub = self.hubs[0]
        before = hub.get("/mock/mesh")
        self.assertEqual((before["hub_id"], before["hub_name"], before["owners"]), ("hub-b", "公司", {"macbook": "hub-c"}))
        self.assertEqual([p["hub_id"] for p in before["peers"]], ["hub-c"])
        try:
            more = json.dumps(before["peers"] + [{"hub_id": "hub-d", "online": False}])
            state = hub.get("/mock/mesh?peers=" + quote(more))
            self.assertEqual([p["hub_id"] for p in state["peers"]], ["hub-c", "hub-d"])
            self.assertEqual(state["peers"][1], {"hub_id": "hub-d", "name": "hub-d", "online": False, "self": False,
                                                 "endpoints": [], "tls_port": 0, "fp": ""})
            self.assertEqual([h["hub_id"] for h in hub.ws()[0]["mesh"]["hubs"]], ["hub-b", "hub-c", "hub-d"])
            for bad in ("{}", "[1]", '[{"hub_id":"hub-b"}]', "not json"):
                status, body = hub.get_status("/mock/mesh?peers=" + quote(bad))
                self.assertEqual(status, 400, bad)
                self.assertIn("error", body)
            # The MacBook's owner leaves the group: the MacBook and its sessions go with it.
            hub.get("/mock/mesh?peers=" + quote("[]"))
            self.assertEqual([m["id"] for m in hub.get("/api/v1/machines")["machines"]], ["server"])
            self.assertEqual({s["machine_id"] for s in hub.get("/api/v1/sessions")["sessions"]}, {"server"})
        finally:
            hub.get("/mock/mesh?peers=" + quote(json.dumps(before["peers"])))
        self.assertEqual(hub.get("/mock/mesh"), before)


class ConfigErrorTests(unittest.TestCase):
    def test_owner_must_be_a_peer(self):
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        env = dict(clean, PORT="0", MOCK_HUB_NAME="公司", MOCK_MACHINE_OWNER='{"macbook":"hub-x"}')
        run = subprocess.run([sys.executable, "-I", str(MOCK)], env=env, capture_output=True, text=True,
                             encoding="utf-8", errors="replace", timeout=30)
        self.assertNotEqual(run.returncode, 0)
        self.assertIn("MOCK_MACHINE_OWNER", run.stderr)


class MemberForwardTests(unittest.TestCase):
    """Member mock relays HTTP and WebSocket to center even while center rejects direct client access (#19592)."""

    @classmethod
    def setUpClass(cls):
        c_port, m_port = free_ports(2)
        cls.center = Mock(c_port, MOCK_HUB_ID="hub-center", MOCK_HUB_NAME="中心", MOCK_MESH_CENTER="hub-center",
                          MOCK_PAIR_TOKEN="jp_pair_via_test",
                          MOCK_MESH_PEERS=json.dumps([{"hub_id": "hub-member", "name": "成员",
                                                       "endpoints": [f"http://{LOOPBACK}:{m_port}"]}]))
        cls.addClassCleanup(cls.center.stop)
        cls.member = Mock(m_port, MOCK_HUB_ID="hub-member", MOCK_HUB_NAME="成员", MOCK_MESH_CENTER="hub-center",
                          MOCK_MESH_FORWARD=f"http://{LOOPBACK}:{c_port}",
                          MOCK_MESH_PEERS=json.dumps([{"hub_id": "hub-center", "name": "中心", "center": True,
                                                       "endpoints": [f"http://{LOOPBACK}:{c_port}"]}]))
        cls.addClassCleanup(cls.member.stop)

    def test_member_health_and_forwarding_while_center_is_down(self):
        center_health = self.center.get("/api/v1/health")
        self.assertEqual(center_health["hub_id"], "hub-center")
        self.assertNotIn("center", center_health)
        member_health = self.member.get("/api/v1/health")
        self.assertEqual(member_health["hub_id"], "hub-member")
        self.assertEqual(member_health["center"], {"hub_id": "hub-center"})

        self.center.get("/mock/down?s=60")
        try:
            with self.assertRaises((URLError, OSError)):
                self.center.get("/api/v1/health")
            # Member answers its own health and relays token exchange + authenticated WS to center.
            self.assertEqual(self.member.get("/api/v1/health")["center"], {"hub_id": "hub-center"})
            traded = self.member.post(
                "/api/v1/auth/tokens",
                {"name": "Phone", "kind": "phone"},
                headers={"Authorization": "Bearer jp_pair_via_test"},
            )
            self.assertEqual(traded["role"], "full")
            self.assertTrue(traded["token"].startswith("jd_mock_"))
            # Forwarded WS reaches center and returns center's hello with mesh.hubs.
            sock = socket.create_connection((LOOPBACK, self.member.port), timeout=REQUEST_TIMEOUT_SECONDS)
            key = base64.b64encode(os.urandom(16)).decode()
            sock.sendall((f"GET /api/v1/ws HTTP/1.1\r\nHost: {LOOPBACK}:{self.member.port}\r\n"
                          f"Authorization: Bearer {traded['token']}\r\nUpgrade: websocket\r\n"
                          f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
            f = sock.makefile("rb")
            try:
                self.assertIn(b" 101 ", f.readline())
                while f.readline() not in (b"\r\n", b""):
                    pass
                head = f.read(2)
                length = head[1] & 0x7F
                if length == 126:
                    length = int.from_bytes(f.read(2), "big")
                elif length == 127:
                    length = int.from_bytes(f.read(8), "big")
                hello = json.loads(f.read(length))
            finally:
                f.close()
                sock.close()
            self.assertEqual(hello["type"], "hello")
            self.assertEqual(hello["hub_id"], "hub-center")
            self.assertEqual([h["hub_id"] for h in hello["mesh"]["hubs"]], ["hub-center", "hub-member"])
            self.assertIs(hello["mesh"]["hubs"][0]["center"], True)
        finally:
            self.center.get("/mock/down?s=0")


class MemberForwardWriteTests(unittest.TestCase):
    """Member mock relays every write method, not only POST, to the center (#19592): the pairing engine step saves
    with PUT, and a real member hub forwards every /api/* request (TestCenterMemberForwardsEverything)."""

    @classmethod
    def setUpClass(cls):
        cls.center = Mock(0, MOCK_HUB_ID="hub-center", MOCK_HUB_NAME="Center", MOCK_MESH_CENTER="hub-center",
                          MOCK_MACHINE_NAMES=json.dumps({"server": "Center server"}))
        cls.addClassCleanup(cls.center.stop)
        cls.member = Mock(0, MOCK_HUB_ID="hub-member", MOCK_HUB_NAME="Member", MOCK_MESH_CENTER="hub-center",
                          MOCK_MESH_FORWARD=cls.center.base)
        cls.addClassCleanup(cls.member.stop)

    def send(self, method, path, body=None):
        return self.member.request_status(method, path, body or {})

    def test_put_delete_and_patch_reach_the_center_while_center_is_down(self):
        self.center.get("/mock/down?s=60")
        try:
            status, machine = self.send("PUT", "/api/v1/machines/server/engine", {"engine": "orca"})
            self.assertEqual(status, 200)
            self.assertEqual((machine["name"], machine["engine"]), ("Center server", "orca"))
            for method in ("DELETE", "PATCH"):
                self.send(method, "/api/v1/forward-probe")
            hits = self.member.get("/mock/hits")["hits"]
            for key in ("PUT /api/v1/machines/server/engine", "DELETE /api/v1/forward-probe",
                        "PATCH /api/v1/forward-probe"):
                self.assertEqual(hits.get(key), 1, f"{key} was not forwarded: {hits}")
        finally:
            self.center.get("/mock/down?s=0")
        server = next(m for m in self.center.get("/api/v1/machines")["machines"] if m["id"] == "server")
        self.assertEqual(server["engine"], "orca", "the engine was saved on the member, not on the center")


class MockHarnessTests(unittest.TestCase):
    """Deterministic unit tests for the shared Mock startup and loopback HTTP harness (no cold-startup races)."""

    def test_parse_listen_port_and_read_log_guard(self):
        self.assertEqual(_parse_listen_port("booting\nmock hub on 127.0.0.1:43210\nready\n"), 43210)
        self.assertIsNone(_parse_listen_port("mock hub on 127.0.0.1:abc\n"))
        self.assertIsNone(_parse_listen_port(""))

        with tempfile.TemporaryDirectory() as tmp:
            missing = Path(tmp) / "missing.log"
            self.assertEqual(_read_log(missing, tail=2000), "")
            log_path = Path(tmp) / "hub.log"
            log_path.write_text("0123456789", encoding="utf-8")
            self.assertEqual(_read_log(log_path, tail=4), "6789")

    def test_wait_for_ready_reports_early_exit_timeout_and_probes_loopback(self):
        with tempfile.TemporaryDirectory() as tmp:
            log_path = Path(tmp) / "hub.log"

            # Early exit includes exit code and log tail.
            log_path.write_text("mock hub bind error\n", encoding="utf-8")

            class ExitedProcess:
                def poll(self):
                    return 2

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(ExitedProcess(), log_path, port=None, timeout=5, sleep=lambda _: None)
            self.assertIn("code 2", str(err.exception))
            self.assertIn("bind error", str(err.exception))

            # Timeout reports diagnostic log tail using a fake monotonic clock.
            log_path.write_text("still initializing\n", encoding="utf-8")
            now = [100.0]

            class RunningProcess:
                def poll(self):
                    return None

            def advance(seconds):
                now[0] += seconds

            with self.assertRaises(RuntimeError) as err:
                _wait_for_ready(RunningProcess(), log_path, port=None, timeout=2,
                                monotonic=lambda: now[0], sleep=advance)
            self.assertIn("did not answer in 2 s", str(err.exception))
            self.assertIn("still initializing", str(err.exception))

            # Ephemeral mode parses the listen line and retries URLError / HTTPError (closing error bodies).
            log_path.write_text("", encoding="utf-8")
            now[0] = 0.0
            seen = []
            err_body = io.BytesIO(b"starting")

            class FakeResponse:
                def __enter__(self):
                    return self

                def __exit__(self, *exc):
                    return False

            class FakeOpener:
                def open(self, request, timeout=None):
                    seen.append((request.full_url, timeout))
                    if len(seen) == 1:
                        raise URLError("not listening yet")
                    if len(seen) == 2:
                        raise HTTPError(request.full_url, 503, "Service Unavailable", {}, err_body)
                    return FakeResponse()

            def write_listen_and_advance(seconds):
                now[0] += seconds
                if not log_path.read_text(encoding="utf-8"):
                    log_path.write_text("mock hub on 127.0.0.1:24681\n", encoding="utf-8")

            port, base = _wait_for_ready(
                RunningProcess(),
                log_path,
                port=None,
                timeout=30,
                opener=FakeOpener(),
                monotonic=lambda: now[0],
                sleep=write_listen_and_advance,
            )
            self.assertEqual((port, base), (24681, f"http://{LOOPBACK}:24681"))
            self.assertTrue(err_body.closed)
            self.assertEqual([url for url, _ in seen], [f"http://{LOOPBACK}:24681/api/v1/health"] * 3)

            # Explicit port mode probes /api/v1/health directly without waiting for a listen line.
            explicit_seen = []

            class ExplicitOpener:
                def open(self, request, timeout=None):
                    explicit_seen.append(request.full_url)
                    return FakeResponse()

            port, base = _wait_for_ready(
                RunningProcess(),
                log_path,
                port=24682,
                timeout=30,
                opener=ExplicitOpener(),
                monotonic=lambda: 0.0,
                sleep=lambda _: None,
            )
            self.assertEqual((port, base), (24682, f"http://{LOOPBACK}:24682"))
            self.assertEqual(explicit_seen, [f"http://{LOOPBACK}:24682/api/v1/health"])

    def test_mock_init_uses_isolated_unbuffered_python_and_cleans_up_on_failure(self):
        captured = {}
        stopped = []

        class FakeProcess:
            returncode = 0

        fake_process = FakeProcess()

        def fake_popen(cmd, env=None, stdout=None, stderr=None):
            captured["cmd"] = cmd
            captured["env"] = dict(env)
            captured["log_path"] = stdout.name
            return fake_process

        with patch.dict(os.environ, {"MOCK_LEAKED": "1"}, clear=False), \
             patch.object(subprocess, "Popen", side_effect=fake_popen), \
             patch.object(sys.modules[__name__], "_wait_for_ready", side_effect=RuntimeError("boom")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append((proc, timeout))):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                Mock(0, MOCK_DESKTOPS="1")

        self.assertEqual(captured["cmd"], [sys.executable, "-I", "-u", str(MOCK)])
        self.assertEqual(captured["env"].get("PORT"), "0")
        self.assertEqual(captured["env"].get("MOCK_DESKTOPS"), "1")
        self.assertNotIn("MOCK_LEAKED", captured["env"])
        self.assertEqual(stopped, [(fake_process, STOP_TIMEOUT_SECONDS)])
        self.assertFalse(Path(captured["log_path"]).exists())

    def test_mock_init_cleans_up_log_when_popen_raises(self):
        created_logs = []
        stopped = []
        real_named_temp = tempfile.NamedTemporaryFile

        def record_temp(*args, **kwargs):
            handle = real_named_temp(*args, **kwargs)
            created_logs.append(handle)
            return handle

        with patch.object(tempfile, "NamedTemporaryFile", side_effect=record_temp), \
             patch.object(subprocess, "Popen", side_effect=OSError("spawn failed")), \
             patch.object(mock_process, "stop", side_effect=lambda proc, timeout=5: stopped.append(proc)):
            with self.assertRaisesRegex(OSError, "spawn failed"):
                Mock(0)

        self.assertEqual(len(created_logs), 1)
        self.assertTrue(created_logs[0].closed)
        self.assertFalse(Path(created_logs[0].name).exists())
        self.assertEqual(stopped, [])

    def test_opener_bypasses_proxy_and_request_helpers_close_http_error(self):
        with patch.dict(
            os.environ,
            {"HTTP_PROXY": "http://127.0.0.1:9", "http_proxy": "http://127.0.0.1:9"},
            clear=False,
        ):
            fresh_opener = build_opener(ProxyHandler({}))

        for candidate in (OPENER, fresh_opener):
            for handler in candidate.handlers:
                if isinstance(handler, ProxyHandler):
                    self.assertFalse(handler.proxies)
            self.assertFalse(any(getattr(h, "proxies", None) for h in candidate.handlers))

        calls = []
        body = io.BytesIO(b'{"error": "bad request"}')
        err = HTTPError(f"http://{LOOPBACK}:1/api/v1/health", 400, "Bad Request", {}, body)

        def fake_open(request, timeout=None):
            calls.append((request.get_method(), request.full_url, timeout))
            raise err

        with patch.object(OPENER, "open", side_effect=fake_open):
            with self.assertRaises(HTTPError):
                _request_json(f"http://{LOOPBACK}:1/api/v1/health")

        self.assertTrue(body.closed)
        self.assertEqual(calls, [("GET", f"http://{LOOPBACK}:1/api/v1/health", REQUEST_TIMEOUT_SECONDS)])

        status_body = io.BytesIO(b'{"error": "forbidden"}')
        status_err = HTTPError(f"http://{LOOPBACK}:1/mock/desktops", 403, "Forbidden", {}, status_body)
        with patch.object(OPENER, "open", side_effect=status_err):
            code, payload = _request_status(f"http://{LOOPBACK}:1/mock/desktops")
        self.assertTrue(status_body.closed)
        self.assertEqual((code, payload), (403, {"error": "forbidden"}))


if __name__ == "__main__":
    unittest.main()
