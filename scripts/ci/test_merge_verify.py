"""Tests for scripts/ci/merge_verify.py and scripts/ci/go_failure_compare.py."""
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import merge_verify as mv  # noqa: E402
import go_failure_compare as gfc  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/test"))
import fake_exe  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/operations"))
import pr_watch_common  # noqa: E402


class SelectionRuleTests(unittest.TestCase):
    """Reverse-importer selection, heavy-package exclusion, formatting, and guard rules."""

    def test_test_only_edit_does_not_pull_in_reverse_importers(self):
        dir_to_import = {"./pkg/a": "example.com/m/pkg/a", "./pkg/b": "example.com/m/pkg/b"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {"example.com/m/pkg/a": {"example.com/m/pkg/b"}}
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./pkg/a"}, set(), set(), dir_to_import, import_to_rel, reverse, frozenset(), 15, 25
        )
        self.assertEqual(selected, ["./pkg/a"])
        self.assertEqual(heavy_direct, [])
        self.assertEqual(notes, [])

    def test_api_edit_adds_light_direct_importers_and_skips_heavy_importers(self):
        dir_to_import = {
            "./internal/a": "example.com/s/internal/a",
            "./internal/b": "example.com/s/internal/b",
            "./internal/assistant": "example.com/s/internal/assistant",
        }
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {
            "example.com/s/internal/a": {
                "example.com/s/internal/b",
                "example.com/s/internal/assistant",
            }
        }
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./internal/a"},
            {"./internal/a"},
            set(),
            dir_to_import,
            import_to_rel,
            reverse,
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, ["./internal/a", "./internal/b"])
        self.assertEqual(heavy_direct, [])
        self.assertTrue(any("heavy reverse importer ./internal/assistant" in n for n in notes), notes)

    def test_direct_change_to_heavy_package_is_compile_only_under_lock(self):
        dir_to_import = {"./internal/assistant": "example.com/s/internal/assistant"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, heavy_direct, notes = mv.select_packages_to_test(
            {"./internal/assistant"},
            {"./internal/assistant"},
            set(),
            dir_to_import,
            import_to_rel,
            {},
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, [])
        self.assertEqual(heavy_direct, ["./internal/assistant"])
        self.assertTrue(any("compiled and test-compiled only under merge lock" in n for n in notes), notes)

    def test_fan_out_cap_bounds_executed_reverse_importers(self):
        dir_to_import = {"./internal/core": "example.com/s/internal/core"}
        reverse_set = set()
        for idx in range(20):
            rel = f"./internal/u{idx}"
            imp = f"example.com/s/internal/u{idx}"
            dir_to_import[rel] = imp
            reverse_set.add(imp)
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, _, notes = mv.select_packages_to_test(
            {"./internal/core"},
            {"./internal/core"},
            set(),
            dir_to_import,
            import_to_rel,
            {"example.com/s/internal/core": reverse_set},
            frozenset(),
            max_per_pkg=15,
            max_total=25,
        )
        self.assertEqual(selected, ["./internal/core"])
        self.assertTrue(any("20 reverse importers" in n for n in notes), notes)

    def test_total_reverse_importer_cap_bounds_executed_packages(self):
        dir_to_import = {"./a": "m/a", "./b": "m/b"}
        reverse = {"m/a": set(), "m/b": set()}
        for idx in range(4):
            dir_to_import[f"./ca{idx}"] = f"m/ca{idx}"
            reverse["m/a"].add(f"m/ca{idx}")
            dir_to_import[f"./cb{idx}"] = f"m/cb{idx}"
            reverse["m/b"].add(f"m/cb{idx}")
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, _, notes = mv.select_packages_to_test(
            {"./a", "./b"}, {"./a", "./b"}, set(), dir_to_import, import_to_rel, reverse,
            frozenset(), max_per_pkg=10, max_total=5
        )
        self.assertEqual(len(selected), 7)
        self.assertTrue(any("total reverse-importer cap" in n for n in notes), notes)

    def test_format_go_test_failure_extracts_indented_subtests(self):
        out = (
            "--- FAIL: TestOuter (0.01s)\n"
            "    --- FAIL: TestOuter/sub_case (0.00s)\n"
            "        x_test.go:10: boom\n"
            "FAIL\texample.com/m/pkg\t0.02s\n"
        )
        formatted = mv.format_go_test_failure("server", out)
        self.assertIn("TestOuter", formatted)
        self.assertIn("TestOuter/sub_case", formatted)
        self.assertIn("example.com/m/pkg", formatted)

    def test_parse_local_replaces_accepts_block_without_space(self):
        with tempfile.TemporaryDirectory(prefix="test-replace-") as tmp:
            mod = Path(tmp) / "sub/go.mod"
            mod.parent.mkdir(parents=True)
            mod.write_text("module m/sub\n\nreplace(\n\tm/sdk => ../sdk\n)\n", encoding="utf-8")
            parsed = mv.parse_local_replaces(mod)
            self.assertEqual(parsed, {"m/sdk": (Path(tmp) / "sdk").resolve()})

    def test_sandbox_env_matches_server_test_env_guard(self):
        """N-P1-2 guard: merge_verify env matches server_test_env.py (XDG_* deleted, proxies/runtime stripped, trimpath)."""
        ste = mv._load_server_test_env()
        self.assertIsNotNone(ste, "scripts/test/server_test_env.py must load")
        with tempfile.TemporaryDirectory(prefix="test-env-guard-") as tmp:
            base_env = {
                "PATH": "/usr/bin:/bin",
                "HOME": "/home/real-user",
                "XDG_CONFIG_HOME": "/home/real-user/.config",
                "XDG_CACHE_HOME": "/home/real-user/.cache",
                "XDG_DATA_HOME": "/home/real-user/.local/share",
                "XDG_STATE_HOME": "/home/real-user/.local/state",
                "CLAUDE_CONFIG_DIR": "/home/real-user/.claude",
                "CODEX_HOME": "/home/real-user/.codex",
                "HTTP_PROXY": "http://127.0.0.1:9",
                "HTTPS_PROXY": "http://127.0.0.1:9",
                "NO_PROXY": "example.com",
                "PERSONA_HOME": "/home/real-user/.persona",
                "PGHOST": "prod-db",
                "GH_TOKEN": "ghp_secret",
                "GITHUB_TOKEN": "ghs_secret",
                "ANTHROPIC_API_KEY": "sk-secret",
                "LANG": "C.UTF-8",
            }
            built = mv.build_sandbox_env(base_env, Path(tmp), Path(tmp) / "gocache", {}, allow_proxy=False)
            for key in ste.PROFILE_VARIABLES:
                self.assertNotIn(key, built, f"PROFILE_VARIABLES key {key} must be deleted, not set")
            for key in ste.PROXY_VARIABLES:
                self.assertNotIn(key, built, f"PROXY_VARIABLES key {key} must be absent")
            for key in built:
                self.assertFalse(any(key.startswith(pref) for pref in ste.RUNTIME_PREFIXES),
                                 f"RUNTIME_PREFIXES key {key} leaked")
            for secret in ("GH_TOKEN", "GITHUB_TOKEN", "ANTHROPIC_API_KEY"):
                self.assertNotIn(secret, built)
            self.assertEqual(built["GOFLAGS"], ste.with_trimpath("-gcflags=all=-dwarf=false -ldflags=-w"))
            self.assertEqual(built["GOWORK"], "off")
            self.assertEqual(built["LANG"], "C.UTF-8")

    def test_deleting_subpackage_does_not_mark_parent_package_as_directly_changed(self):
        """Nit 1: deleting server/internal/node/sub/x.go does not climb into server/internal/node."""
        with tempfile.TemporaryDirectory(prefix="test-del-subpkg-") as tmp:
            tree = Path(tmp)
            (tree / "server/internal/node").mkdir(parents=True)
            (tree / "server/internal/node/node.go").write_text("package node\n", encoding="utf-8")
            self.assertIsNone(mv.find_owning_go_pkg_dir(tree, "server", "server/internal/node/sub/x.go"))


class MergeVerifyRepoTests(unittest.TestCase):
    """End-to-end tests of scripts/ci/merge_verify.py on temporary Git repositories."""

    @classmethod
    def setUpClass(cls):
        cls._shared_cache_tmp = tempfile.TemporaryDirectory(prefix="test-merge-verify-gocache-")
        cls.shared_gocache = str(Path(cls._shared_cache_tmp.name) / "gocache")

    @classmethod
    def tearDownClass(cls):
        cls._shared_cache_tmp.cleanup()

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="test-merge-verify-")
        self.addCleanup(temp.cleanup)
        self.root_tmp = Path(temp.name)
        self.repo = self.root_tmp / "repo"
        self.work_tmp = self.root_tmp / "work-tmp"
        self.bin_dir = self.root_tmp / "bin"
        self.host_home = self.root_tmp / "host-home"
        for d in (self.repo, self.work_tmp, self.bin_dir, self.host_home):
            d.mkdir()
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith(("GIT_", "PERSONA_MERGE_")) and k not in ("GOCACHE", "GOTMPDIR")}
        self.env.update({
            "HOME": str(self.host_home),
            "GOCACHE": self.shared_gocache,
            "PERSONA_MERGE_VERIFY_TMPDIR": str(self.work_tmp),
            "TMPDIR": str(self.work_tmp),
            "TMP": str(self.work_tmp),
            "TEMP": str(self.work_tmp),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_AUTHOR_NAME": "Test User",
            "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "Test User",
            "GIT_COMMITTER_EMAIL": "test@example.com",
        })
        self.git("init", "-q", "-b", "main")
        self.git("config", "commit.gpgSign", "false")
        self.write_files({
            "server/go.mod": "module example.com/demo/server\n\ngo 1.22\n",
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 1 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) {\n\tif Value() != 1 {\n\t\tt.Fatalf(\"got %d\", Value())\n\t}\n}\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value() * 2 }\n"
            ),
            "server/pkg/consumer/consumer_test.go": (
                "package consumer\n\nimport \"testing\"\n\n"
                "func TestDouble(t *testing.T) {\n\tif Double() != 2 {\n\t\tt.Fatalf(\"got %d\", Double())\n\t}\n}\n"
            ),
        })
        self.base = self.commit("Initial Go module")

    def git(self, *args):
        result = subprocess.run(["git", "-C", str(self.repo), *args], env=self.env,
                                capture_output=True, encoding="utf-8", errors="replace", timeout=30)
        if result.returncode != 0:
            self.fail(f"git {' '.join(args)} failed:\n{result.stdout}\n{result.stderr}")
        return result.stdout.strip()

    def write_files(self, files):
        for rel, content in files.items():
            path = self.repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8", newline="\n")

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def run_verify(self, base, head, extra_env=None, drop_env=()):
        env = dict(self.env)
        for key in drop_env:
            env.pop(key, None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [sys.executable, "-B", str(ROOT / "scripts/ci/merge_verify.py"),
             "--root", str(self.repo), "--base", base, "--head", head],
            cwd=str(self.repo),
            env=env,
            capture_output=True,
            encoding="utf-8",
            errors="replace",
            timeout=120,
        )

    def assert_cleaned_up(self):
        worktrees = [ln for ln in self.git("worktree", "list", "--porcelain").splitlines() if ln.startswith("worktree ")]
        self.assertEqual(len(worktrees), 1, f"leaked worktree: {worktrees}")
        leftovers = list(self.work_tmp.glob("merge-verify-*"))
        self.assertEqual(leftovers, [], f"leaked temp/cache dirs: {leftovers}")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_default_persistent_gocache_is_reused_and_ephemeral_mode_deletes_cache(self):
        self.git("checkout", "-q", "-b", "pr", self.base)
        self.write_files({
            "server/pkg/consumer/extra.go": "package consumer\n\nfunc Triple() int { return Double() + 1 }\n",
        })
        head = self.commit("Add Triple")
        result = self.run_verify(self.base, head, drop_env=("GOCACHE",))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("go build ./... in server passed", result.stdout)
        self.assertIn("go test (1 pkg(s)) in server passed", result.stdout)
        persistent_cache = self.repo / ".git/persona-merge-verify/gocache"
        self.assertTrue(persistent_cache.is_dir())
        self.assertGreater(len(list(persistent_cache.iterdir())), 0)
        self.assertFalse((self.host_home / ".cache/go-build").exists())
        self.assert_cleaned_up()

        shutil.rmtree(persistent_cache)
        res_eph = self.run_verify(self.base, head, drop_env=("GOCACHE",),
                                  extra_env={"PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE": "1"})
        self.assertEqual(res_eph.returncode, 0, res_eph.stdout + res_eph.stderr)
        self.assertFalse(persistent_cache.exists())
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_heavy_package_compiled_and_test_compiled_only_under_lock(self):
        """N-P0-1: heavy packages are compiled + test-compiled only under lock; failing tests are not run under lock,
        while broken *_test.go compilation IS refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/hub/hub.go": "package hub\n\nfunc Ping() int { return 1 }\n",
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport \"testing\"\n\nfunc TestPreexistingRed(t *testing.T) { t.Fatal(\"red on main\") }\n"
            ),
        })
        base = self.commit("Add heavy internal/hub with pre-existing red test")
        self.git("checkout", "-q", "-b", "pr-hub-ok", base)
        self.write_files({"server/internal/hub/hub.go": "package hub\n\n// comment\nfunc Ping() int { return 1 }\n"})
        head_ok = self.commit("Touch heavy internal/hub")
        res_ok = self.run_verify(base, head_ok)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        self.assertIn("compiled and test-compiled only under merge lock", res_ok.stdout)
        self.assert_cleaned_up()

        # Broken test compilation in heavy package MUST still be refused.
        self.git("checkout", "-q", "-b", "pr-hub-bad-test", base)
        self.write_files({
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { undefinedSymbol() }\n"
            ),
        })
        head_bad = self.commit("Break hub_test.go compilation")
        res_bad = self.run_verify(base, head_bad)
        self.assertEqual(res_bad.returncode, 1, res_bad.stdout + res_bad.stderr)
        self.assertIn("go test (compile check) failed in server", res_bad.stderr)
        self.assertIn("full log:", res_bad.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_light_package_base_existing_failure_is_allowed_while_new_failure_is_refused(self):
        """N-P0-1: light-package failures that reproduce on base are allowed and prominently reported; new ones refuse."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/light/light.go": "package light\n\nfunc Add(a, b int) int { return a + b }\n",
            "server/pkg/light/light_test.go": (
                "package light\n\nimport \"testing\"\n\n"
                "func TestBaseRed(t *testing.T) { t.Fatal(\"pre-existing base failure\") }\n"
                "func TestAdd(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad add\") } }\n"
            ),
        })
        base = self.commit("Add light package with one pre-existing red test")

        # Empty change in light package: TestBaseRed fails on both merged and base -> exit 0 + prominent base notice.
        self.git("checkout", "-q", "-b", "pr-light-noop", base)
        self.write_files({"server/pkg/light/light.go": "package light\n\n// comment\nfunc Add(a, b int) int { return a + b }\n"})
        head_noop = self.commit("No-op change in light package")
        res_noop = self.run_verify(base, head_noop)
        self.assertEqual(res_noop.returncode, 0, res_noop.stdout + res_noop.stderr)
        self.assertIn("BASE-EXISTING FAILURES in server", res_noop.stdout)
        self.assertIn("TestBaseRed", res_noop.stdout)
        cache_file = self.repo / ".git/persona-merge-verify/base-failures" / f"{base}.json"
        self.assertTrue(cache_file.is_file(), "base failures cache should be stored outside worktree")
        self.assertEqual(json.loads(cache_file.read_text(encoding="utf-8"))["base_sha"], base)
        self.assert_cleaned_up()

        # PR introduces a NEW failure (TestAdd) alongside TestBaseRed -> refused!
        self.git("checkout", "-q", "-b", "pr-light-new-fail", base)
        self.write_files({"server/pkg/light/light.go": "package light\n\nfunc Add(a, b int) int { return a - b }\n"})
        head_fail = self.commit("Break Add in light package")
        res_fail = self.run_verify(base, head_fail)
        self.assertEqual(res_fail.returncode, 1, res_fail.stdout + res_fail.stderr)
        self.assertIn("TestAdd", res_fail.stderr)
        self.assertIn("full log:", res_fail.stderr)
        log_line = [ln for ln in res_fail.stderr.splitlines() if ln.startswith("full log:")][0]
        log_path = Path(log_line.split("full log:", 1)[1].strip())
        self.assertTrue(log_path.is_file(), f"full log missing: {log_path}")
        self.assertIn("bad add", log_path.read_text(encoding="utf-8"))
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_transitive_importer_test_compile_break_is_refused(self):
        """N-P1-4 (A1): transitive importer top_test.go broken by base.T.X -> Y is refused by full-module test compile."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/base/base.go": "package base\n\ntype T struct { X int }\n",
            "server/pkg/mid/mid.go": "package mid\n\nimport \"example.com/demo/server/pkg/base\"\n\nfunc Get() base.T { return base.T{} }\n",
            "server/pkg/top/top.go": "package top\n\nimport \"example.com/demo/server/pkg/mid\"\n\nfunc Use() { _ = mid.Get() }\n",
            "server/pkg/top/top_test.go": (
                "package top\n\nimport (\"testing\"; \"example.com/demo/server/pkg/mid\")\n\n"
                "func TestTop(t *testing.T) { _ = mid.Get().X }\n"
            ),
        })
        base = self.commit("Add base -> mid -> top chain")
        self.git("checkout", "-q", "-b", "pr-a1", base)
        self.write_files({"server/pkg/base/base.go": "package base\n\ntype T struct { Y int }\n"})
        head = self.commit("Rename base.T.X to Y")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go test (compile check) failed in server", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_go_mod_only_change_breaking_tests_is_refused(self):
        """N-P1-4 (A11): PR changing only app/go.mod replace to incompatible local lib is refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "libv1/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "libv1/lib.go": "package lib\n\nfunc V() int { return 1 }\n",
            "libv2/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "libv2/lib.go": "package lib\n\nfunc V(scale int) int { return scale }\n",
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../libv1\n"
            ),
            "app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.V\n",
            "app/app_test.go": (
                "package app\n\nimport (\"testing\"; \"example.com/lib\")\n\n"
                "func TestApp(t *testing.T) { _ = lib.V() }\n"
            ),
        })
        base = self.commit("Add app using libv1")
        self.git("checkout", "-q", "-b", "pr-a11", base)
        self.write_files({
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../libv2\n"
            ),
        })
        head = self.commit("Point app/go.mod to incompatible libv2")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go test (compile check) failed in app", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_moved_module_leaving_stale_replace_is_refused(self):
        """N-P2-1 (A2): moving lib/ to libs/lib/ without updating app/go.mod replace is refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
            "lib/lib.go": "package lib\n\nfunc V() int { return 1 }\n",
            "app/go.mod": (
                "module example.com/app\n\ngo 1.22\n\n"
                "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"
            ),
            "app/app.go": "package app\n\nimport \"example.com/lib\"\n\nfunc Use() int { return lib.V() }\n",
        })
        base = self.commit("Add lib and app")
        self.git("checkout", "-q", "-b", "pr-a2", base)
        (self.repo / "libs").mkdir()
        self.git("mv", "lib", "libs/lib")
        head = self.commit("Move lib to libs/lib without updating app/go.mod")
        res = self.run_verify(base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("go build ./... failed in app", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and mv._host_goos() != "windows", "requires non-Windows host with go")
    def test_windows_file_compile_error_caught_via_cross_goos_vet(self):
        """N-P2-2 (A3): compile error in *_windows.go is caught via GOOS=windows go vet."""
        self.git("checkout", "-q", "-b", "pr-a3", self.base)
        self.write_files({
            "server/pkg/api/plat_windows.go": "package api\n\nfunc WinOnly() int { return undefinedWinCall() }\n",
        })
        head = self.commit("Add broken Windows file")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
        self.assertIn("GOOS=windows go vet", res.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_deleted_package_imported_by_test_fails_closed(self):
        """P0-4: go list -test ./... fails closed when a deleted package is still imported by *_test.go."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/helper/helper.go": "package helper\n\nfunc Helped() int { return 1 }\n",
            "server/pkg/consumer/helper_use_test.go": (
                "package consumer\n\nimport (\"testing\"; \"example.com/demo/server/pkg/helper\")\n\n"
                "func TestHelperUse(t *testing.T) { if helper.Helped() != 1 { t.Fatal() } }\n"
            ),
        })
        base = self.commit("Add test-only helper package")
        self.git("checkout", "-q", "-b", "pr-delete-helper", base)
        (self.repo / "server/pkg/helper/helper.go").unlink()
        head = self.commit("Delete helper package")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go list -test ./... failed in server", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_global_gpgsign_does_not_cause_false_merge_conflict(self):
        """P0-5: global commit.gpgsign=true does not break the temporary non-fast-forward merge."""
        self.git("checkout", "-q", "-b", "pr-diverged", self.base)
        self.write_files({"server/pkg/consumer/a.go": "package consumer\n\nfunc A() int { return 1 }\n"})
        head = self.commit("PR changes consumer")
        self.git("checkout", "-q", "main")
        self.write_files({"server/pkg/api/b.go": "package api\n\nfunc B() int { return 2 }\n"})
        new_main = self.commit("Main advances independently")
        bad_gpg_cfg = self.root_tmp / "gpg.gitconfig"
        bad_gpg_cfg.write_text("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /nonexistent/gpg-binary\n",
                               encoding="utf-8")
        result = self.run_verify(new_main, head, extra_env={"GIT_CONFIG_GLOBAL": str(bad_gpg_cfg)})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_deleted_embed_file_in_external_module_is_refused(self):
        """P1-2: deleting a non-.go //go:embed file inside an external Go module triggers go build and fails."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "integrations/guacamole-rdp/go.mod": "module example.com/demo/integrations/guacamole-rdp\n\ngo 1.22\n",
            "integrations/guacamole-rdp/persona-extension.json": "{}\n",
            "integrations/guacamole-rdp/main.go": (
                "package main\n\nimport _ \"embed\"\n\n"
                "//go:embed persona-extension.json\nvar manifest []byte\n\nfunc main() { _ = manifest }\n"
            ),
        })
        base = self.commit("Add guacamole-rdp embed fixture")
        self.git("checkout", "-q", "-b", "pr-del-embed", base)
        (self.repo / "integrations/guacamole-rdp/persona-extension.json").unlink()
        head = self.commit("Delete embedded manifest")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in integrations/guacamole-rdp", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_password_wasm_compile_break_is_refused_with_exact_cmd_name(self):
        """P1-5 & Nit 2: breaking server/cmd/password-wasm refuses naming `go build ./cmd/password-wasm`."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/cmd/password-wasm/main.go": "//go:build js && wasm\n\npackage main\n\nfunc main() {}\n",
        })
        base = self.commit("Add password-wasm")
        self.git("checkout", "-q", "-b", "pr-break-wasm", base)
        self.write_files({
            "server/cmd/password-wasm/main.go": "//go:build js && wasm\n\npackage main\n\nfunc main() { undefinedCall() }\n",
        })
        head = self.commit("Break password-wasm")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./cmd/password-wasm failed in server (js/wasm)", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_testdata_go_fixture_triggers_parent_package_test(self):
        """P1-5: changing server/pkg/parser/testdata/sub/fixture.go tests parent ./pkg/parser."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/parser/parser.go": "package parser\n",
            "server/pkg/parser/testdata/sub/fixture.go": "package fixture\n\nconst Marker = \"ok\"\n",
            "server/pkg/parser/parser_test.go": (
                "package parser\n\nimport (\"os\"; \"strings\"; \"testing\")\n\n"
                "func TestFixture(t *testing.T) {\n"
                "\tb, err := os.ReadFile(\"testdata/sub/fixture.go\")\n"
                "\tif err != nil { t.Fatal(err) }\n"
                "\tif !strings.Contains(string(b), \"ok\") { t.Fatal(\"bad fixture\") }\n"
                "}\n"
            ),
        })
        base = self.commit("Add parser package with testdata Go fixture")
        self.git("checkout", "-q", "-b", "pr-break-fixture", base)
        self.write_files({"server/pkg/parser/testdata/sub/fixture.go": "package fixture\n\nconst Marker = \"bad\"\n"})
        head = self.commit("Break testdata Go fixture")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("TestFixture", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX startup sweep and watchkill tests")
    def test_startup_sweeps_stale_merge_verify_worktree_and_prunes(self):
        """N-P1-3: startup sweeps stale merge-verify-* worktrees left behind by prior SIGKILLs."""
        stale_parent = self.work_tmp / "merge-verify-stale001"
        stale_tree = stale_parent / "tree"
        stale_parent.mkdir(parents=True)
        self.git("worktree", "add", "-q", "--detach", str(stale_tree), self.base)
        self.assertTrue(stale_tree.is_dir())
        # Run merge_verify on a docs-only PR; startup sweep must still clean stale_tree!
        self.git("checkout", "-q", "-b", "pr-docs", self.base)
        self.write_files({"README.md": "docs\n"})
        head = self.commit("Docs only")
        res = self.run_verify(self.base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertFalse(stale_parent.exists(), "stale merge-verify-* directory should be swept")
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX watchkill simulation")
    def test_watchkill_pr_watch_timeout_cleans_up_worktree_and_sigterm_ignoring_child(self):
        """N-P1-3 (watchkill): when pr_watch_common.run times out, SIGTERM immediately SIGKILLs child and cleans worktree."""
        pid_file = self.root_tmp / "watchkill-child.pid"
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import os, signal, time\n"
                "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
                f"with open({str(pid_file)!r}, 'w', encoding='utf-8') as f:\n"
                "    f.write(str(os.getpid()))\n"
                "time.sleep(60)\n"
            ),
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-watchkill", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")

        env = dict(self.env, PATH=str(self.bin_dir) + os.pathsep + self.env["PATH"])
        with self.assertRaises(pr_watch_common.WatchError):
            pr_watch_common.run(
                [sys.executable, "-B", str(ROOT / "scripts/ci/merge_verify.py"),
                 "--root", str(self.repo), "--base", self.base, "--head", head],
                cwd=str(self.repo),
                timeout=3,
                environ=env,
                stop_grace=15,
                wait_for_group=True,
            )
        self.assert_cleaned_up()
        if pid_file.is_file():
            child_pid = int(pid_file.read_text(encoding="utf-8").strip())
            alive = True
            for _ in range(20):
                try:
                    os.kill(child_pid, 0)
                except ProcessLookupError:
                    alive = False
                    break
                time.sleep(0.05)
            if alive:
                try:
                    os.kill(child_pid, 9)
                except ProcessLookupError:
                    pass
            self.assertFalse(alive, f"SIGTERM-ignoring child {child_pid} survived watchkill")

    def test_web_extra_prebuild_postbuild_and_hardlink_cache_tamper_protection(self):
        """N-P2-3 (A12) & N-P2-4 (A7) & N-P2-7: extra prebuild/postbuild run, cache is read-only & tamper-invalidated,
        and npm ci lock mismatch exits 1."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web",
                "scripts": {
                    "pake:build": "node scripts/build-pake.mjs",
                    "prebuild": "npm run check:privacy && npm run pake:build && node scripts/gen.mjs",
                    "typecheck": "node scripts/typecheck.mjs",
                    "build": "node scripts/typecheck.mjs && node scripts/bundle.mjs",
                    "postbuild": "node scripts/post.mjs",
                },
            }) + "\n",
            "web/package-lock.json": '{"lockfileVersion": 3}\n',
            "web/src/app.ts": "export const ok = true;\n",
        })
        base = self.commit("Add web package with extra prebuild and postbuild")

        mode_file = self.root_tmp / "web-mode.txt"
        mode_file.write_text("ok", encoding="utf-8")

        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import pathlib, sys\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['ci']:\n"
                "    if mode == 'lock-mismatch':\n"
                "        print('npm error code EUSAGE\\nnpm error `npm ci` can only install packages when your package.json and package-lock.json are in sync.')\n"
                "        raise SystemExit(1)\n"
                "    nm = pathlib.Path('node_modules/leftpad')\n"
                "    nm.mkdir(parents=True, exist_ok=True)\n"
                "    (nm / 'index.js').write_text('module.exports = 1;\\n', encoding='utf-8')\n"
                "    raise SystemExit(0)\n"
            ),
        )
        fake_node = fake_exe.write(
            self.bin_dir / "node",
            fake_exe.PYTHON + (
                "import os, pathlib, stat, sys\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "if 'scripts/gen.mjs' in args and mode == 'prebuild-fail':\n"
                "    print('gen failed')\n"
                "    raise SystemExit(1)\n"
                "if 'scripts/post.mjs' in args and mode == 'postbuild-fail':\n"
                "    print('postbuild failed')\n"
                "    raise SystemExit(1)\n"
                "if 'scripts/bundle.mjs' in args and mode == 'poison-append':\n"
                "    with open('node_modules/leftpad/index.js', 'a', encoding='utf-8') as f:\n"
                "        f.write('// POISONED\\n')\n"
                "if 'scripts/bundle.mjs' in args and mode == 'poison-chmod':\n"
                "    p = pathlib.Path('node_modules/leftpad/index.js')\n"
                "    os.chmod(p, p.stat().st_mode | stat.S_IWRITE)\n"
                "    with open(p, 'a', encoding='utf-8') as f:\n"
                "        f.write('// POISONED-CHMOD\\n')\n"
            ),
        )
        fake_go = fake_exe.write(self.bin_dir / "go", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))

        self.git("checkout", "-q", "-b", "pr-web-r2", base)
        self.write_files({"web/src/app.ts": "export const ok = false;\n"})
        head = self.commit("Update web app")
        extra_env = {"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]}

        # 1. N-P2-7: lock mismatch in npm ci exits 1 (Refusal), not 2.
        mode_file.write_text("lock-mismatch", encoding="utf-8")
        res_lock = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_lock.returncode, 1, res_lock.stdout + res_lock.stderr)
        self.assert_cleaned_up()

        # 2. Clean run populates read-only hardlink cache + manifest.
        mode_file.write_text("ok", encoding="utf-8")
        res_ok = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        cache_root = self.repo / ".git/persona-merge-verify/web-nm"
        cached_dirs = [p for p in cache_root.iterdir() if p.is_dir()]
        self.assertEqual(len(cached_dirs), 1)
        cached_file = cached_dirs[0] / "leftpad/index.js"
        self.assertEqual(cached_file.stat().st_mode & 0o222, 0, "cached node_modules files must be read-only")

        # 3. N-P2-3 (A12): extra prebuild step and postbuild step both execute and refuse on failure.
        mode_file.write_text("prebuild-fail", encoding="utf-8")
        res_pre = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_pre.returncode, 1, res_pre.stdout + res_pre.stderr)
        self.assertIn("prebuild: node scripts/gen.mjs", res_pre.stderr)

        mode_file.write_text("postbuild-fail", encoding="utf-8")
        res_post = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_post.returncode, 1, res_post.stdout + res_post.stderr)
        self.assertIn("node scripts/post.mjs", res_post.stderr)

        # 4. N-P2-4 (A7): direct append fails on read-only file; chmod+append invalidates cache!
        if os.name != "nt" and os.geteuid() != 0:
            mode_file.write_text("poison-append", encoding="utf-8")
            res_p1 = self.run_verify(base, head, extra_env=extra_env)
            self.assertEqual(res_p1.returncode, 1, res_p1.stdout + res_p1.stderr)
            self.assertNotIn("POISONED", cached_file.read_text(encoding="utf-8"))

        mode_file.write_text("poison-chmod", encoding="utf-8")
        res_p2 = self.run_verify(base, head, extra_env=extra_env)
        self.assertIn("invalidating cache", res_p2.stderr)
        self.assertFalse(cached_dirs[0].exists(), "tampered web cache entry must be deleted")
        self.assert_cleaned_up()

    def test_internal_go_test_timeout_panic_exits_2(self):
        """N-P2-7: go test internal `-timeout` panic is classified as VerifyError (exit 2), not Refusal (exit 1)."""
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import pathlib, sys\n"
                "args = sys.argv[1:]\n"
                "if args[:1] == ['env']:\n"
                "    print('{}')\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['build']:\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['list']:\n"
                "    print('example.com/demo/server/pkg/api\\t' + str(pathlib.Path('pkg/api').resolve()) + '\\t\\t\\t')\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['test'] and any(a.startswith('-exec=') for a in args):\n"
                "    raise SystemExit(0)\n"
                "if args[:1] == ['test']:\n"
                "    print('panic: test timed out after 175s')\n"
                "    raise SystemExit(2)\n"
            ),
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-timeout-panic", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")
        res = self.run_verify(self.base, head, extra_env={"PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"]})
        self.assertEqual(res.returncode, 2, res.stdout + res.stderr)
        self.assertIn("internal -timeout panic", res.stderr)
        self.assert_cleaned_up()


if __name__ == "__main__":
    unittest.main()
