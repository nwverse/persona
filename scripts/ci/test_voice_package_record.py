#!/usr/bin/env python3
"""scripts/ci/voice_package_record.py: a change to the voice module's code must raise the recorded package version."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import voice_package_record as vpr  # noqa: E402


class VoicePackageRecordTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "test@example.com")
        self.git("config", "user.name", "Test")
        self.write(vpr.MODULE + "session.go", "package voice\n")
        self.write(vpr.MODULE + "session_test.go", "package voice\n")
        self.write("server/internal/prompts/voice/meeting.md", "meeting\n")
        self.record("1.0.2", "sha256:a")
        self.base = self.commit("base")
        self.git("checkout", "-q", "-b", "change")

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.root), *args], check=True, capture_output=True, text=True).stdout

    def write(self, path, text):
        p = self.root / path
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)

    def record(self, version, digest):
        self.write(vpr.RECORD, json.dumps({"version": version, "digest": digest}) + "\n")

    def commit(self, msg):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", msg)
        return self.git("rev-parse", "HEAD").strip()

    def check(self):
        return vpr.check(self.root, self.base, self.commit("change"))

    def test_code_change_without_a_new_version_fails(self):
        self.write(vpr.MODULE + "session.go", "package voice\n\nfunc f() {}\n")
        self.record("1.0.2", "sha256:b")
        failures = self.check()
        self.assertEqual(len(failures), 1)
        self.assertIn("session.go", failures[0])
        self.assertIn("above 1.0.2", failures[0])

    def test_prompt_change_with_a_new_version_passes(self):
        self.write("server/internal/prompts/voice/meeting.md", "meeting, changed\n")
        self.record("1.0.3", "sha256:b")
        self.assertEqual(self.check(), [])

    def test_tests_and_other_files_need_no_new_version(self):
        self.write(vpr.MODULE + "session_test.go", "package voice\n\nfunc g() {}\n")
        self.write(vpr.MODULE + "voicetest/live.go", "package voicetest\n")
        self.write("server/internal/modules/lark/meetingbot/voice.go", "package meetingbot\n")
        self.assertEqual(self.check(), [])

    def test_a_digest_changed_alone_needs_a_new_version(self):
        self.record("1.0.2", "sha256:b")
        self.assertEqual(len(self.check()), 1)

    def test_main_raised_the_version_meanwhile(self):
        self.git("checkout", "-q", "main")
        self.write(vpr.MODULE + "other.go", "package voice\n")
        self.record("1.0.3", "sha256:c")
        self.base = self.commit("main moves on")
        self.git("checkout", "-q", "change")
        self.write(vpr.MODULE + "session.go", "package voice\n\nfunc f() {}\n")
        self.record("1.0.3", "sha256:b")
        failures = self.check()
        self.assertEqual(len(failures), 1)
        self.assertIn("above 1.0.3", failures[0])

    def test_no_base_passes(self):
        self.assertEqual(vpr.main(["--root", str(self.root), "--base", ""]), 0)

    def test_bad_version_cannot_run(self):
        self.record("one", "sha256:a")
        head = self.commit("bad")
        self.assertEqual(vpr.main(["--root", str(self.root), "--base", self.base, "--head", head]), 2)


if __name__ == "__main__":
    unittest.main()
