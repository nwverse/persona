#!/usr/bin/env python3
"""The home space mock (scripts/mock/home_terminal_mock.py, #24421): the listing marks each computer's home space and
the host that keeps it, POST {home} makes the space on first use and reuses or adds a shell as the hub does, the requests
it refuses, the older hub and the older nodes, the prompt in the home folder under control, and /mock/reset.

    python3 -B -m unittest scripts/mock/test_home_terminal_mock.py
"""
import base64
import importlib
import json
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_domains  # noqa: E402


class Handler:
    def __init__(self, path):
        self.path, self.sent = path, []

    def send_json(self, obj, status=200, headers=None):
        self.sent.append((status, obj))


class Socket:
    def __init__(self):
        self.connection, self.out = object(), []

    def send(self, obj):
        self.out.append(obj)


def herdr():
    return {"kind": "herdr", "stream": True, "control": True, "new_tab": True,
            "workspaces": [{"id": "w1", "label": "persona", "number": 1}],
            "tabs": [{"id": "w1:t1", "workspace_id": "w1", "label": "shell", "number": 1}],
            "panes": [{"pane": "w1:p1", "terminal": "pane:w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "title": "zsh"}]}


def mount(mode, env=None):
    """The domain on a made-up hub: a server with herdr, a MacBook that is offline, a Studio with no terminal host."""
    machines = [{"id": "server", "online": True, "home": "/home/me"}, {"id": "macbook", "online": False, "home": "/Users/me"},
                {"id": "studio", "online": True, "home": "/Users/me"}]
    namespace = {
        "MACHINES": machines,
        "TERMINAL_INPUT": [],
        "mock_panes": lambda mid: {"hosts": []} if mid == "studio" else {"hosts": [herdr()]},
        "machine_online": lambda mid: any(m["id"] == mid and m["online"] for m in machines),
        "_machine_home": lambda mid: next(m["home"] for m in machines if m["id"] == mid),
    }
    registry = mock_domains.Registry(namespace)
    switches = {"MOCK_HOME_TERMINAL": mode, "MOCK_TERMINAL_PANES": "1", "MOCK_TERMINAL_CONTROL": "1", **(env or {})}
    with patch.dict(os.environ, switches):
        module = importlib.reload(importlib.import_module("home_terminal_mock"))
        module.register(mock_domains.Domain(registry, "home_terminal_mock"))

    def call(method, path, body=None):
        h = Handler(path)
        with patch.dict(os.environ, switches):
            if not registry.http(h, method, path, json.dumps(body).encode() if body is not None else b""):
                return None
        return h.sent.pop()

    return registry, namespace, call, module


def home_of(listing):
    host = listing["hosts"][0]
    space = next((w for w in host["workspaces"] if w.get("role") == "home"), None)
    return host, space


class HomeTerminalMockTests(unittest.TestCase):
    def test_off_changes_nothing(self):
        registry, _, call, _ = mount("")
        self.assertIsNone(call("GET", "/api/v1/machines/server/panes"))
        self.assertEqual(registry.features(["terminal_panes"]), ["terminal_panes"])
        self.assertTrue(any(line.startswith("MOCK_HOME_TERMINAL=") for line in registry.help_lines))

    def test_the_space_is_made_on_the_first_shell_and_reused(self):
        registry, _, call, module = mount("1")
        self.assertIn("pane_home_space", registry.features([]))
        status, listing = call("GET", "/api/v1/machines/server/panes")
        host, space = home_of(listing)
        self.assertEqual((status, space), (200, None))  # no space yet, but the host says it keeps one
        self.assertTrue(host["abilities"]["home_space"])
        self.assertTrue(host["abilities"]["rename"])  # a node that reports abilities reports them all
        status, first = call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})
        self.assertEqual((status, first), (200, {"pane": "w9:p1", "terminal": "pane:w9:p1", "tab_id": "w9:t1"}))
        _, listing = call("GET", "/api/v1/machines/server/panes")
        _, space = home_of(listing)
        self.assertEqual((space["label"], space["cwd"]), ("~", "/home/me"))
        # reuse: the same shell; a new one without it, and reuse then gives the highest-numbered
        self.assertEqual(call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})[1]["terminal"], "pane:w9:p1")
        self.assertEqual(call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": False})[1]["terminal"], "pane:w9:p2")
        self.assertEqual(call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})[1]["terminal"], "pane:w9:p2")
        _, listing = call("GET", "/api/v1/machines/server/panes")
        host, _ = home_of(listing)
        home_tabs = [t for t in host["tabs"] if t["workspace_id"] == "w9"]
        self.assertEqual([(t["number"], t["label"]) for t in home_tabs], [(1, "shell"), (2, "shell")])
        self.assertEqual(len(module.snapshot()["requests"]), 4)

    def test_refusals(self):
        _, _, call, _ = mount("1")
        status, answer = call("POST", "/api/v1/machines/server/panes", {"home": True, "workspace_id": "w1"})
        self.assertEqual((status, answer["code"]), (400, "bad_request"))
        self.assertEqual(call("POST", "/api/v1/machines/server/panes", {"home": True, "new_space": True})[0], 400)
        self.assertEqual(call("POST", "/api/v1/machines/macbook/panes", {"home": True, "reuse": True})[0], 503)
        self.assertEqual(call("POST", "/api/v1/machines/studio/panes", {"home": True, "reuse": True})[0], 502)
        _, listing = call("GET", "/api/v1/machines/studio/panes")
        self.assertEqual(listing, {"hosts": []})  # no engine: nothing keeps a home space there
        # an ordinary "New terminal" is the hub's own
        self.assertIsNone(call("POST", "/api/v1/machines/server/panes", {"kind": "herdr", "workspace_id": "w1"}))

    def test_seeded_lists_shells_and_an_agent(self):
        _, _, call, _ = mount("seeded")
        _, listing = call("GET", "/api/v1/machines/server/panes")
        host, space = home_of(listing)
        self.assertIsNotNone(space)
        panes = [p for p in host["panes"] if p["workspace_id"] == "w9"]
        self.assertEqual([p.get("agent", "") for p in panes], ["", "", "claude"])
        # reuse takes the highest-numbered plain shell, never the Agent's tab
        self.assertEqual(call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})[1]["terminal"], "pane:w9:p2")

    def test_an_older_hub_and_older_nodes(self):
        registry, _, call, _ = mount("old")
        self.assertEqual(registry.features(["terminal_panes", "pane_home_space"]), ["terminal_panes"])
        self.assertIsNone(call("POST", "/api/v1/machines/server/panes", {"home": True}))
        registry, _, call, _ = mount("node_old")
        self.assertIn("pane_home_space", registry.features([]))
        _, listing = call("GET", "/api/v1/machines/server/panes")
        host, space = home_of(listing)
        self.assertEqual((space, "abilities" in host), (None, False))
        status, answer = call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})
        self.assertEqual((status, answer["code"]), (409, "node_outdated"))

    def test_a_home_shell_under_control_shows_the_home_prompt(self):
        registry, namespace, call, _ = mount("1")
        call("POST", "/api/v1/machines/server/panes", {"home": True, "reuse": True})
        ws = Socket()
        self.assertFalse(registry.ws_message(ws, {"type": "terminal_subscribe", "machine_id": "server", "session_id": "pane:w1:p1",
                                                  "control": {"cols": 80, "rows": 24}}))  # another shell: the hub's own
        self.assertTrue(registry.ws_message(ws, {"type": "terminal_subscribe", "machine_id": "server", "session_id": "pane:w9:p1",
                                                 "control": {"cols": 60, "rows": 20}}))
        frame, control = ws.out
        self.assertEqual((frame["type"], frame["cols"], frame["rows"]), ("terminal", 60, 20))
        self.assertIn("~\x1b[0m $ ", base64.b64decode(frame["data"]).decode())
        self.assertEqual(control["state"], "active")
        self.assertTrue(registry.ws_message(ws, {"type": "terminal_input", "machine_id": "server", "session_id": "pane:w9:p1", "text": "ls"}))
        self.assertIn("$ ls", base64.b64decode(ws.out[-1]["data"]).decode())
        self.assertEqual(namespace["TERMINAL_INPUT"][-1]["text"], "ls")
        self.assertFalse(registry.ws_message(ws, {"type": "terminal_input", "machine_id": "server", "session_id": "pane:w1:p1", "text": "x"}))
        self.assertTrue(registry.ws_message(ws, {"type": "terminal_unsubscribe", "machine_id": "server", "session_id": "pane:w9:p1"}))
        self.assertFalse(registry.ws_message(ws, {"type": "terminal_input", "machine_id": "server", "session_id": "pane:w9:p1", "text": "x"}))

    def test_reset_forgets_the_spaces(self):
        registry, _, call, module = mount("1")
        call("POST", "/api/v1/machines/server/panes", {"home": True})
        registry.reset()
        self.assertEqual(module.snapshot(), {"spaces": {}, "requests": []})
        registry, _, call, module = mount("seeded")
        call("POST", "/api/v1/machines/server/panes", {"home": True})
        registry.reset()
        self.assertEqual(len(module.snapshot()["spaces"]["server"]["tabs"]), 3)


if __name__ == "__main__":
    unittest.main()
