"""personactl.py tap acts only on a match a touch reaches: the app's `activate` answers "not visible" for the shell's
page behind, and the real-touch fallback asks `find` for a reachable match. Run: python3 scripts/test/test_personactl_tap.py"""
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import json
import stat
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("personactl_under_test", ROOT / "scripts/app/personactl.py")
ctl = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ctl)


class FakeCtl(ctl.Ctl):
    """The app's answers in order per command, no socket; `idb ui` touches recorded."""

    def __init__(self, answers):
        self.via_hub = None
        self.answers = {k: list(v) for k, v in answers.items()}
        self.calls, self.touches = [], []

    def call(self, cmd, _timeout=None, **args):
        self.calls.append((cmd, args))
        r = self.answers.get(cmd, [{"ok": True}]).pop(0) if self.answers.get(cmd) else {"ok": True}
        if not r.get("ok", True):
            raise ctl.CtlError(f"{cmd}: {r['error']}")
        return r

    def _idb(self, *args):
        self.touches.append(args)


NOT_VISIBLE = {"ok": False, "error": "not visible: 2 match, none a touch reaches (allowHidden: true acts on it anyway)"}
ROW = {"frame": [10, 100, 200, 40]}


class TapTests(unittest.TestCase):
    def test_a_match_no_touch_reaches_is_an_error_not_a_touch(self):
        c = FakeCtl({"activate": [NOT_VISIBLE, NOT_VISIBLE]})
        with self.assertRaisesRegex(ctl.CtlError, "not visible"):
            c.tap(id="agents.row")
        self.assertEqual(c.touches, [])

    def test_a_menu_item_still_fading_in_is_tried_again_once_settled(self):
        c = FakeCtl({"activate": [NOT_VISIBLE, {"ok": True, "activated": True}]})
        self.assertTrue(c.tap(label="细列表")["activated"])
        self.assertEqual([cmd for cmd, _ in c.calls], ["activate", "settle", "activate"])

    def test_the_real_touch_goes_to_a_reachable_match(self):
        c = FakeCtl({"activate": [{"ok": True, "activated": False}], "find": [{"ok": True, "element": ROW}]})
        c.tap(label="细列表", trait="button")
        self.assertEqual(c.calls[-1], ("find", {"visibleOnly": True, "label": "细列表", "trait": "button"}))
        self.assertEqual(c.touches, [("tap", 110, 120)])

    def test_no_reachable_match_for_the_real_touch_is_an_error(self):
        c = FakeCtl({"find": [{"ok": True, "element": None}]})
        with self.assertRaisesRegex(ctl.CtlError, "no match a touch reaches"):
            c.tap(hid=True, id="agents.row")
        self.assertEqual(c.touches, [])

    def test_allow_hidden_and_index_keep_the_old_lookup(self):
        for f in ({"id": "agents.row", "allowHidden": True}, {"id": "agents.row", "index": 1}):
            c = FakeCtl({"find": [{"ok": True, "element": ROW}]})
            c.tap(hid=True, **f)
            self.assertEqual(c.calls[-1], ("find", f))

    def test_online_with_portless_hub_url_skips_mock_scenario_probe(self):
        c = FakeCtl({"online": [{"ok": True, "online": True}]})
        c.hub = "https://hub.example.com"
        self.assertEqual(c.online(timeout=5), {"ok": True, "online": True})
        self.assertEqual(c.calls, [("online", {"timeout": 5})])

    def test_scenario_with_portless_hub_url_raises_ctl_error(self):
        c = FakeCtl({})
        c.hub = "https://hub.example.com"
        with self.assertRaisesRegex(ctl.CtlError, "scenario"):
            c.scenario("inbox")

    def test_simulator_snapshot_sets_jpeg_format_from_extension(self):
        with tempfile.TemporaryDirectory() as tmp:
            jpg = os.path.abspath(os.path.join(tmp, "shot.jpg"))
            jpeg = os.path.abspath(os.path.join(tmp, "shot.JPEG"))
            png = os.path.abspath(os.path.join(tmp, "shot.png"))
            c = FakeCtl({})
            with mock.patch.object(ctl, "Ctl", return_value=c), contextlib.redirect_stdout(io.StringIO()):
                ctl.main(["snapshot", jpg])
                ctl.main(["snapshot", jpeg])
                ctl.main(["snapshot", png])
        self.assertEqual(c.calls, [
            ("snapshot", {"path": jpg, "format": "jpeg"}),
            ("snapshot", {"path": jpeg, "format": "jpeg"}),
            ("snapshot", {"path": png, "format": None}),
        ])


class SaveTests(unittest.TestCase):
    def _ctl(self, port=18951, token="secret-tok", hub="http://127.0.0.1:18760"):
        c = FakeCtl({})
        c.udid = "SIM-1"
        c.port = port
        c.token = token
        c.hub = hub
        return c

    def test_save_creates_private_state_dir_and_file_without_leftovers(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = os.path.join(tmp, "personactl-state")
            with mock.patch.object(ctl, "STATE_DIR", state_dir):
                self._ctl()._save()
                dir_mode = stat.S_IMODE(os.stat(state_dir).st_mode)
                path = os.path.join(state_dir, "SIM-1.json")
                file_mode = stat.S_IMODE(os.stat(path).st_mode)
                self.assertEqual(dir_mode, 0o700)
                self.assertEqual(file_mode, 0o600)
                self.assertEqual(os.listdir(state_dir), ["SIM-1.json"])
                with open(path, encoding="utf-8") as f:
                    self.assertEqual(json.load(f), {"port": 18951, "token": "secret-tok", "hub": "http://127.0.0.1:18760"})

    def test_save_tightens_existing_state_dir_permissions(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = os.path.join(tmp, "personactl-state")
            os.makedirs(state_dir, mode=0o755)
            os.chmod(state_dir, 0o755)
            with mock.patch.object(ctl, "STATE_DIR", state_dir):
                self._ctl()._save()
                self.assertEqual(stat.S_IMODE(os.stat(state_dir).st_mode), 0o700)

    def test_save_uses_private_temp_file_and_cleans_up_on_fchmod_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = os.path.join(tmp, "personactl-state")
            os.makedirs(state_dir, mode=0o700)
            path = os.path.join(state_dir, "SIM-1.json")
            with open(path, "w", encoding="utf-8") as f:
                f.write('{"port": 1, "token": "old", "hub": null}')
            closed = []
            real_close = os.close

            def track_close(fd):
                closed.append(fd)
                return real_close(fd)

            with mock.patch.object(ctl, "STATE_DIR", state_dir), \
                 mock.patch.object(os, "fchmod", side_effect=OSError("fchmod boom")) as mocked_fchmod, \
                 mock.patch.object(os, "close", side_effect=track_close):
                with self.assertRaisesRegex(OSError, "fchmod boom"):
                    self._ctl(token="new")._save()
            self.assertEqual(mocked_fchmod.call_count, 1)
            self.assertEqual(len(closed), 1)
            self.assertEqual(os.listdir(state_dir), ["SIM-1.json"])
            with open(path, encoding="utf-8") as f:
                self.assertEqual(json.load(f), {"port": 1, "token": "old", "hub": None})

    def test_save_cleans_up_temp_file_and_keeps_original_on_replace_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            state_dir = os.path.join(tmp, "personactl-state")
            os.makedirs(state_dir, mode=0o700)
            path = os.path.join(state_dir, "SIM-1.json")
            with open(path, "w", encoding="utf-8") as f:
                f.write('{"port": 1, "token": "old", "hub": null}')
            with mock.patch.object(ctl, "STATE_DIR", state_dir), \
                 mock.patch.object(os, "replace", side_effect=OSError("replace boom")) as mocked_replace:
                with self.assertRaisesRegex(OSError, "replace boom"):
                    self._ctl(token="new")._save()
            self.assertEqual(mocked_replace.call_count, 1)
            self.assertEqual(os.listdir(state_dir), ["SIM-1.json"])
            with open(path, encoding="utf-8") as f:
                self.assertEqual(json.load(f), {"port": 1, "token": "old", "hub": None})


if __name__ == "__main__":
    unittest.main()
