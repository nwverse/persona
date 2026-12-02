"""Serving evidence uses VCS settings and exact installed web artifact receipts."""
import importlib.util
from pathlib import Path
import json
import os
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).with_name("hub_action.py")
spec = importlib.util.spec_from_file_location("hub_action", SCRIPT)
action = importlib.util.module_from_spec(spec)
spec.loader.exec_module(action)
COMMIT = "a" * 40


class ServingReceiptTests(unittest.TestCase):
    def test_trimmed_build_metadata_does_not_need_linker_flags(self):
        info = "binary: go1.27.1\n\tbuild\t-trimpath=true\n\tbuild\tvcs.revision=" + COMMIT + "\n\tbuild\tvcs.modified=false\n"
        self.assertTrue(action.vcs_matches(info, COMMIT))

    def test_wrong_or_dirty_revision_is_not_accepted(self):
        for revision, modified in (("b" * 40, "false"), (COMMIT, "true")):
            self.assertFalse(action.vcs_matches("build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=" + modified, COMMIT))

    def test_linker_flag_without_vcs_provenance_is_not_accepted(self):
        self.assertFalse(action.vcs_matches("build\t-ldflags=-X main.commit=" + COMMIT, COMMIT))

    def test_missing_clean_flag_is_not_accepted(self):
        self.assertFalse(action.vcs_matches("build\tvcs.revision=" + COMMIT, COMMIT))

    def test_matching_bundled_web_receipt(self):
        with tempfile.TemporaryDirectory() as directory:
            built, installed = Path(directory) / "built", Path(directory) / "installed"
            built.mkdir(); installed.mkdir()
            for root in (built, installed):
                (root / "index.html").write_text("same web artifact")
            receipt = {"commit": COMMIT, "web_sha256": action.tree_digest(built)}
            self.assertTrue(action.bundled_web_matches(receipt, COMMIT, built, installed))
            self.assertFalse(action.bundled_web_matches(receipt, "b" * 40, built, installed))
            (installed / "index.html").write_text("another deployment")
            self.assertFalse(action.bundled_web_matches(receipt, COMMIT, built, installed))

    def test_missing_empty_and_symlink_trees_are_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.assertRaises(RuntimeError):
                action.tree_digest(root / "missing")
            with self.assertRaises(RuntimeError):
                action.tree_digest(root)
            (root / "actual").write_text("artifact")
            (root / "link").symlink_to(root / "actual")
            with self.assertRaises(RuntimeError):
                action.tree_digest(root)

    def test_receipt_requires_exact_paths_as_well_as_content(self):
        with tempfile.TemporaryDirectory() as directory:
            built, installed = Path(directory) / "built", Path(directory) / "installed"
            built.mkdir(); installed.mkdir()
            (built / "index.html").write_text("same bytes")
            (installed / "different.html").write_text("same bytes")
            receipt = {"commit": COMMIT, "web_sha256": action.tree_digest(built)}
            self.assertFalse(action.bundled_web_matches(receipt, COMMIT, built, installed))
    def test_expected_version_counts_the_same_lightweight_release_tag_as_the_build(self):
        with tempfile.TemporaryDirectory() as repo:
            env = dict(os.environ, GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                       GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com",
                       GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1")
            def git(*args):
                return subprocess.check_output(["git", *args], cwd=repo, env=env, text=True).strip()
            git("init", "-q")
            for version, annotated, content in (("v0.3.1", True, "old"), ("v0.4.0", False, "new")):
                Path(repo, "file.txt").write_text(content)
                git("add", "file.txt")
                git("commit", "-q", "-m", content)
                git("tag", *(["-a", version, "-m", version] if annotated else [version]))
            Path(repo, "file.txt").write_text("head")
            git("add", "file.txt")
            git("commit", "-q", "-m", "head")
            head = git("rev-parse", "--short=9", "HEAD")
            git("tag", "testflight/202611140000")
            self.assertRegex(action.expected_version(repo), rf"^v0\.4\.0-1-g{head[:7]}[0-9a-f]*$")

    def test_verify_tolerates_null_version_and_requires_boolean_confirmed(self):
        polls = iter([
            {"version": None, "build": 1, "channel": "release", "state": "starting", "confirmed": True},
            {"version": "v0.4.0-1-gaaaaaaa-1", "build": 1, "channel": "release", "state": "applying", "confirmed": "false"},
            {"version": "v0.4.0-1-gaaaaaaa-1", "build": 1, "channel": "release", "state": "confirmed", "confirmed": True},
        ])
        flags = "binary: go1.24.0\n\tbuild\tvcs.revision=" + COMMIT + "\n\tbuild\tvcs.modified=false\n"

        def fake_check_output(cmd, **kwargs):
            if cmd[-2:] == ["switch", "--status"]:
                return "active slot a pid 4321\n"
            if cmd[:2] == ["go", "version"]:
                return flags
            raise AssertionError(cmd)

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with patch.object(action, "state_root", return_value=root), \
                    patch.object(action, "expected_version", return_value="v0.4.0-1-gaaaaaaa"), \
                    patch.object(action, "status", side_effect=lambda: next(polls)), \
                    patch.object(action.subprocess, "check_output", side_effect=fake_check_output), \
                    patch.object(Path, "read_bytes", return_value=b"identical-binary"), \
                    patch.object(action.time, "sleep", lambda _: None):
                evidence = action.verify(COMMIT, root)
        self.assertIs(evidence["confirmed"], True)
        self.assertEqual(evidence["serving_pid"], 4321)

    def test_api_validates_hub_json_listen_port_and_bearer_token(self):
        bad_configs = [
            "[]",
            json.dumps({"listen": None, "token": "valid-token"}),
            json.dumps({"listen": "18660", "token": "valid-token"}),
            json.dumps({"listen": ":18660/evil", "token": "valid-token"}),
            json.dumps({"listen": ":70000", "token": "valid-token"}),
            json.dumps({"listen": ":0", "token": "valid-token"}),
            json.dumps({"listen": ":18660", "token": ""}),
            json.dumps({"listen": ":18660", "token": "bad\r\ntoken"}),
        ]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for raw in bad_configs:
                (root / "hub.json").write_text(raw)
                with self.subTest(hub_json=raw), \
                        patch.object(action, "state_root", return_value=root), \
                        patch.object(action.urllib.request, "build_opener",
                                     side_effect=AssertionError("must not open request")):
                    with self.assertRaises(RuntimeError):
                        action.api("hub/update")

    def test_bundled_web_non_dict_receipt_and_cli_commit_machine_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            built, installed = root / "built", root / "installed"
            built.mkdir(); installed.mkdir()
            (built / "index.html").write_text("ok")
            (installed / "index.html").write_text("ok")
            for bad_receipt in (None, [], "string"):
                self.assertFalse(action.bundled_web_matches(bad_receipt, COMMIT, built, installed))

            calls = []
            for argv in (
                ["hub_action.py", "deploy", "--commit", "not-a-sha", "--worktree", str(root), "--machine", "hub"],
                ["hub_action.py", "deploy", "--commit", COMMIT, "--worktree", str(root), "--machine", "-x"],
                ["hub_action.py", "deploy", "--commit", COMMIT, "--worktree", str(root), "--machine", "bad host"],
                ["hub_action.py", "web", "--commit", "--bad", "--worktree", str(root)],
            ):
                with self.subTest(argv=argv), \
                        patch.dict(os.environ, {"PERSONA_OPERATION_DEPLOY_LOCKED": "1"}, clear=False), \
                        patch.object(sys, "argv", argv), \
                        patch.object(action.subprocess, "call", side_effect=lambda *a, **kw: calls.append(a) or 0):
                    with self.assertRaises((SystemExit, ValueError, RuntimeError)):
                        action.main()
            self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main()
