"""Tests for scripts/ci/merge_verify.py: build/test verification of a PR merged onto the latest base."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import merge_verify as mv  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/test"))
import fake_exe  # noqa: E402


class SelectionRuleTests(unittest.TestCase):
    """Reverse-importer selection, compile-only fallback, and formatting rules."""

    def test_test_only_edit_does_not_pull_in_reverse_importers(self):
        dir_to_import = {"./pkg/a": "example.com/m/pkg/a", "./pkg/b": "example.com/m/pkg/b"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {"example.com/m/pkg/a": {"example.com/m/pkg/b"}}
        selected, skipped, notes = mv.select_packages_to_test(
            {"./pkg/a"}, set(), set(), dir_to_import, import_to_rel, reverse, frozenset(), 15, 25
        )
        self.assertEqual(selected, ["./pkg/a"])
        self.assertEqual(skipped, [])
        self.assertEqual(notes, [])

    def test_api_edit_adds_direct_importers_and_tracks_heavy_importers_for_compile_check(self):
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
        selected, skipped, notes = mv.select_packages_to_test(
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
        self.assertEqual(skipped, ["./internal/assistant"])
        self.assertTrue(any("heavy reverse importer ./internal/assistant" in n for n in notes), notes)

    def test_direct_change_to_heavy_package_is_still_tested(self):
        dir_to_import = {"./internal/assistant": "example.com/s/internal/assistant"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, skipped, _ = mv.select_packages_to_test(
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
        self.assertEqual(selected, ["./internal/assistant"])
        self.assertEqual(skipped, [])

    def test_fan_out_cap_moves_reverse_importers_to_compile_only_list(self):
        dir_to_import = {"./internal/core": "example.com/s/internal/core"}
        reverse_set = set()
        for idx in range(20):
            rel = f"./internal/u{idx}"
            imp = f"example.com/s/internal/u{idx}"
            dir_to_import[rel] = imp
            reverse_set.add(imp)
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, skipped, notes = mv.select_packages_to_test(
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
        self.assertEqual(len(skipped), 20)
        self.assertTrue(any("20 reverse importers" in n for n in notes), notes)

    def test_total_reverse_importer_cap_bounds_executed_and_compiles_rest(self):
        dir_to_import = {"./a": "m/a", "./b": "m/b"}
        reverse = {"m/a": set(), "m/b": set()}
        for idx in range(4):
            dir_to_import[f"./ca{idx}"] = f"m/ca{idx}"
            reverse["m/a"].add(f"m/ca{idx}")
            dir_to_import[f"./cb{idx}"] = f"m/cb{idx}"
            reverse["m/b"].add(f"m/cb{idx}")
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, skipped, notes = mv.select_packages_to_test(
            {"./a", "./b"}, {"./a", "./b"}, set(), dir_to_import, import_to_rel, reverse,
            frozenset(), max_per_pkg=10, max_total=5
        )
        self.assertEqual(len(selected), 7)
        self.assertEqual(len(skipped), 3)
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
        self.assertTrue(persistent_cache.is_dir(), "default persistent GOCACHE should live under git-common-dir")
        self.assertGreater(len(list(persistent_cache.iterdir())), 0)
        self.assertFalse((self.host_home / ".cache/go-build").exists(), "host ~/.cache/go-build must not be touched")
        self.assert_cleaned_up()

        # Ephemeral opt-in creates a throwaway cache under temp_dir and deletes it on exit.
        shutil.rmtree(persistent_cache)
        res_eph = self.run_verify(self.base, head, drop_env=("GOCACHE",),
                                  extra_env={"PERSONA_MERGE_VERIFY_EPHEMERAL_CACHE": "1"})
        self.assertEqual(res_eph.returncode, 0, res_eph.stdout + res_eph.stderr)
        self.assertFalse(persistent_cache.exists())
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_preserves_configured_gocache(self):
        configured = self.root_tmp / "shared-gocache"
        configured.mkdir()
        marker = configured / "keep.txt"
        marker.write_text("keep\n", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-cache", self.base)
        self.write_files({
            "server/pkg/consumer/extra.go": "package consumer\n\nfunc Quad() int { return Double() * 2 }\n",
        })
        head = self.commit("Add Quad")
        result = self.run_verify(self.base, head, extra_env={"GOCACHE": str(configured)})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(marker.is_file(), "pre-configured GOCACHE must not be deleted")
        self.assertGreater(len(list(configured.iterdir())), 1, "go should populate configured GOCACHE")
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_concurrent_interface_compile_break_is_refused_and_cleaned_up(self):
        self.git("checkout", "-q", "-b", "pr-caller", self.base)
        self.write_files({
            "server/pkg/other/other.go": (
                "package other\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Read() int { return api.Value() }\n"
            ),
        })
        head = self.commit("Add caller of api.Value()")
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/api/api.go": "package api\n\nfunc Value(scale int) int { return scale }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) { if Value(1) != 1 { t.Fatal() } }\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value(1) * 2 }\n"
            ),
        })
        new_main = self.commit("Change api.Value signature on main")
        result = self.run_verify(new_main, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in server", result.stderr)
        self.assertIn("example.com/demo/server/pkg/other", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_failing_reverse_importer_test_is_refused_and_cleaned_up(self):
        self.git("checkout", "-q", "-b", "pr-break-importer", self.base)
        self.write_files({
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 2 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) { if Value() != 2 { t.Fatal() } }\n"
            ),
        })
        head = self.commit("Change api.Value return value")
        result = self.run_verify(self.base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go test failed in server", result.stderr)
        self.assertIn("example.com/demo/server/pkg/consumer", result.stderr)
        self.assertIn("TestDouble", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_capped_and_heavy_reverse_importers_test_compile_break_is_refused(self):
        """P0-3: changing an API signature that breaks *_test.go in capped or heavy importers is refused."""
        self.git("checkout", "-q", "main")
        files = {
            "server/internal/hub/hub.go": (
                "package hub\n\nimport \"example.com/demo/server/pkg/api\"\n\nvar _ = api.Value\n"
            ),
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport (\"testing\"; \"example.com/demo/server/pkg/api\")\n\n"
                "func TestHub(t *testing.T) { _ = api.Value() }\n"
            ),
        }
        for idx in range(16):
            files[f"server/pkg/u{idx:02d}/u.go"] = (
                f"package u{idx:02d}\n\nimport \"example.com/demo/server/pkg/api\"\n\nvar _ = api.Value\n"
            )
            files[f"server/pkg/u{idx:02d}/u_test.go"] = (
                f"package u{idx:02d}\n\nimport (\"testing\"; \"example.com/demo/server/pkg/api\")\n\n"
                "func TestU(t *testing.T) { _ = api.Value() }\n"
            )
        self.write_files(files)
        base = self.commit("Add 16 importers plus heavy internal/hub")
        self.git("checkout", "-q", "-b", "pr-break-test-compile", base)
        self.write_files({
            "server/pkg/api/api.go": "package api\n\nfunc Value(scale int) int { return scale }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { _ = Value(1) }\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value(1) * 2 }\n"
            ),
        })
        head = self.commit("Change api.Value signature without updating importer tests")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go test (compile check) failed in server", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_deleted_package_imported_by_test_fails_closed(self):
        """P0-4: go list ./... errors never fail open when a deleted package is still imported by *_test.go."""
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
        self.assertIn("go list ./... failed in server", result.stderr)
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
    def test_all_modules_replacing_sdk_go_are_built_and_verified(self):
        """P1-2: every go.mod replacing sdk/go (not only server/go.mod) is built and verified."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "sdk/go/go.mod": "module example.com/demo/sdk/go\n\ngo 1.22\n",
            "sdk/go/ext/ext.go": "package ext\n\nfunc Version() int { return 1 }\n",
            "integrations/guacamole-rdp/go.mod": (
                "module example.com/demo/integrations/guacamole-rdp\n\ngo 1.22\n\n"
                "require example.com/demo/sdk/go v0.0.0\n\n"
                "replace(\n\texample.com/demo/sdk/go => ../../sdk/go\n)\n"
            ),
            "integrations/guacamole-rdp/main.go": (
                "package main\n\nimport \"example.com/demo/sdk/go/ext\"\n\nfunc main() { _ = ext.Version() }\n"
            ),
        })
        base = self.commit("Wire sdk/go into guacamole-rdp")
        self.git("checkout", "-q", "-b", "pr-sdk-break", base)
        self.write_files({
            "sdk/go/ext/ext.go": "package ext\n\nfunc Version(prefix string) string { return prefix }\n",
        })
        head = self.commit("Break sdk/go/ext.Version signature")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in integrations/guacamole-rdp", result.stderr)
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
    def test_host_gowork_and_goflags_do_not_break_or_weaken_verification(self):
        """P1-3: host GOWORK and host GOFLAGS are neutralized."""
        unrelated = self.root_tmp / "unrelated-work"
        unrelated.mkdir()
        (unrelated / "go.work").write_text("go 1.22\n\nuse ./other\n", encoding="utf-8")
        (unrelated / "other").mkdir()
        (unrelated / "other/go.mod").write_text("module example.com/other\n\ngo 1.22\n", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-gowork", self.base)
        self.write_files({"server/pkg/consumer/ok.go": "package consumer\n\nfunc Ok() int { return 1 }\n"})
        head = self.commit("Healthy change")
        result = self.run_verify(
            self.base,
            head,
            extra_env={"GOWORK": str(unrelated / "go.work"), "GOFLAGS": "-mod=vendor"},
        )
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go") and os.name != "nt", "requires go on POSIX")
    def test_umask_normalized_to_0022_and_sandbox_home_and_credentials_isolated_in_go_test(self):
        """P0-1 & P1-1: go test gets umask 0022, isolated sandbox HOME, and zero maintainer credentials."""
        self.git("checkout", "-q", "-b", "pr-env-check", self.base)
        self.write_files({
            "server/pkg/api/env_check_test.go": (
                "package api\n\nimport (\"os\"; \"testing\")\n\n"
                "func TestSandboxEnv(t *testing.T) {\n"
                "\td := t.TempDir()\n"
                "\tinfo, err := os.Stat(d)\n"
                "\tif err != nil { t.Fatal(err) }\n"
                "\tif info.Mode().Perm()&0o022 != 0 { t.Fatalf(\"group/other writable temp dir: %o\", info.Mode().Perm()) }\n"
                "\tfor _, k := range []string{\"GH_TOKEN\", \"GITHUB_TOKEN\", \"ANTHROPIC_API_KEY\", \"PERSONA_SECRET\", \"HTTP_PROXY\"} {\n"
                "\t\tif v := os.Getenv(k); v != \"\" { t.Fatalf(\"leaked env %s=%q\", k, v) }\n"
                "\t}\n"
                "\tif os.Getenv(\"HOME\") == " + json.dumps(str(self.host_home)) + " { t.Fatal(\"real HOME leaked\") }\n"
                "}\n"
            ),
        })
        head = self.commit("Add sandbox env and umask assertion test")
        prev = os.umask(0o002)
        try:
            result = self.run_verify(
                self.base,
                head,
                extra_env={
                    "GH_TOKEN": "secret-gh-token",
                    "GITHUB_TOKEN": "secret-github-token",
                    "ANTHROPIC_API_KEY": "secret-api-key",
                    "PERSONA_SECRET": "secret-persona",
                    "HTTP_PROXY": "http://127.0.0.1:9",
                },
            )
        finally:
            os.umask(prev)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_directly_changed_heavy_package_uses_partitioned_runner(self):
        """P0-1: directly changing a heavy package in server runs go_test_partitioned.py rather than serial go test."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/internal/hub/hub.go": "package hub\n\nfunc Ping() int { return 1 }\n",
            "server/internal/hub/hub_test.go": (
                "package hub\n\nimport \"testing\"\n\nfunc TestPing(t *testing.T) { if Ping() != 1 { t.Fatal() } }\n"
            ),
        })
        base = self.commit("Add heavy internal/hub package")
        self.git("checkout", "-q", "-b", "pr-hub", base)
        self.write_files({"server/internal/hub/hub.go": "package hub\n\nfunc Ping() int { return 1 }\n// touch\n"})
        head = self.commit("Touch internal/hub")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("go test (partitioned) (1 pkg(s)) in server passed", result.stdout)
        self.assertIn("Postgres-backed tests in server were skipped", result.stdout)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_password_wasm_compile_break_is_refused(self):
        """P1-5: breaking //go:build js && wasm server/cmd/password-wasm is refused."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/cmd/password-wasm/main.go": (
                "//go:build js && wasm\n\npackage main\n\nfunc main() {}\n"
            ),
        })
        base = self.commit("Add password-wasm")
        self.git("checkout", "-q", "-b", "pr-break-wasm", base)
        self.write_files({
            "server/cmd/password-wasm/main.go": (
                "//go:build js && wasm\n\npackage main\n\nfunc main() { undefinedCall() }\n"
            ),
        })
        head = self.commit("Break password-wasm")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("server (js/wasm)", result.stderr)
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
        self.write_files({
            "server/pkg/parser/testdata/sub/fixture.go": "package fixture\n\nconst Marker = \"bad\"\n",
        })
        head = self.commit("Break testdata Go fixture")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("TestFixture", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipIf(os.name == "nt", "POSIX process-group grandchild test")
    def test_timeout_kills_sigterm_ignoring_grandchild_and_cleans_up(self):
        """P1-4: when direct child exits on SIGTERM while grandchild ignores SIGTERM, SIGKILL still reaps grandchild."""
        pid_file = self.root_tmp / "grandchild.pid"
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + (
                "import signal, subprocess, sys, time\n"
                f"pid_file = {str(pid_file)!r}\n"
                "gc = subprocess.Popen([sys.executable, '-c', "
                "\"import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(60)\"])\n"
                "with open(pid_file, 'w', encoding='utf-8') as f:\n"
                "    f.write(str(gc.pid))\n"
                "signal.signal(signal.SIGTERM, lambda s, fr: sys.exit(0))\n"
                "time.sleep(60)\n"
            ),
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-slow-gc", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")
        result = self.run_verify(
            self.base,
            head,
            extra_env={
                "PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"],
                "PERSONA_MERGE_VERIFY_BUILD_TIMEOUT": "1",
            },
        )
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("timed out", result.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", result.stderr)
        self.assertTrue(pid_file.is_file(), "grandchild pid file was not written")
        gc_pid = int(pid_file.read_text(encoding="utf-8").strip())
        # Give kernel a brief moment to finish process teardown after SIGKILL.
        alive = True
        for _ in range(20):
            try:
                os.kill(gc_pid, 0)
            except ProcessLookupError:
                alive = False
                break
            time.sleep(0.05)
        if alive:
            try:
                os.kill(gc_pid, 9)
            except ProcessLookupError:
                pass
        self.assertFalse(alive, f"grandchild pid {gc_pid} survived timeout termination")
        self.assert_cleaned_up()

    def test_web_credentials_stripped_pake_order_custom_build_and_cache_reuse(self):
        """P1-1, P0-2, P2-1: web sandbox strips secrets, runs pake:build before typecheck, runs custom build steps,
        and caches node_modules by package-lock.json hash."""
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web",
                "scripts": {
                    "pake:build": "node scripts/build-pake.mjs",
                    "prebuild": "npm run check:privacy && npm run pake:build",
                    "typecheck": "node scripts/typecheck.mjs",
                    "build": "node scripts/typecheck.mjs && node scripts/extra-gate.mjs",
                },
            }) + "\n",
            "web/package-lock.json": '{"lockfileVersion": 3}\n',
            "web/scripts/extra-gate.mjs": "process.exit(0);\n",
            "web/src/app.ts": "export const ok = true;\n",
        })
        base = self.commit("Add web package with prebuild privacy check")

        calls_log = self.root_tmp / "web-calls.jsonl"
        mode_file = self.root_tmp / "web-mode.txt"
        mode_file.write_text("ok", encoding="utf-8")

        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import json, os, pathlib, sys\n"
                f"log_path = {str(calls_log)!r}\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "rec = {'tool': 'npm', 'args': args, 'GH_TOKEN': os.environ.get('GH_TOKEN'), "
                "'PERSONA_SECRET': os.environ.get('PERSONA_SECRET'), 'HOME': os.environ.get('HOME'), "
                "'GOCACHE': os.environ.get('GOCACHE'), 'GOWORK': os.environ.get('GOWORK')}\n"
                "with open(log_path, 'a', encoding='utf-8') as f:\n"
                "    f.write(json.dumps(rec) + '\\n')\n"
                "if args[:1] == ['ci']:\n"
                "    nm = pathlib.Path('node_modules/pkg')\n"
                "    nm.mkdir(parents=True, exist_ok=True)\n"
                "    (nm / 'index.js').write_text('module.exports = 1;\\n', encoding='utf-8')\n"
                "    raise SystemExit(0)\n"
                "if args == ['run', 'typecheck'] and mode == 'typecheck-fail':\n"
                "    print('src/app.ts(1,14): error TS2322: Type string is not assignable to type boolean.')\n"
                "    raise SystemExit(1)\n"
            ),
        )
        fake_node = fake_exe.write(
            self.bin_dir / "node",
            fake_exe.PYTHON + (
                "import json, os, pathlib, sys\n"
                f"log_path = {str(calls_log)!r}\n"
                f"mode = pathlib.Path({str(mode_file)!r}).read_text(encoding='utf-8').strip()\n"
                "args = sys.argv[1:]\n"
                "rec = {'tool': 'node', 'args': args, 'GH_TOKEN': os.environ.get('GH_TOKEN'), "
                "'PERSONA_SECRET': os.environ.get('PERSONA_SECRET'), 'HOME': os.environ.get('HOME'), "
                "'GOCACHE': os.environ.get('GOCACHE'), 'GOWORK': os.environ.get('GOWORK')}\n"
                "with open(log_path, 'a', encoding='utf-8') as f:\n"
                "    f.write(json.dumps(rec) + '\\n')\n"
                "if 'scripts/extra-gate.mjs' in args and mode == 'extra-gate-fail':\n"
                "    print('extra-gate failed')\n"
                "    raise SystemExit(1)\n"
            ),
        )
        fake_go = fake_exe.write(self.bin_dir / "go", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))

        self.git("checkout", "-q", "-b", "pr-web", base)
        self.write_files({"web/src/app.ts": "export const ok = false;\n"})
        head = self.commit("Update web app")
        extra_env = {
            "PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"],
            "GH_TOKEN": "secret-gh-token",
            "PERSONA_SECRET": "secret-persona",
        }

        # 1. Clean run: npm ci, then pake:build BEFORE typecheck, then custom build step; zero secrets leaked.
        res_ok = self.run_verify(base, head, drop_env=("GOCACHE",), extra_env=extra_env)
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        records = [json.loads(ln) for ln in calls_log.read_text(encoding="utf-8").splitlines()]
        steps = [(r["tool"], r["args"]) for r in records]
        self.assertEqual(steps, [
            ("npm", ["ci", "--prefer-offline", "--no-audit", "--no-fund"]),
            ("npm", ["run", "pake:build"]),
            ("npm", ["run", "typecheck"]),
            ("node", ["scripts/extra-gate.mjs"]),
        ])
        for rec in records:
            self.assertIsNone(rec["GH_TOKEN"])
            self.assertIsNone(rec["PERSONA_SECRET"])
            self.assertNotEqual(rec["HOME"], str(self.host_home))
            self.assertTrue(rec["GOCACHE"], "GOCACHE must be set for web/pake:build")
            self.assertEqual(rec["GOWORK"], "off")
        self.assert_cleaned_up()

        # 2. Second run with same package-lock.json reuses cached node_modules without calling npm ci!
        calls_log.unlink()
        mode_file.write_text("extra-gate-fail", encoding="utf-8")
        res_gate = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_gate.returncode, 1, res_gate.stdout + res_gate.stderr)
        self.assertIn("web build (node scripts/extra-gate.mjs) failed", res_gate.stderr)
        records2 = [json.loads(ln) for ln in calls_log.read_text(encoding="utf-8").splitlines()]
        self.assertFalse(any(r["tool"] == "npm" and r["args"][:1] == ["ci"] for r in records2),
                         f"expected cached node_modules reuse, got {records2}")
        self.assert_cleaned_up()

        # 3. Typecheck failure refused with filename.
        mode_file.write_text("typecheck-fail", encoding="utf-8")
        res_tc = self.run_verify(base, head, extra_env=extra_env)
        self.assertEqual(res_tc.returncode, 1, res_tc.stdout + res_tc.stderr)
        self.assertIn("web typecheck failed (files: src/app.ts)", res_tc.stderr)
        self.assert_cleaned_up()

    def test_merge_conflict_is_refused_and_cleaned_up(self):
        self.git("checkout", "-q", "-b", "pr-conflict", self.base)
        self.write_files({"server/pkg/api/api.go": "package api\n\nfunc Value() int { return 10 }\n"})
        head = self.commit("PR edits Value")
        self.git("checkout", "-q", "main")
        self.write_files({"server/pkg/api/api.go": "package api\n\nfunc Value() int { return 20 }\n"})
        new_main = self.commit("Main edits Value differently")
        result = self.run_verify(new_main, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("does not merge cleanly", result.stderr)
        self.assertIn("server/pkg/api/api.go", result.stderr)
        self.assert_cleaned_up()


if __name__ == "__main__":
    unittest.main()
