"""Python script suites keep their isolated HOME while Rust shims find the installed toolchain."""
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock


ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("ci_python_tests_under_test", ROOT / "scripts/ci/python-tests.py")


def load_module():
    saved = list(__import__("sys").path)
    try:
        module = importlib.util.module_from_spec(SPEC)
        SPEC.loader.exec_module(module)
        return module
    finally:
        __import__("sys").path[:] = saved


class ToolchainHomeTests(unittest.TestCase):
    def test_rust_shims_keep_their_real_toolchain_and_cargo_cache(self):
        with tempfile.TemporaryDirectory() as parent, tempfile.TemporaryDirectory(dir=ROOT) as suite_home:
            module = load_module()
            environment = {"HOME": parent, "RUSTUP_DIST_SERVER": "https://example.com"}
            self.assertEqual(module.toolchain_homes(environment), {
                "RUSTUP_HOME": str(Path(parent) / ".rustup"),
                "CARGO_HOME": str(Path(parent) / ".cargo"),
            })
            captured = {}

            class Process:
                returncode = 0

                def __init__(self, argv, **kwargs):
                    captured.update(kwargs["env"])

                def wait(self, timeout):
                    return self.returncode

            suite = Path(suite_home) / "test_fixture.py"
            with mock.patch.object(module.os, "environ", environment), \
                    mock.patch.object(module.subprocess, "Popen", Process):
                label, code = module.run_suite(suite, suite_home, __import__("threading").Lock(), module.toolchain_homes(environment))
            self.assertEqual((Path(label).name, code), ("test_fixture.py", 0))
            self.assertEqual(captured["RUSTUP_HOME"], str(Path(parent) / ".rustup"))
            self.assertEqual(captured["CARGO_HOME"], str(Path(parent) / ".cargo"))
            self.assertEqual(captured["RUSTUP_DIST_SERVER"], "https://example.com")
            self.assertEqual(Path(captured["HOME"]).parent, Path(suite_home))
            self.assertNotEqual(captured["HOME"], parent)

    def test_explicit_rust_homes_are_not_replaced(self):
        module = load_module()
        with tempfile.TemporaryDirectory() as directory:
            rust, cargo = Path(directory) / "rust", Path(directory) / "cargo"
            environment = {"HOME": directory, "RUSTUP_HOME": str(rust), "CARGO_HOME": str(cargo)}
            # Kept, though resolved as toolchain_homes resolves every home (a temporary directory is under a link on
            # macOS: /var is /private/var).
            self.assertEqual(module.toolchain_homes(environment), {
                "RUSTUP_HOME": str(rust.resolve()), "CARGO_HOME": str(cargo.resolve()),
            })

    def test_isolated_environment_points_tmpdir_at_the_disposable_home_root(self):
        module = load_module()
        with tempfile.TemporaryDirectory() as home:
            caches = {"GOCACHE": "/go-cache", "GOMODCACHE": "/go-mod", "GOPATH": "/go-path"}
            with mock.patch.dict(module.os.environ, {
                    "HOME": "/old-home", "TMPDIR": "/old-tmp",
                    "HTTP_PROXY": "http://proxy.example.invalid:8080"}):
                source = dict(module.os.environ)
                environment = module.isolated_environment(source, Path(home), caches)
                self.assertEqual(environment["HOME"], home)
                self.assertEqual(environment["TMPDIR"], str(Path(home) / "tmp"))
                self.assertTrue(Path(environment["TMPDIR"]).is_dir())
                self.assertEqual(environment["GOCACHE"], "/go-cache")
                self.assertNotIn("HTTP_PROXY", environment)
                # Building the cleaned copy must not mutate the launcher environment.
                self.assertEqual(module.os.environ["TMPDIR"], "/old-tmp")

    def test_main_builds_child_environment_before_clearing_parent(self):
        module = load_module()
        captured = {}

        def fake_run_suite(suite, home_root, lock, homes, targets=None, part_label=None):
            captured.update(PATH=os.environ.get("PATH"), TMPDIR=os.environ.get("TMPDIR"),
                            HOME=os.environ.get("HOME"),
                            home_exists=Path(os.environ.get("HOME", "")).is_dir(),
                            tmp_exists=Path(os.environ.get("TMPDIR", "")).is_dir())
            return "scripts/test/fake.py", 0

        caches = json.dumps({"GOCACHE": "/go-cache", "GOMODCACHE": "/go-mod", "GOPATH": "/go-path"})
        with tempfile.TemporaryDirectory() as temp_root:
            with mock.patch.object(module, "preferred_temp_dir", return_value=temp_root), \
                    mock.patch.object(module, "is_suite", return_value=True), \
                    mock.patch.object(module, "select_suites",
                                      return_value=[Path("scripts/test/fake.py")]), \
                    mock.patch.object(module.subprocess, "check_output", return_value=caches), \
                    mock.patch.object(module, "split_suite_targets", return_value=None), \
                    mock.patch.object(module, "run_suite", side_effect=fake_run_suite), \
                    mock.patch.dict(os.environ, {"PATH": "/usr/bin:/bin", "TMPDIR": "/old-tmp",
                                                  "HOME": "/old-home"}, clear=False), \
                    mock.patch.object(sys, "argv", ["python-tests.py", "--jobs", "1"]):
                self.assertFalse(module.main())
            # main() clears os.environ and rebuilds the child environment; PATH must survive that rebuild.
            self.assertEqual(captured["PATH"], "/usr/bin:/bin")
            self.assertNotEqual(captured["HOME"], "/old-home")
            self.assertTrue(captured["home_exists"])
            self.assertTrue(captured["tmp_exists"])
            self.assertTrue(captured["TMPDIR"].startswith(temp_root))

    def test_split_suite_targets_is_disjoint_and_exhaustive_for_oversized_suites(self):
        module = load_module()
        for rel in (
            "scripts/ci/test_merge_verify.py",
            "scripts/ci/test_changed_ratchets.py",
            "scripts/ci/test_web_host_guard.py",
            "scripts/test/test_merge_pr_sh.py",
            "scripts/operations/test_autorelease.py",
        ):
            suite = ROOT / rel
            parts = module.split_suite_targets(suite)
            self.assertIsNotNone(parts, rel)
            self.assertEqual(len(parts), module.SPLIT_PARTS, rel)
            flat = [item for bucket in parts for item in bucket]
            self.assertEqual(len(flat), len(set(flat)), rel)
            self.assertGreaterEqual(len(flat), module.SPLIT_PARTS * 4, rel)
        # Suites dominated by one expensive setUpClass() stay single-process so setup is not repeated N times.
        self.assertIsNone(module.split_suite_targets(ROOT / "scripts/ci/test_affected_drift.py"))
        self.assertIsNone(module.split_suite_targets(Path(__file__)))


if __name__ == "__main__":
    unittest.main()
