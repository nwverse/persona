#!/usr/bin/env python3
"""scripts/ci/voice_package_record.py: the merge's record names the merged voice code's digest, and a change to that code
raises the version (#28665)."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import voice_package_record as vpr  # noqa: E402

SESSION = vpr.MODULE + "session.go"


class VoicePackageRecordTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "test@example.com")
        self.git("config", "user.name", "Test")
        self.write(SESSION, "package voice\n")
        self.write(vpr.MODULE + "session_test.go", "package voice\n")
        self.write(vpr.INTERNAL + "prompts/voice/meeting.md", "meeting\n")
        self.write(vpr.INTERNAL + "prompts/shared/mcp_language.md", "language\n")
        self.write(vpr.LOCALES + "en/voice-meeting.json", "{}\n")
        self.write(vpr.LOCALES + "en/chat.json", "{}\n")
        self.fork = self.commit("before the record")

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True, text=True).stdout.strip()

    def write(self, path, text):
        p = self.root / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)

    def commit(self, msg):
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", msg)
        return self.git("rev-parse", "HEAD")

    def record(self, version, digest=None):
        """Writes the record; its digest is the work tree's covered files' unless one is given."""
        if digest is None:
            self.git("add", "-A")
            digest = vpr.digest(self.root, self.git("write-tree"))
        self.write(vpr.RECORD, json.dumps({"version": version, "digest": digest}) + "\n")

    def main_with_record(self, version="1.0.2"):
        """main adds the record (true to its code) after the fork; the change branches from main afterwards unless told."""
        self.record(version)
        self.base = self.commit("the record")

    def branch(self, start):
        self.git("checkout", "-q", "-b", "change", start)

    def check(self):
        head = self.commit("change")
        return vpr.check(self.root, self.base, head)

    def test_a_branch_from_before_the_record_that_changes_code_fails(self):
        self.main_with_record()
        self.branch(self.fork)
        self.write(SESSION, "package voice\n\nfunc f() {}\n")
        failures = self.check()
        self.assertEqual(len(failures), 2, failures)
        self.assertIn('"digest"', failures[0])
        self.assertIn("above 1.0.2", failures[1])

    def test_a_stale_digest_fails_even_with_a_new_version(self):
        self.main_with_record()
        self.branch(self.base)
        old = json.loads((self.root / vpr.RECORD).read_text())["digest"]
        self.write(SESSION, "package voice\n\nfunc f() {}\n")
        self.record("1.0.3", old)
        failures = self.check()
        self.assertEqual(len(failures), 1, failures)
        self.assertIn('"digest"', failures[0])

    def test_a_true_digest_and_a_new_version_pass(self):
        self.main_with_record()
        self.branch(self.base)
        self.write(SESSION, "package voice\n\nfunc f() {}\n")
        self.record("1.0.3")
        self.assertEqual(self.check(), [])

    def test_a_true_digest_under_the_same_version_fails(self):
        self.main_with_record()
        self.branch(self.base)
        self.write(SESSION, "package voice\n\nfunc f() {}\n")
        self.record("1.0.2")
        failures = self.check()
        self.assertEqual(len(failures), 1, failures)
        self.assertIn("above 1.0.2", failures[0])
        self.assertIn("exactly the version", failures[0])

    def test_ported_data_is_covered(self):
        for path in (vpr.LOCALES + "en/voice-meeting.json", vpr.INTERNAL + "prompts/shared/mcp_language.md",
                     vpr.INTERNAL + "prompts/voice/meeting.md"):
            with self.subTest(path=path):
                self.tearDown()
                self.setUp()
                self.main_with_record()
                self.branch(self.base)
                self.write(path, "changed\n")
                self.assertEqual(len(self.check()), 2)

    def test_tests_helpers_and_other_files_are_not_covered(self):
        self.main_with_record()
        self.branch(self.base)
        self.write(vpr.MODULE + "session_test.go", "package voice\n\nfunc g() {}\n")
        self.write(vpr.MODULE + "voicetest/live.go", "package voicetest\n")
        self.write(vpr.LOCALES + "en/chat.json", '{"a": 1}\n')
        self.write(vpr.INTERNAL + "modules/lark/meetingbot/voice.go", "package meetingbot\n")
        self.assertEqual(self.check(), [])

    def test_main_raised_the_version_meanwhile(self):
        self.main_with_record()
        self.branch(self.base)
        self.write(SESSION, "package voice\n\nfunc f() {}\n")
        self.record("1.0.3")
        head = self.commit("change")
        self.git("checkout", "-q", "main")
        self.write(vpr.MODULE + "other.go", "package voice\n")
        self.record("1.0.3")
        self.base = self.commit("main moves on")
        # The two edits of the record conflict: the merge itself refuses it.
        with self.assertRaises(vpr.CannotRun):
            vpr.check(self.root, self.base, head)
        self.assertEqual(vpr.main(["--root", str(self.root), "--base", self.base, "--head", head]), 2)

    def test_the_record_arriving_with_its_code(self):
        self.base = self.fork
        self.branch(self.fork)
        self.record("1.0.2")
        self.assertEqual(self.check(), [])
        self.record("1.0.2", "sha256:0")
        self.assertEqual(len(self.check()), 1)

    def test_main_already_off_is_left_to_its_own_fix(self):
        self.record("1.0.2", "sha256:0")
        self.base = self.commit("main off")
        self.branch(self.base)
        self.write(vpr.INTERNAL + "modules/lark/meetingbot/voice.go", "package meetingbot\n")
        self.assertEqual(self.check(), [])

    def test_no_base_passes(self):
        self.assertEqual(vpr.main(["--root", str(self.root), "--base", ""]), 0)

    def test_bad_version_cannot_run(self):
        self.main_with_record()
        self.branch(self.base)
        self.record("one")
        head = self.commit("bad")
        self.assertEqual(vpr.main(["--root", str(self.root), "--base", self.base, "--head", head]), 2)


if __name__ == "__main__":
    unittest.main()
