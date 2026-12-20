#!/usr/bin/env python3
"""The Persona Screen release script builds what the machine can and never blocks a release."""
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "native" / "persona-screen" / "release.sh"


class PersonaScreenReleaseScript(unittest.TestCase):
    def run_script(self, platform, home=None, path=None):
        with tempfile.TemporaryDirectory() as out:
            env = dict(os.environ)
            if home is not None:
                env["HOME"] = home
            if path is not None:
                env["PATH"] = path
            r = subprocess.run(["bash", str(SCRIPT), out, platform], capture_output=True, text=True, env=env)
        return r

    def test_missing_toolchain_is_a_note_not_a_failure(self):
        with tempfile.TemporaryDirectory() as empty_home:
            r = self.run_script("windows/amd64", home=empty_home, path="/usr/bin:/bin")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("note:", r.stdout + r.stderr)
        self.assertIn("SCREEN-RELEASE: 0 built, 1 skipped", r.stdout)

    def test_unknown_platform_is_skipped(self):
        r = self.run_script("plan9/amd64")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("SCREEN-RELEASE: 0 built, 1 skipped", r.stdout)


if __name__ == "__main__":
    unittest.main()
