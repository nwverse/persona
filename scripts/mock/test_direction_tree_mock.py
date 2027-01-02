"""Tests mock_hub's GET /api/v1/assistant/directions/tree (#4352): the leaders' open to-dos, the secretary's group last;
and its `direction_sessions` (#11516, scripts/mock/direction_sessions_mock.py): the tree's live filed sessions, the
single read with every standing, the filing write and its Undo, and the switch for a hub without the routes."""
import gc
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener
import warnings

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))
import mock_process

MOCK_HUB = HERE / "mock_hub.py"
# Loopback requests must bypass any proxy configured in the environment.
OPENER = build_opener(ProxyHandler({}))
# Contended CI runners can stall for >30s under shard load; match test_todo_view_mock's 60s budget.
STARTUP_TIMEOUT_SECONDS = 60
STOP_TIMEOUT_SECONDS = 15
HEALTH_PROBE_TIMEOUT_SECONDS = 5
REQUEST_TIMEOUT_SECONDS = 15


def _read_log(log):
    name = getattr(log, "name", None)
    if isinstance(name, str) and name:
        try:
            return Path(name).read_text(encoding="utf-8", errors="replace")
        except OSError:
            return ""
    try:
        log.flush()
        log.seek(0)
        return log.read().decode("utf-8", errors="replace")
    except OSError:
        return ""


def start(env, *, startup_timeout=STARTUP_TIMEOUT_SECONDS, script=MOCK_HUB):
    # PORT=0 lets mock_hub bind an ephemeral loopback port directly instead of racing concurrent
    # CI shard suites over a pre-probed port. delete=False keeps the log readable by path on
    # Windows while the child writes it; stop() closes and removes it.
    log = tempfile.NamedTemporaryFile(prefix="direction-tree-mock-", suffix=".log", delete=False)
    process = None
    try:
        clean = {k: v for k, v in os.environ.items() if not k.startswith("MOCK_")}
        # -u: -I ignores PYTHONUNBUFFERED, so unbuffered stdio keeps port and error lines visible.
        process = subprocess.Popen(
            [sys.executable, "-I", "-u", str(script)],
            env=dict(clean, PORT="0", **env),
            stdout=log,
            stderr=log,
        )
        base = None
        last_err = None
        deadline = time.monotonic() + startup_timeout
        while time.monotonic() < deadline:
            code = process.poll()
            if code is not None:
                output = _read_log(log)[-2000:].strip()
                raise RuntimeError(f"mock hub exited before startup (code {code}): {output}")
            if base is None:
                match = re.search(r"^mock hub on 127\.0\.0\.1:(\d+)$", _read_log(log), re.M)
                if match:
                    base = f"http://127.0.0.1:{match.group(1)}"
            if base is not None:
                probe_floor = min(1.0, max(0.1, startup_timeout))
                remaining = max(probe_floor, min(HEALTH_PROBE_TIMEOUT_SECONDS, deadline - time.monotonic()))
                try:
                    with OPENER.open(base + "/api/v1/health", timeout=remaining):
                        return base, process, log
                except HTTPError as err:
                    last_err = f"HTTP {err.code}"
                    err.close()
                except (URLError, TimeoutError, OSError) as err:
                    last_err = repr(err)
            sleep_for = min(0.1, deadline - time.monotonic())
            if sleep_for > 0:
                time.sleep(sleep_for)
        code = process.poll()
        output = _read_log(log)[-2000:].strip()
        if code is not None:
            raise RuntimeError(f"mock hub exited before startup (code {code}): {output}")
        detail = f" (last probe error: {last_err})" if last_err else ""
        raise RuntimeError(f"mock hub start timed out after {startup_timeout}s{detail}: {output}")
    except BaseException:
        stop(process, log)
        raise


def stop(process, log):
    try:
        if process is not None:
            mock_process.stop(process, timeout=STOP_TIMEOUT_SECONDS)
    finally:
        if log is not None:
            log.close()
            name = getattr(log, "name", None)
            if isinstance(name, str) and name:
                mock_process.remove_log(name)


def get(base, path):
    req = Request(base + path, headers={"Authorization": "Bearer mock"})
    with OPENER.open(req, timeout=REQUEST_TIMEOUT_SECONDS) as response:
        return json.load(response)


def put(base, path, body, lang=""):
    headers = {"Authorization": "Bearer mock", "Content-Type": "application/json"}
    if lang:
        headers["Accept-Language"] = lang
    req = Request(base + path, data=json.dumps(body).encode(), headers=headers, method="PUT")
    try:
        with OPENER.open(req, timeout=REQUEST_TIMEOUT_SECONDS) as response:
            return response.status, json.load(response)
    except HTTPError as e:
        with e:
            return e.code, json.load(e)


def post(base, path):
    req = Request(base + path, data=b"{}", method="POST",
                  headers={"Authorization": "Bearer mock", "Content-Type": "application/json"})
    with OPENER.open(req, timeout=REQUEST_TIMEOUT_SECONDS) as response:
        return json.load(response)


def file_path(machine, session):
    return f"/api/v1/assistant/sessions/{machine}/{session}/direction"


RECIPE = "a1f3c2d4-0000-4000-8000-000000000007"  # stopped on a connected computer, no to-do
WIDGET = "a1f3c2d4-0000-4000-8000-000000000001"  # an Agent of a to-do the first leader supervises


class DirectionTreeMockTests(unittest.TestCase):
    def test_leaders_tasks_states_and_secretary(self):
        base, process, log = start({"MOCK_LEADERS": "1"})
        self.addCleanup(stop, process, log)
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        leaders = [d["id"] for d in get(base, "/api/v1/assistant/leaders")["leaders"]]
        self.assertEqual([d["id"] for d in tree[:-1]], leaders)
        secretary = tree[-1]
        self.assertTrue(secretary["secretary"])
        self.assertEqual(secretary["name"], "")
        self.assertEqual(secretary["id"], get(base, "/api/v1/assistant")["main"])
        self.assertTrue(secretary["tasks"])
        states = {t["state"] for d in tree for t in d["tasks"]}
        self.assertEqual(states, {"needs_you", "review", "stuck", "working", "planned"})
        order = {"needs_you": 0, "review": 1, "stuck": 2, "working": 3, "planned": 4}
        for d in tree:
            ranks = [order[t["state"]] for t in d["tasks"]]
            self.assertEqual(ranks, sorted(ranks))
            for k in ("working", "needs_you", "stuck", "review", "planned"):
                self.assertEqual(d["counts"][k], sum(1 for t in d["tasks"] if t["state"] == k))
            # running (#6626): an Agent under the direction at work, at any depth, not the working count
            def at_work(agents):
                return any(a["state"] == "working" or at_work(a["children"]) for a in agents)
            self.assertIs(d["running"], any(at_work(t["agents"]) for t in d["tasks"]))
        # a spawned agent sits under the agent it came from, once
        weather = next(t for d in tree for t in d["tasks"] if t["id"] == "todo_weather")
        flat = [a["session_id"] for a in weather["agents"]] + [c["session_id"] for a in weather["agents"] for c in a["children"]]
        self.assertEqual(len(flat), len(set(flat)))
        self.assertTrue(any(a["children"] for a in weather["agents"]))
        # every open to-do is in exactly one group; done ones in none
        todos = get(base, "/api/v1/todos")["todos"]
        listed = [t["id"] for d in tree for t in d["tasks"]]
        self.assertEqual(sorted(listed), sorted(t["id"] for t in todos if not t.get("done_at")))

    def test_without_leaders_only_the_secretary(self):
        base, process, log = start({"MOCK_LEADERS": "0"})
        self.addCleanup(stop, process, log)
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertEqual(len(tree), 1)
        self.assertTrue(tree[0]["secretary"])

    def test_outside_directions_fixture(self):
        base, process, log = start({"MOCK_OUTSIDE_DIRECTIONS": "1"})
        self.addCleanup(stop, process, log)
        conversation = "b2e4d6f8-0000-4000-8000-000000000002"
        bound = "dir_mock_bound_8236"
        targetless = "dir_mock_targetless_8236"
        order = [conversation, bound, targetless]

        assistant = get(base, "/api/v1/assistant")
        self.assertEqual(assistant["leaders"], order)
        self.assertFalse({bound, targetless} & {c["session_id"] for c in assistant["conversations"]})

        leaders = get(base, "/api/v1/assistant/leaders")["leaders"]
        self.assertEqual([row["id"] for row in leaders], order)
        by_id = {row["id"]: row for row in leaders}
        for sid in (bound, targetless):
            self.assertIs(by_id[sid]["external"], True)
            self.assertEqual(by_id[sid]["title"], by_id[sid]["name"])
        self.assertEqual(by_id[bound]["machine_id"], "server")
        self.assertEqual(by_id[bound]["session_id"], "a1f3c2d4-0000-4000-8000-000000000004")
        self.assertNotIn("machine_id", by_id[targetless])
        self.assertNotIn("session_id", by_id[targetless])
        self.assertNotIn("external", by_id[conversation])

        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertEqual([row["id"] for row in tree[:-1]], order)
        self.assertTrue(tree[-1]["secretary"])
        by_id = {row["id"]: row for row in tree}
        self.assertEqual(by_id[bound]["machine_id"], "server")
        self.assertEqual(by_id[bound]["session_id"], "a1f3c2d4-0000-4000-8000-000000000004")
        self.assertNotIn("machine_id", by_id[targetless])
        self.assertNotIn("session_id", by_id[targetless])
        self.assertEqual(by_id[bound]["counts"],
                         {"working": 1, "needs_you": 2, "stuck": 0, "review": 0, "planned": 0})
        self.assertIs(by_id[bound]["running"], True)
        self.assertEqual(by_id[targetless]["counts"],
                         {"working": 0, "needs_you": 0, "stuck": 0, "review": 0, "planned": 0})
        self.assertIs(by_id[targetless]["running"], False)
        self.assertEqual(by_id[conversation]["counts"]["needs_you"], 1)
        self.assertIn("todo_orders", {task["id"] for task in tree[-1]["tasks"]})
        self.assertNotIn("todo_orders", {task["id"] for task in by_id[bound]["tasks"]})

        sessions = get(base, "/api/v1/sessions")["sessions"]
        target = next(s for s in sessions if s["session_id"] == "a1f3c2d4-0000-4000-8000-000000000004")
        self.assertEqual(target["state"], "idle", "the direction's running mark must not come from its target")

        get(base, "/mock/session_state?mid=macbook&sid=outside-running-0001&state=idle")
        changed_tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertFalse(next(row for row in changed_tree if row["id"] == bound)["running"])

        get(base, "/mock/reset")
        reset_tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertEqual([row["id"] for row in reset_tree[:-1]], order)
        self.assertTrue(next(row for row in reset_tree if row["id"] == bound)["running"],
                        "reset restores the synthetic running Agent too")
        task_ids = [task["id"] for row in reset_tree for task in row["tasks"]]
        self.assertEqual(len(task_ids), len(set(task_ids)))

    def test_an_older_hub_has_none_with_the_outside_fixture_too(self):
        base, process, log = start({"MOCK_LEGACY_HUB": "1", "MOCK_OUTSIDE_DIRECTIONS": "1"})
        self.addCleanup(stop, process, log)
        with self.assertRaises(HTTPError) as err:
            get(base, "/api/v1/assistant/directions/tree")
        with err.exception:
            self.assertEqual(err.exception.code, 404)

    def test_an_older_hub_has_none(self):
        base, process, log = start({"MOCK_LEGACY_HUB": "1"})
        self.addCleanup(stop, process, log)
        with self.assertRaises(HTTPError) as err:
            get(base, "/api/v1/assistant/directions/tree")
        with err.exception:
            self.assertEqual(err.exception.code, 404)


class DirectionSessionsMockTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        base, process, log = start({"MOCK_LEADERS": "1", "MOCK_DIRECTION_SESSIONS": "1"})
        cls._default_base = base
        cls.addClassCleanup(stop, process, log)

    def start(self, mode="1", **env):
        if mode == "1" and not env:
            get(self._default_base, "/mock/reset")
            return self._default_base
        base, process, log = start({"MOCK_LEADERS": "1", "MOCK_DIRECTION_SESSIONS": mode, **env})
        self.addCleanup(stop, process, log)
        return base

    def test_off_lists_no_feature_and_no_sessions(self):
        base, process, log = start({"MOCK_LEADERS": "1"})
        self.addCleanup(stop, process, log)
        self.assertNotIn("direction_sessions", get(base, "/api/v1/health").get("features") or [])
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertFalse(any("sessions" in d for d in tree))
        status, _ = put(base, file_path("macbook", RECIPE), {"direction": tree[0]["id"]})
        self.assertEqual(status, 404)

    def test_the_tree_lists_only_live_filed_sessions_and_the_read_every_standing(self):
        base = self.start()
        self.assertIn("direction_sessions", get(base, "/api/v1/health")["features"])
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        first = tree[0]
        live = first["sessions"]
        self.assertTrue(live)
        self.assertTrue(all(s["state"] in ("working", "needs_you") for s in live))
        self.assertEqual({s["source"] for s in live}, {"owner", "leader"})
        in_tasks = {a["session_id"] for t in first["tasks"] for a in t["agents"]}
        self.assertFalse(in_tasks & {s["session_id"] for s in live}, "an Agent of a to-do is not repeated")
        self.assertNotIn("sessions", tree[-1], "the secretary group lists none")
        read = get(base, "/api/v1/assistant/directions/" + first["id"])
        states = {s["state"] for s in read["sessions"]}
        for standing in ("computer_offline", "list_unknown", "not_listed", "computer_removed", "offline", "working",
                         "needs_you"):
            self.assertIn(standing, states)
        self.assertGreater(len(read["sessions"]), 5, "more than five, for Show All N")
        self.assertNotIn("sessions_unavailable", read)

    def test_a_move_and_its_undo_restore_what_was_there(self):
        base = self.start()
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        first, second = tree[0]["id"], tree[1]["id"]
        status, answer = put(base, file_path("macbook", RECIPE), {"direction": second})
        self.assertEqual((status, answer), (200, {"direction": second, "previous": first, "changed": True}))
        status, again = put(base, file_path("macbook", RECIPE), {"direction": second})
        self.assertEqual(again, {"direction": second, "previous": second, "changed": False}, "the same move again")
        status, undo = put(base, file_path("macbook", RECIPE), {"direction": first})
        self.assertEqual(undo["direction"], first)
        placed = {s["session_id"] for s in get(base, "/api/v1/assistant/directions/" + first)["sessions"]}
        self.assertIn(RECIPE, placed)
        # a first filing's Undo writes null: the placement before it (none) comes back
        chat = "b2e4d6f8-0000-4000-8000-000000000003"  # in no direction
        status, filed = put(base, file_path("server", chat), {"direction": second})
        self.assertEqual(filed["previous"], None)
        status, undone = put(base, file_path("server", chat), {"direction": None})
        self.assertEqual((status, undone["direction"], undone["changed"]), (200, None, True))
        self.assertNotIn(chat, {s["session_id"] for s in get(base, "/api/v1/assistant/directions/" + second)["sessions"]})

    def test_undo_of_a_first_filing_gives_back_what_its_leader_opened(self):
        base = self.start()
        first, second = [d["id"] for d in get(base, "/api/v1/assistant/directions/tree")["directions"][:2]]
        opened = "dirs0002-0000-4000-8000-000000000002"  # the first leader opened it; the owner never filed it

        def placed(direction):
            return {s["session_id"]: s["source"] for s in get(base, "/api/v1/assistant/directions/" + direction)["sessions"]}

        self.assertEqual(placed(first).get(opened), "leader")
        status, filed = put(base, file_path("studio", opened), {"direction": second})
        self.assertEqual((status, filed["previous"], filed["changed"]), (200, None, True))
        self.assertNotIn(opened, placed(first))
        self.assertEqual(placed(second).get(opened), "owner")
        status, undone = put(base, file_path("studio", opened), {"direction": filed["previous"]})
        self.assertEqual((status, undone["direction"]), (200, None))
        self.assertEqual(placed(first).get(opened), "leader", "back where its leader opened it")
        self.assertNotIn(opened, placed(second))

    def test_the_read_lists_in_the_hubs_order(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]
        read = get(base, "/api/v1/assistant/directions/" + first["id"])["sessions"]
        keys = [(s["machine_id"], s["session_id"]) for s in read]
        self.assertEqual(keys, sorted(keys), "by computer, then session id, as direction_sessions_read.go sorts")
        live = [(s["machine_id"], s["session_id"]) for s in first["sessions"]]
        self.assertEqual(live, sorted(live))

    def test_undo_puts_back_the_replaced_entry_with_its_title_and_time(self):
        base = self.start()
        first, second = [d["id"] for d in get(base, "/api/v1/assistant/directions/tree")["directions"][:2]]
        unlisted = "dirs0007-0000-4000-8000-000000000007"  # "Added 3 days ago": its computer does not list it

        def entry(direction):
            return next((s for s in get(base, "/api/v1/assistant/directions/" + direction)["sessions"]
                         if s["session_id"] == unlisted), None)

        was = entry(first)
        status, own = put(base, file_path("macbook", unlisted), {"direction": ""})
        self.assertEqual((status, own["previous"], own["changed"]), (200, first, True), "On Its Own needs no row")
        self.assertIsNone(entry(first))
        status, undone = put(base, file_path("macbook", unlisted), {"direction": own["previous"]})
        self.assertEqual((status, undone["direction"]), (200, first))
        back = entry(first)
        self.assertEqual((back["title"], back["at"], back["state"]), (was["title"], was["at"], was["state"]))
        status, refused = put(base, file_path("macbook", unlisted), {"direction": second})
        self.assertEqual((status, refused["code"]), (404, "session_not_found"), "into another one it needs its row")

    def test_a_null_write_is_decided_before_any_check(self):
        base = self.start()
        main = get(base, "/api/v1/assistant")["main"]
        status, out = put(base, file_path("server", main), {"direction": None})
        self.assertEqual((status, out), (200, {"direction": None, "previous": None, "changed": False}))

    def test_an_ended_direction_leaves_the_tree_and_its_read_says_so(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        get(base, "/mock/direction_sessions?ended=" + first)
        self.assertNotIn(first, [d["id"] for d in get(base, "/api/v1/assistant/directions/tree")["directions"]])
        self.assertNotIn(first, [d["id"] for d in get(base, "/api/v1/assistant/leaders")["leaders"]])
        self.assertIn("ended_at", get(base, "/api/v1/assistant/directions/" + first))
        get(base, "/mock/reset")
        self.assertIn(first, [d["id"] for d in get(base, "/api/v1/assistant/directions/tree")["directions"]])

    def test_on_its_own_needs_the_row_of_a_session_never_filed(self):
        base = self.start()
        status, body = put(base, file_path("macbook", "never-listed-0000"), {"direction": ""})
        self.assertEqual((status, body["code"]), (404, "session_not_found"))

    def test_an_ended_direction_refuses_new_filings_and_its_chat(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        get(base, "/mock/direction_sessions?ended=" + first)
        status, body = put(base, file_path("macbook", RECIPE), {"direction": first})
        self.assertEqual((status, body["code"]), (409, "direction_ended"))
        status, body = put(base, file_path("server", first), {"direction": ""})
        self.assertEqual((status, body["code"]), (409, "direction_leader_conversation"))

    def test_an_unpin_from_the_app_is_ended_until_pinned_again(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        self.assertEqual(post(base, f"/api/v1/assistant/directions/{first}/end"), {"ended": True})
        self.assertIn("ended_at", get(base, "/api/v1/assistant/directions/" + first))
        status, body = put(base, file_path("macbook", RECIPE), {"direction": first})
        self.assertEqual((status, body["code"]), (409, "direction_ended"))
        status, body = put(base, file_path("server", first), {"direction": ""})
        self.assertEqual((status, body["code"]), (409, "direction_leader_conversation"))
        post(base, f"/api/v1/assistant/directions/{first}/make")
        self.assertNotIn("ended_at", get(base, "/api/v1/assistant/directions/" + first))
        status, _ = put(base, file_path("macbook", RECIPE), {"direction": first})
        self.assertEqual(status, 200)

    def test_an_unlisted_session_needs_its_row_even_where_it_already_is(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        status, body = put(base, file_path("macbook", "dirs0007-0000-4000-8000-000000000007"), {"direction": first})
        self.assertEqual((status, body["code"]), (404, "session_not_found"))

    def test_a_second_null_write_keeps_what_undo_puts_back(self):
        base = self.start()
        key = "macbook/" + RECIPE
        before = get(base, "/mock/direction_sessions")["book"][key]
        status, first = put(base, file_path("macbook", RECIPE), {"direction": None})
        self.assertEqual((status, first["changed"]), (200, True))
        status, second = put(base, file_path("macbook", RECIPE), {"direction": None})
        self.assertEqual((status, second), (200, {"direction": None, "previous": None, "changed": False}))
        status, _ = put(base, file_path("macbook", RECIPE), {"direction": first["previous"]})  # the first one's Undo
        self.assertEqual(status, 200)
        self.assertEqual(get(base, "/mock/direction_sessions")["book"][key], before, "the same title and filing time")

    def test_the_background_supervisor_is_refused(self):
        base = self.start(MOCK_BACKGROUND_SUPERVISOR="1")
        status, body = put(base, file_path("server", "bgsv0000-0000-4000-8000-000000000001"), {"direction": ""})
        self.assertEqual((status, body["code"]), (409, "direction_background_supervisor"))

    def test_refusals_carry_the_hubs_own_sentence(self):
        base = self.start()
        get(base, "/mock/direction_sessions?refuse=direction_full")
        status, body = put(base, file_path("macbook", RECIPE), {"direction": ""})
        locale = Path(__file__).resolve().parents[2] / "server/internal/i18n/locales/en/assistant-direction_sessions.json"
        self.assertEqual(body["error"], json.loads(locale.read_text(encoding="utf-8"))["direction_full"].replace("{max}", "50"))

    def test_refusals_change_nothing_and_say_why_in_the_requests_language(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        status, refused = put(base, file_path("macbook", WIDGET), {"direction": first}, lang="ja")
        self.assertEqual((status, refused["code"]), (409, "direction_supervised_task"))
        self.assertRegex(refused["error"], r"[\u3040-\u30ff]")
        get(base, "/mock/direction_sessions?refuse=direction_full")
        status, full = put(base, file_path("macbook", RECIPE), {"direction": ""})
        self.assertEqual((status, full["code"]), (409, "direction_full"))
        status, ok = put(base, file_path("macbook", RECIPE), {"direction": ""})
        self.assertEqual(status, 200, "a refusal is for the next write only")

    def test_missing_routes_answer_404_without_their_codes(self):
        base = self.start("missing")
        self.assertIn("direction_sessions", get(base, "/api/v1/health")["features"])
        tree = get(base, "/api/v1/assistant/directions/tree")["directions"]
        self.assertFalse(any("sessions" in d for d in tree))
        status, body = put(base, file_path("macbook", RECIPE), {"direction": ""})
        self.assertEqual(status, 404)
        self.assertNotIn(body.get("code"), ("session_not_found", "machine_not_found", "direction_not_found"))

    def test_the_reads_failures(self):
        base = self.start()
        first = get(base, "/api/v1/assistant/directions/tree")["directions"][0]["id"]
        get(base, "/mock/direction_sessions?sessions_unavailable=1&ended=" + first)
        read = get(base, "/api/v1/assistant/directions/" + first)
        self.assertEqual((read["sessions"], read["sessions_unavailable"]), ([], True))
        self.assertIn("ended_at", read)
        get(base, "/mock/direction_sessions?read=fail")
        with self.assertRaises(HTTPError) as err:
            get(base, "/api/v1/assistant/directions/" + first)
        with err.exception:
            self.assertEqual(err.exception.code, 503)
        get(base, "/mock/reset")
        self.assertNotIn("sessions_unavailable", get(base, "/api/v1/assistant/directions/" + first))


class StartHarnessTests(unittest.TestCase):
    def test_start_cleans_up_process_and_log_on_early_exit(self):
        spawned = []
        opened = []
        real_popen = subprocess.Popen
        real_tmp = tempfile.NamedTemporaryFile

        def track_popen(*args, **kwargs):
            proc = real_popen(*args, **kwargs)
            spawned.append(proc)
            return proc

        def track_tmp(*args, **kwargs):
            handle = real_tmp(*args, **kwargs)
            opened.append(handle)
            return handle

        with tempfile.TemporaryDirectory() as tmpdir:
            script = Path(tmpdir) / "exit_early.py"
            script.write_text(
                "import sys\nprint('early exit diagnostic', file=sys.stderr, flush=True)\nsys.exit(2)\n",
                encoding="utf-8",
            )
            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", ResourceWarning)
                with mock.patch.object(subprocess, "Popen", side_effect=track_popen), \
                        mock.patch.object(tempfile, "NamedTemporaryFile", side_effect=track_tmp):
                    with self.assertRaises(RuntimeError) as err:
                        start({}, startup_timeout=5, script=script)
                self.assertIn("early exit diagnostic", str(err.exception))
                self.assertEqual(len(spawned), 1)
                self.assertEqual(spawned[0].poll(), 2)
                self.assertEqual(len(opened), 1)
                self.assertTrue(opened[0].closed)
                self.assertFalse(Path(opened[0].name).exists())
                spawned.clear()
                opened.clear()
                gc.collect()
            self.assertEqual([w for w in caught if issubclass(w.category, ResourceWarning)], [])

    def test_start_cleans_up_process_and_log_on_timeout(self):
        spawned = []
        opened = []
        real_popen = subprocess.Popen
        real_tmp = tempfile.NamedTemporaryFile

        def track_popen(*args, **kwargs):
            proc = real_popen(*args, **kwargs)
            spawned.append(proc)
            return proc

        def track_tmp(*args, **kwargs):
            handle = real_tmp(*args, **kwargs)
            opened.append(handle)
            return handle

        with tempfile.TemporaryDirectory() as tmpdir:
            script = Path(tmpdir) / "hang_startup.py"
            script.write_text(
                "import sys, time\nprint('slow boot diagnostic', file=sys.stderr, flush=True)\ntime.sleep(60)\n",
                encoding="utf-8",
            )
            real_monotonic = time.monotonic
            wall_start = real_monotonic()
            calls = 0

            def fake_monotonic():
                nonlocal calls
                calls += 1
                if calls == 1:
                    return 0.0
                if opened and "slow boot diagnostic" in _read_log(opened[0]):
                    return 100.0 + (real_monotonic() - wall_start)
                if real_monotonic() - wall_start >= 10.0:
                    return 100.0 + (real_monotonic() - wall_start)
                return 0.0

            with warnings.catch_warnings(record=True) as caught:
                warnings.simplefilter("always", ResourceWarning)
                with mock.patch.object(subprocess, "Popen", side_effect=track_popen), \
                        mock.patch.object(tempfile, "NamedTemporaryFile", side_effect=track_tmp), \
                        mock.patch.object(time, "monotonic", side_effect=fake_monotonic):
                    with self.assertRaises(RuntimeError) as err:
                        start({}, startup_timeout=0.5, script=script)
                self.assertIn("timed out", str(err.exception))
                self.assertIn("slow boot diagnostic", str(err.exception))
                self.assertEqual(len(spawned), 1)
                self.assertIsNotNone(spawned[0].poll())
                self.assertEqual(len(opened), 1)
                self.assertTrue(opened[0].closed)
                self.assertFalse(Path(opened[0].name).exists())
                spawned.clear()
                opened.clear()
                gc.collect()
            self.assertEqual([w for w in caught if issubclass(w.category, ResourceWarning)], [])

    def test_loopback_opener_bypasses_proxies(self):
        # Exercise real loopback requests with unreachable proxy env vars and empty NO_PROXY so
        # proxy bypass is verified behaviorally rather than via OpenerDirector internals.
        class OkHandler(BaseHTTPRequestHandler):
            def do_GET(self):
                payload = json.dumps({"ok": True}).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def log_message(self, format, *args):
                return

        server = HTTPServer(("127.0.0.1", 0), OkHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.shutdown)
        base = f"http://127.0.0.1:{server.server_port}"
        proxy_env = {
            "HTTP_PROXY": "http://127.0.0.1:9",
            "http_proxy": "http://127.0.0.1:9",
            "ALL_PROXY": "http://127.0.0.1:9",
            "all_proxy": "http://127.0.0.1:9",
            "NO_PROXY": "",
            "no_proxy": "",
        }
        with mock.patch.dict(os.environ, proxy_env):
            self.assertEqual(get(base, "/api/v1/health"), {"ok": True})
            fresh = build_opener(ProxyHandler({}))
            with fresh.open(base + "/api/v1/health", timeout=REQUEST_TIMEOUT_SECONDS) as response:
                self.assertEqual(json.load(response), {"ok": True})


if __name__ == "__main__":
    unittest.main()
